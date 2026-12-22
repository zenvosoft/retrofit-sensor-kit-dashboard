package domain

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/audit"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/fault"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/store"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/signal"
)

// Service is the entry point to all operations.
type Service struct {
	db       *store.DB
	log      *audit.Log
	now      func() time.Time
	settings *store.Table[Settings, *Settings]
	machines *store.Table[Machine, *Machine]
	kits     *store.Table[Kit, *Kit]
	sensors  *store.Table[Sensor, *Sensor]
	blocks   *store.Table[Block, *Block]
	states   *store.Table[State, *State]
	days     *store.Table[Day, *Day]
	kitDays  *store.Table[KitDay, *KitDay]
	lessons  *store.Table[Lesson, *Lesson]
	checks   *store.Table[Check, *Check]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db: db, log: log, now: time.Now,
		settings: store.NewTable[Settings](db, "settings"),
		machines: store.NewTable[Machine](db, "machines"),
		kits:     store.NewTable[Kit](db, "kits"),
		sensors:  store.NewTable[Sensor](db, "sensors"),
		blocks:   store.NewTable[Block](db, "blocks"),
		states:   store.NewTable[State](db, "states"),
		days:     store.NewTable[Day](db, "days"),
		kitDays:  store.NewTable[KitDay](db, "kit_days"),
		lessons:  store.NewTable[Lesson](db, "lessons"),
		checks:   store.NewTable[Check](db, "checks"),
	}
}

// Start deletes old readings once an hour.
func (s *Service) Start(ctx context.Context) error {
	if err := s.Prune(); err != nil {
		return err
	}
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := s.Prune(); err != nil {
					slog.Error("delete old readings", "error", err)
				}
			}
		}
	}()
	return nil
}

// Prune deletes readings and states after the time in the settings. The sums
// of the days stay.
func (s *Service) Prune() error {
	return s.db.Update(func(tx *store.Tx) error {
		c := s.config(tx)
		raw, old := s.now().AddDate(0, 0, -int(c.RawDays)).Unix(), s.now().AddDate(0, 0, -int(c.StateDays)).Unix()
		for _, b := range s.blocks.List(tx, func(b Block) bool { return b.Rows[len(b.Rows)-1].T < raw }) {
			if err := s.blocks.Delete(tx, b.ID); err != nil {
				return err
			}
		}
		for _, x := range s.states.List(tx, func(x State) bool { return x.To < old }) {
			if m, err := s.machines.Get(tx, x.MachineID); err == nil && m.StateID == x.ID {
				continue
			}
			if err := s.states.Delete(tx, x.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) config(tx *store.Tx) Settings {
	if c, ok := s.settings.First(tx, nil); ok {
		return c
	}
	return defaults()
}

// Settings returns the settings.
func (s *Service) Settings() (Settings, error) {
	var c Settings
	err := s.db.View(func(tx *store.Tx) error { c = s.config(tx); return nil })
	return c, err
}

// SaveSettings changes the settings.
func (s *Service) SaveSettings(actor string, in Settings) error {
	var reasons []string
	for _, r := range in.Reasons {
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(reasons, r) {
			reasons = append(reasons, r)
		}
	}
	if len(reasons) == 0 {
		return fault.Invalid("reasons", "Enter at least one reason.")
	}
	if len(reasons) > 40 {
		return fault.Invalid("reasons", "More than 40 reasons are not used. Combine some.")
	}
	for _, r := range reasons {
		if len(r) > 60 {
			return fault.Invalid("reasons", "%s... is too long for a button.", r[:20])
		}
	}
	return s.db.Update(func(tx *store.Tx) error {
		c := s.config(tx)
		in.Meta, in.Reasons = c.Meta, reasons
		var err error
		if in.ID == 0 {
			err = s.settings.Insert(tx, &in)
		} else {
			err = s.settings.Update(tx, &in)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed settings", "settings", in.ID, fmt.Sprintf("stops from %d min, readings %d days, states %d days, %d reasons", in.StopMin, in.RawDays, in.StateDays, len(reasons)))
	})
}

// SaveMachine adds a machine when id is zero and changes it otherwise.
func (s *Service) SaveMachine(actor string, id int64, in Machine) (int64, error) {
	in.Code = code(in.Code)
	if !validCode(in.Code) {
		return 0, fault.Invalid("code", "Use letters, digits, dot, dash and underscore.")
	}
	if in.Phases != 1 && in.Phases != 3 {
		return 0, fault.Invalid("phases", "Choose one or three phases.")
	}
	if in.From%30 != 0 || in.To%30 != 0 {
		return 0, fault.Invalid("from", "The planned time starts and ends at a full or half hour.")
	}
	days := ""
	for d := '1'; d <= '7'; d++ {
		if strings.ContainsRune(in.Days, d) {
			days += string(d)
		}
	}
	in.Days = days
	if in.Year > int64(s.now().Year()) {
		return 0, fault.Invalid("year", "This year is in the future.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.machines.First(tx, func(m Machine) bool { return m.ID != id && m.Code == in.Code }); dup {
			return fault.Invalid("code", "%s already exists.", in.Code)
		}
		if id == 0 {
			in.ServiceBase, in.ServiceAt = in.HoursStart, s.now().UTC()
			if err := s.machines.Insert(tx, &in); err != nil {
				return err
			}
			id = in.ID
			return s.log.Add(tx, actor, "added", "machine", id, in.Label())
		}
		old, err := s.machines.Get(tx, id)
		if err != nil {
			return err
		}
		if k, ok := s.kitOf(tx, id); ok && old.Active && !in.Active {
			return fault.Invalid("active", "Take the kit %s off the machine first.", k.Code)
		}
		in.Meta, in.ServiceAt, in.StateID, in.DayID = old.Meta, old.ServiceAt, old.StateID, old.DayID
		in.ServiceBase = old.ServiceBase + in.HoursStart - old.HoursStart // a corrected start moves both
		if err := s.machines.Update(tx, &in); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "machine", id, in.Label())
	})
	return id, err
}

func (s *Service) kitOf(tx *store.Tx, machine int64) (Kit, bool) {
	return s.kits.First(tx, func(k Kit) bool { return k.MachineID == machine })
}

// Service notes a service. Its interval starts again.
func (s *Service) Service(actor string, id int64, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, id)
		if err != nil {
			return err
		}
		m.ServiceBase, m.ServiceAt = s.hours(tx, m), s.now().UTC()
		if err := s.machines.Update(tx, &m); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "serviced", "machine", id, fmt.Sprintf("at %.1f hours: %s", m.ServiceBase, note))
	})
}

// hours is the hour meter that the machine never had.
func (s *Service) hours(tx *store.Tx, m Machine) float64 {
	sec := int64(0)
	for _, d := range s.days.List(tx, func(d Day) bool { return d.MachineID == m.ID }) {
		for _, x := range d.Slots {
			sec += x.Run
		}
	}
	return m.HoursStart + float64(sec)/3600
}

// SaveKit adds a kit when id is zero and changes it otherwise.
func (s *Service) SaveKit(actor string, id int64, in Kit) (int64, error) {
	in.Code = code(in.Code)
	if !validCode(in.Code) {
		return 0, fault.Invalid("code", "Use letters, digits, dot, dash and underscore.")
	}
	if in.Interval < 1 || in.Hold < 0 {
		return 0, fault.Invalid("interval", "Enter the seconds between two readings.")
	}
	again := false
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.kits.First(tx, func(k Kit) bool { return k.ID != id && k.Code == in.Code }); dup {
			return fault.Invalid("code", "%s already exists.", in.Code)
		}
		if id == 0 {
			in.MachineID = 0
			if err := s.kits.Insert(tx, &in); err != nil {
				return err
			}
			id = in.ID
			return s.log.Add(tx, actor, "added", "kit", id, in.Label())
		}
		old, err := s.kits.Get(tx, id)
		if err != nil {
			return err
		}
		if old.MachineID != 0 && !in.Active {
			return fault.Invalid("active", "Take the kit off its machine first.")
		}
		again = old.Interval != in.Interval || old.Hold != in.Hold
		x := old
		x.Code, x.Name, x.Hardware, x.Interval, x.Hold, x.BatteryLow, x.Active, x.Notes = in.Code, in.Name, in.Hardware, in.Interval, in.Hold, in.BatteryLow, in.Active, in.Notes
		if err := s.kits.Update(tx, &x); err != nil {
			return err
		}
		if err := s.log.Add(tx, actor, "changed", "kit", id, x.Label()); err != nil {
			return err
		}
		if again {
			return s.derive(tx, id)
		}
		return nil
	})
	return id, err
}

// MoveKit puts a kit on a machine, or on the shelf with machine 0. What it
// learned at the old machine is not valid at the new one. at is the time when
// it was mounted, zero for now.
func (s *Service) MoveKit(actor string, id, machine int64, at time.Time) error {
	if at.IsZero() {
		at = s.now()
	}
	if at.After(s.now().Add(time.Minute)) {
		return fault.Invalid("at", "This time is in the future.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		k, err := s.kits.Get(tx, id)
		if err != nil {
			return err
		}
		if k.MachineID == machine {
			return fault.Invalid("machine_id", "The kit is already there.")
		}
		if k.MachineID != 0 && at.Before(k.MovedAt) {
			return fault.Invalid("at", "The kit came to its present place at %s.", k.MovedAt.Local().Format("2 Jan 15:04"))
		}
		where := "the shelf"
		if machine != 0 {
			m, err := s.machines.Get(tx, machine)
			if err != nil {
				return fault.Invalid("machine_id", "Choose a machine.")
			}
			if !m.Active || !k.Active {
				return fault.Invalid("machine_id", "The machine or the kit is not in use.")
			}
			if other, ok := s.kitOf(tx, machine); ok {
				return fault.Invalid("machine_id", "%s already has the kit %s.", m.Code, other.Code)
			}
			if x, ok := s.states.First(tx, func(x State) bool { return x.MachineID == machine && x.To > at.Unix() }); ok {
				return fault.Invalid("at", "%s already has data until %s.", m.Code, x.End().Format("2 Jan 15:04"))
			}
			where = m.Code
		}
		if k.MachineID != 0 { // the old machine has no open state any more
			m, err := s.machines.Get(tx, k.MachineID)
			if err != nil {
				return err
			}
			m.StateID = 0
			if err := s.machines.Update(tx, &m); err != nil {
				return err
			}
			if err := s.log.Add(tx, actor, "took the kit off", "machine", m.ID, k.Code); err != nil {
				return err
			}
		}
		// Readings from before the move must not come in later as the new machine.
		k.MachineID, k.MovedAt, k.TaughtAt, k.BlockID = machine, at.UTC(), time.Time{}, 0
		k.Track = signal.Track{}
		if err := s.kits.Update(tx, &k); err != nil {
			return err
		}
		if machine != 0 {
			if err := s.log.Add(tx, actor, "put the kit on", "machine", machine, k.Code); err != nil {
				return err
			}
		}
		return s.log.Add(tx, actor, "moved to "+where, "kit", id, "")
	})
}

var kinds = []string{signal.Current, signal.Vibration, signal.Green, signal.Yellow, signal.Red, signal.Pulse, signal.Other}

// SaveSensor adds a sensor to a kit when id is zero and changes it otherwise.
func (s *Service) SaveSensor(actor string, kit, id int64, in Sensor) (int64, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || strings.ContainsAny(in.Name, " \t\",;") {
		return 0, fault.Invalid("name", "Use the name from the messages of the kit, without spaces, quotes, comma or semicolon.")
	}
	if !slices.Contains(kinds, in.Kind) {
		return 0, fault.Invalid("kind", "Choose what the sensor measures.")
	}
	if in.Max < in.Min {
		return 0, fault.Invalid("max", "The highest value must not be below the lowest.")
	}
	switch in.Kind {
	case signal.Current:
		if in.High < in.Low {
			return 0, fault.Invalid("high", "The limit for working must not be below the limit for switched on.")
		}
	case signal.Vibration:
		in.Low = 0
	case signal.Pulse:
		if in.Parts <= 0 {
			return 0, fault.Invalid("parts", "Enter how many parts one pulse stands for.")
		}
		if in.Timeout < 1 {
			return 0, fault.Invalid("timeout", "Enter the longest time between two pulses while the machine works.")
		}
	case signal.Other:
		in.Decides = false
	}
	if in.Kind != signal.Pulse {
		in.Parts, in.Timeout, in.PerMin = 0, 0, 0
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if id != 0 {
			old, err := s.sensors.Get(tx, id)
			if err != nil {
				return err
			}
			kit, in.Meta = old.KitID, old.Meta
		}
		k, err := s.kits.Get(tx, kit)
		if err != nil {
			return err
		}
		if _, dup := s.sensors.First(tx, func(x Sensor) bool { return x.KitID == kit && x.ID != id && x.Name == in.Name }); dup {
			return fault.Invalid("name", "The kit already has a sensor named %s.", in.Name)
		}
		in.KitID = kit
		action := "changed the sensor"
		if id == 0 {
			action = "added the sensor"
			err = s.sensors.Insert(tx, &in)
			id = in.ID
		} else {
			err = s.sensors.Update(tx, &in)
		}
		if err != nil {
			return err
		}
		k.Unknown = slices.DeleteFunc(slices.Clone(k.Unknown), func(n string) bool { return n == in.Name })
		if err := s.kits.Update(tx, &k); err != nil {
			return err
		}
		detail := in.Name + ", " + strings.ToLower(in.KindText())
		if in.Taught() {
			detail += fmt.Sprintf(", on from %g, working from %g", in.Low, in.High)
		}
		if err := s.log.Add(tx, actor, action, "kit", kit, detail); err != nil {
			return err
		}
		return s.derive(tx, kit)
	})
	return id, err
}

func (s *Service) sensorsOf(tx *store.Tx, kit int64, all bool) []Sensor {
	return s.sensors.List(tx, func(x Sensor) bool { return x.KitID == kit && (all || x.Active) })
}

func rules(list []Sensor) []signal.Rule {
	out := make([]signal.Rule, len(list))
	for i, x := range list {
		out[i] = x.rule()
	}
	return out
}

// GiveReason explains a stop.
func (s *Service) GiveReason(actor string, id int64, reason, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.states.Get(tx, id)
		if err != nil {
			return err
		}
		if !x.Stopped() {
			return fault.Invalid("", "Only a stop needs a reason.")
		}
		if !slices.Contains(s.config(tx).Reasons, reason) {
			return fault.Invalid("reason", "Choose a reason from the list.")
		}
		x.Reason, x.Note, x.By = reason, note, actor
		if err := s.states.Update(tx, &x); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "explained a stop", "machine", x.MachineID, fmt.Sprintf("%s, %s: %s", x.Start().Format("2 Jan 15:04"), reason, note))
	})
}

// AddCheck compares the counter with parts that a person counted.
func (s *Service) AddCheck(actor string, sensor int64, from, to time.Time, counted float64, note string) (int64, error) {
	if !to.After(from) || to.After(s.now().Add(time.Minute)) {
		return 0, fault.Invalid("to", "The end must be after the start and not in the future.")
	}
	var c Check
	err := s.db.Update(func(tx *store.Tx) error {
		x, err := s.sensors.Get(tx, sensor)
		if err != nil {
			return err
		}
		if x.Kind != signal.Pulse {
			return fault.Invalid("", "Only a counter can be checked by counting.")
		}
		k, err := s.kits.Get(tx, x.KitID)
		if err != nil {
			return err
		}
		if k.MachineID == 0 || from.Before(k.MovedAt) {
			return fault.Invalid("from", "At this time the kit was not on this machine.")
		}
		pulses, n := s.pulses(tx, k, x, from.Unix(), to.Unix())
		if n < 2 {
			return fault.Invalid("from", "There are no readings from this time.")
		}
		c = Check{MachineID: k.MachineID, SensorID: x.ID, From: from.Unix(), To: to.Unix(), Counted: counted, Pulses: pulses, Shown: pulses * x.Parts, Note: note, By: actor}
		if err := s.checks.Insert(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "checked the counter", "machine", k.MachineID, fmt.Sprintf("counted %g, shown %g", counted, c.Shown))
	})
	return c.ID, err
}

// pulses counts from stored readings, with the rules of the live count.
func (s *Service) pulses(tx *store.Tx, k Kit, x Sensor, from, to int64) (sum float64, n int) {
	var t signal.Track
	for _, row := range s.samples(tx, k, from, to) {
		sum += t.Step([]signal.Rule{x.rule()}, k.timing(), row.T, row.V).Pulses[x.Name]
		n++
	}
	return sum, n
}

// samples returns the readings of a kit at its present machine.
func (s *Service) samples(tx *store.Tx, k Kit, from, to int64) []Sample {
	var out []Sample
	for _, b := range s.blocks.List(tx, func(b Block) bool {
		return b.KitID == k.ID && b.MachineID == k.MachineID && b.Rows[0].T <= to && b.Rows[len(b.Rows)-1].T >= from && b.Rows[0].T >= k.MovedAt.Unix()-120
	}) {
		for _, r := range b.Rows {
			if r.T >= from && r.T <= to {
				out = append(out, r)
			}
		}
	}
	slices.SortFunc(out, func(a, b Sample) int { return int(a.T - b.T) })
	return out
}

// ApplyCheck takes the factor of a check for all later pulses and returns the machine.
func (s *Service) ApplyCheck(actor string, id int64) (int64, error) {
	machine := int64(0)
	err := s.db.Update(func(tx *store.Tx) error {
		c, err := s.checks.Get(tx, id)
		if err != nil {
			return err
		}
		x, err := s.sensors.Get(tx, c.SensorID)
		if err != nil {
			return err
		}
		machine = c.MachineID
		if c.Applied || c.Pulses == 0 || c.Counted == 0 {
			return fault.Invalid("", "This check gives no new factor.")
		}
		if c.Counted < 20 {
			return fault.Invalid("", "Count at least 20 parts. With fewer, one part too many changes the factor by more than 5 %%.")
		}
		x.Parts, c.Applied = math.Round(c.Factor()*10000)/10000, true
		if err := s.sensors.Update(tx, &x); err != nil {
			return err
		}
		if err := s.checks.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "set the counter", "machine", c.MachineID, fmt.Sprintf("%g parts for each pulse", x.Parts))
	})
	return machine, err
}
