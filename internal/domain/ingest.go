package domain

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"time"

	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/fault"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/store"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/signal"
)

// Reading is what a kit measured at one moment. A kit without a clock sends the
// age of a reading in seconds instead of a time.
type Reading struct {
	At     time.Time          `json:"at"`
	Ago    *float64           `json:"ago"`
	Values map[string]float64 `json:"values"`
}

// Message is what a kit sends.
type Message struct {
	Kit      string    `json:"kit"`
	Battery  float64   `json:"battery"`
	Signal   float64   `json:"signal"`
	Readings []Reading `json:"readings"`
}

// Receipt answers a message.
type Receipt struct {
	Accepted int      `json:"accepted"`
	Skipped  int      `json:"skipped"` // repeated, or older than a reading that was there
	Unknown  []string `json:"unknown"` // values without a sensor
	State    string   `json:"state"`
}

// Limits of a message.
const (
	MaxReadings = 5000
	maxValues   = 32
)

// Receive takes a message. Repeating it does no harm.
func (s *Service) Receive(in Message) (Receipt, error) {
	r := Receipt{Unknown: []string{}}
	now := s.now()
	if len(in.Readings) == 0 || len(in.Readings) > MaxReadings {
		return r, fault.Invalid("readings", "A message has 1 to %d readings.", MaxReadings)
	}
	if in.Battery < 0 || in.Battery > 100 || in.Signal > 0 || in.Signal < -200 {
		return r, fault.Invalid("battery", "battery is a voltage from 0 to 100, and signal is in dBm from -200 to 0.")
	}
	list := make([]Sample, 0, len(in.Readings))
	for i, x := range in.Readings {
		if len(x.Values) == 0 || len(x.Values) > maxValues {
			return r, fault.Invalid("readings", "Reading %d needs 1 to %d values.", i+1, maxValues)
		}
		at := x.At
		switch {
		case x.Ago != nil:
			if *x.Ago < 0 || *x.Ago > 366*86400 {
				return r, fault.Invalid("readings", "Reading %d: ago is the age in seconds.", i+1)
			}
			at = now.Add(-time.Duration(*x.Ago * float64(time.Second)))
		case at.IsZero() && len(in.Readings) > 1:
			return r, fault.Invalid("readings", "Reading %d needs at or ago, because there are several.", i+1)
		case at.IsZero():
			at = now
		}
		if at.After(now.Add(2 * time.Minute)) {
			return r, fault.Invalid("readings", "The clock of the kit is %s ahead. Set it, or send ago instead of at.", at.Sub(now).Round(time.Second))
		}
		for name, v := range x.Values {
			if math.Abs(v) > 1e12 {
				return r, fault.Invalid("readings", "Reading %d: %s is not plausible.", i+1, name)
			}
		}
		list = append(list, Sample{at.Unix(), x.Values})
	}
	slices.SortStableFunc(list, func(a, b Sample) int { return cmp.Compare(a.T, b.T) })
	err := s.db.Update(func(tx *store.Tx) error {
		k, ok := s.kits.First(tx, func(k Kit) bool { return k.Code == code(in.Kit) })
		if !ok {
			return fault.Invalid("kit", "There is no kit %q.", in.Kit)
		}
		if !k.Active {
			return fault.Invalid("kit", "The kit %s is not in use.", k.Code)
		}
		return s.receive(tx, &k, in, list, now, &r)
	})
	return r, err
}

func (s *Service) receive(tx *store.Tx, k *Kit, in Message, list []Sample, now time.Time, r *Receipt) error {
	k.SeenAt = now.UTC()
	if in.Battery > 0 {
		k.Battery = in.Battery
	}
	if in.Signal < 0 {
		k.Signal = in.Signal
	}
	sensors := s.sensorsOf(tx, k.ID, false)
	named := map[string]bool{}
	for _, x := range s.sensorsOf(tx, k.ID, true) {
		named[x.Name] = true
	}
	unknown := map[string]bool{}
	oldest := max(now.AddDate(0, 0, -int(s.config(tx).RawDays)).Unix(), k.MovedAt.Unix())
	w, err := s.writer(tx, *k)
	if err != nil {
		return err
	}
	health := map[int64]*KitDay{}
	rs := rules(sensors)
	for _, x := range list {
		if x.T <= k.Track.LastAt || x.T < oldest {
			r.Skipped++
			continue
		}
		for name := range x.V {
			if !named[name] {
				unknown[name] = true
			}
		}
		before := k.Track.LastAt
		res := k.Track.Step(rs, k.timing(), x.T, x.V)
		r.Accepted++
		h, err := s.kitDay(tx, health, k.ID, x.T)
		if err != nil {
			return err
		}
		h.Readings++
		if in.Battery > 0 && (h.Battery == 0 || in.Battery < h.Battery) {
			h.Battery = in.Battery
		}
		h.Signal = min(h.Signal, in.Signal)
		if before > 0 && res.Covered == 0 {
			h.Gaps += x.T - before - k.Interval
		}
		if w == nil {
			continue // on the shelf: only its health counts
		}
		if err := s.keep(tx, k, x); err != nil {
			return err
		}
		if err := w.states(res.Changes, x.T); err != nil {
			return err
		}
		if err := w.amounts(sensors, x, res); err != nil {
			return err
		}
	}
	for _, h := range health {
		if err := s.kitDays.Update(tx, h); err != nil {
			return err
		}
	}
	for name := range unknown {
		r.Unknown = append(r.Unknown, name)
	}
	slices.Sort(r.Unknown)
	if r.Accepted > 0 {
		k.Unknown = r.Unknown
	}
	r.State = k.Track.State
	if w != nil {
		if err := w.close(); err != nil {
			return err
		}
	}
	return s.kits.Update(tx, k)
}

// keep stores a reading in the block of the kit, or in a new block.
func (s *Service) keep(tx *store.Tx, k *Kit, x Sample) error {
	if k.BlockID != 0 {
		b, err := s.blocks.Get(tx, k.BlockID)
		if err == nil && x.T-b.Rows[0].T < blockSeconds {
			b.Rows = append(slices.Clip(b.Rows), x)
			return s.blocks.Update(tx, &b)
		}
	}
	b := Block{KitID: k.ID, MachineID: k.MachineID, Rows: []Sample{x}}
	if err := s.blocks.Insert(tx, &b); err != nil {
		return err
	}
	k.BlockID = b.ID
	return nil
}

func dayStart(t int64) int64 { return t - t%86400 }

func (s *Service) kitDay(tx *store.Tx, have map[int64]*KitDay, kit, t int64) (*KitDay, error) {
	start := dayStart(t)
	if h := have[start]; h != nil {
		return h, nil
	}
	h, ok := s.kitDays.First(tx, func(h KitDay) bool { return h.KitID == kit && h.Start == start })
	if !ok {
		h = KitDay{KitID: kit, Start: start}
		if err := s.kitDays.Insert(tx, &h); err != nil {
			return nil, err
		}
	}
	have[start] = &h
	return &h, nil
}

// writer changes the states and sums of one machine and writes them at the end.
type writer struct {
	s       *Service
	tx      *store.Tx
	machine Machine
	open    *State
	days    map[int64]*Day
}

func (s *Service) writer(tx *store.Tx, k Kit) (*writer, error) {
	if k.MachineID == 0 {
		return nil, nil
	}
	m, err := s.machines.Get(tx, k.MachineID)
	if err != nil {
		return nil, err
	}
	w := &writer{s: s, tx: tx, machine: m, days: map[int64]*Day{}}
	if m.StateID != 0 {
		x, err := s.states.Get(tx, m.StateID)
		if err != nil {
			return nil, err
		}
		w.open = &x
	}
	return w, nil
}

// slot finds the half hour of t.
func (w *writer) slot(t int64) (*Slot, error) {
	start := dayStart(t)
	d := w.days[start]
	if d == nil {
		x, err := w.s.days.Get(w.tx, w.machine.DayID)
		if err != nil || x.Start != start {
			var ok bool
			x, ok = w.s.days.First(w.tx, func(d Day) bool { return d.MachineID == w.machine.ID && d.Start == start })
			if !ok {
				x = Day{MachineID: w.machine.ID, Start: start, Slots: make([]Slot, 86400/slotSeconds)}
				if err := w.s.days.Insert(w.tx, &x); err != nil {
					return nil, err
				}
			}
		}
		x.Slots = slices.Clone(x.Slots)
		d = &x
		w.days[start] = d
		w.machine.DayID = x.ID
	}
	return &d.Slots[(t-start)/slotSeconds], nil
}

// count adds the time from a to b to a state, or takes it away with sign -1.
func (w *writer) count(state string, a, b, sign int64) error {
	for a < b {
		end := min(b, a-a%slotSeconds+slotSeconds)
		x, err := w.slot(a)
		if err != nil {
			return err
		}
		*x.of(state) += sign * (end - a)
		a = end
	}
	return nil
}

// states applies changes, which can begin before the last reading, because a
// new state counts from its first sign.
func (w *writer) states(changes []signal.Change, at int64) error {
	for _, c := range changes {
		if w.open != nil {
			if c.From < w.open.To {
				if err := w.count(w.open.State, c.From, w.open.To, -1); err != nil {
					return err
				}
			} else if err := w.count(w.open.State, w.open.To, c.From, 1); err != nil {
				return err
			}
			w.open.To = c.From
			if err := w.save(); err != nil {
				return err
			}
		}
		w.open = &State{MachineID: w.machine.ID, State: c.State, From: c.From, To: c.From}
	}
	if w.open == nil { // the kit was put on again without a change
		return nil
	}
	if err := w.count(w.open.State, w.open.To, at, 1); err != nil {
		return err
	}
	w.open.To = at
	return nil
}

func (w *writer) save() error {
	switch {
	case w.open.ID == 0 && w.open.To > w.open.From:
		return w.s.states.Insert(w.tx, w.open)
	case w.open.ID == 0:
		return nil // nothing left of it
	case w.open.To <= w.open.From:
		return w.s.states.Delete(w.tx, w.open.ID)
	}
	return w.s.states.Update(w.tx, w.open)
}

// amounts adds parts and energy at the time of a reading. Pulses from a gap
// are counted when they become known.
func (w *writer) amounts(sensors []Sensor, x Sample, res signal.Result) error {
	slot, err := w.slot(x.T)
	if err != nil {
		return err
	}
	clamp := false
	for _, r := range sensors {
		switch v, ok := x.V[r.Name]; {
		case !ok:
		case r.Kind == signal.Pulse:
			slot.Pulses += res.Pulses[r.Name]
			slot.Parts += res.Pulses[r.Name] * r.Parts
		case r.Kind == signal.Current && !clamp && (r.Max <= r.Min || (v >= r.Min && v <= r.Max)):
			clamp = true // the first clamp is the one on the supply
			slot.KWh += signal.Power(v, w.machine.Volts, w.machine.Phases, w.machine.CosPhi) * float64(res.Covered) / 3600
		}
	}
	return nil
}

func (w *writer) close() error {
	if w.open != nil {
		if w.open.ID == 0 { // also without a length, because it goes on
			if err := w.s.states.Insert(w.tx, w.open); err != nil {
				return err
			}
		} else if err := w.s.states.Update(w.tx, w.open); err != nil {
			return err
		}
		w.machine.StateID = w.open.ID
	}
	for _, d := range w.days {
		if err := w.s.days.Update(w.tx, d); err != nil {
			return err
		}
	}
	return w.s.machines.Update(w.tx, &w.machine)
}

// derive finds the states again from the stored readings, after a limit was
// changed. Reasons go to the stop that covers most of the old one. Parts and
// energy stay as they were counted.
func (s *Service) derive(tx *store.Tx, kit int64) error {
	k, err := s.kits.Get(tx, kit)
	if err != nil || k.MachineID == 0 {
		return err
	}
	rows := s.samples(tx, k, 0, math.MaxInt64)
	if len(rows) == 0 {
		return nil
	}
	start := rows[0].T
	var explained []State
	for _, x := range s.states.List(tx, func(x State) bool { return x.MachineID == k.MachineID && x.To >= start }) {
		if x.From < start {
			x.To = start
			if err := s.states.Update(tx, &x); err != nil {
				return err
			}
			continue
		}
		if x.Reason != "" {
			explained = append(explained, x)
		}
		if err := s.states.Delete(tx, x.ID); err != nil {
			return err
		}
	}
	m, err := s.machines.Get(tx, k.MachineID)
	if err != nil {
		return err
	}
	m.StateID = 0
	if err := s.machines.Update(tx, &m); err != nil {
		return err
	}
	w, err := s.writer(tx, k)
	if err != nil {
		return err
	}
	// The sums of all slots from the first reading on start again. The part of
	// the first slot before it comes back from the older states.
	first := start - start%slotSeconds
	for t := first; t <= rows[len(rows)-1].T; t += slotSeconds {
		x, err := w.slot(t)
		if err != nil {
			return err
		}
		x.Run, x.Idle, x.Off, x.Alarm, x.None = 0, 0, 0, 0, 0
	}
	for _, x := range s.states.List(tx, func(x State) bool { return x.MachineID == k.MachineID && x.To > first }) {
		if err := w.count(x.State, max(x.From, first), min(x.To, start), 1); err != nil {
			return err
		}
	}
	rs := rules(s.sensorsOf(tx, k.ID, false))
	track := signal.Track{}
	for _, x := range rows {
		res := track.Step(rs, k.timing(), x.T, x.V)
		if err := w.states(res.Changes, x.T); err != nil {
			return err
		}
	}
	if err := w.close(); err != nil {
		return err
	}
	track.Jumps = k.Track.Jumps
	k.Track = track
	if err := s.kits.Update(tx, &k); err != nil {
		return err
	}
	for _, old := range explained {
		var best State
		most := int64(0)
		for _, x := range s.states.List(tx, func(x State) bool {
			return x.MachineID == k.MachineID && x.Stopped() && x.Reason == "" && x.To > old.From && x.From < old.To
		}) {
			if n := min(x.To, old.To) - max(x.From, old.From); n > most {
				best, most = x, n
			}
		}
		if most > 0 {
			best.Reason, best.Note, best.By = old.Reason, old.Note, old.By
			if err := s.states.Update(tx, &best); err != nil {
				return err
			}
		}
	}
	return nil
}

// Teach records what the sensors show while the machine is in a known state.
func (s *Service) Teach(actor string, kit int64, state string, from, to time.Time) error {
	if state != signal.Off && state != signal.Idle && state != signal.Run {
		return fault.Invalid("state", "Choose what the machine did.")
	}
	if !to.After(from) || to.After(s.now().Add(time.Minute)) {
		return fault.Invalid("to", "The end must be after the start and not in the future.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		k, err := s.kits.Get(tx, kit)
		if err != nil {
			return err
		}
		if k.MachineID == 0 {
			return fault.Invalid("", "Put the kit on a machine first.")
		}
		if from.Before(k.MovedAt.Add(-time.Minute)) {
			return fault.Invalid("from", "The kit came to this machine at %s.", k.MovedAt.Local().Format("2 Jan 15:04"))
		}
		rows := s.samples(tx, k, from.Unix(), to.Unix())
		if len(rows) < 10 {
			return fault.Invalid("from", "There are %d readings from this time. At least 10 are needed.", len(rows))
		}
		l := Lesson{KitID: k.ID, MachineID: k.MachineID, State: state, From: from.Unix(), To: to.Unix(), Stats: map[string]signal.Stats{}, By: actor}
		for _, x := range s.sensorsOf(tx, k.ID, false) {
			if !x.Taught() {
				continue
			}
			var v []float64
			for _, r := range rows {
				if y, ok := r.V[x.Name]; ok && (x.Max <= x.Min || (y >= x.Min && y <= x.Max)) {
					v = append(v, y)
				}
			}
			if len(v) >= 10 {
				l.Stats[x.Name] = signal.Learn(v)
			}
		}
		if len(l.Stats) == 0 {
			return fault.Invalid("", "The kit has no current clamp or vibration sensor with readings from this time.")
		}
		if err := s.lessons.Insert(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "taught", "kit", kit, fmt.Sprintf("%s, %s to %s, %d readings", StateText(state), from.Local().Format("2 Jan 15:04"), to.Local().Format("15:04"), len(rows)))
	})
}

// ForgetLesson deletes a lesson that was wrong and returns its kit.
func (s *Service) ForgetLesson(actor string, id int64) (int64, error) {
	kit := int64(0)
	err := s.db.Update(func(tx *store.Tx) error {
		l, err := s.lessons.Get(tx, id)
		if err != nil {
			return err
		}
		if err := s.lessons.Delete(tx, id); err != nil {
			return err
		}
		kit = l.KitID
		return s.log.Add(tx, actor, "deleted a lesson", "kit", kit, StateText(l.State))
	})
	return kit, err
}

// Proposal is what the lessons say about a sensor.
type Proposal struct {
	Sensor       Sensor
	Off, Idle    signal.Stats // N is zero without a lesson
	Run          signal.Stats
	Low, High    float64
	LowQuality   string
	HighQuality  string
	Ready        bool
	Problem      string
	WithoutOther bool // there is no lesson for the state between off and working
}

func (s *Service) propose(tx *store.Tx, k Kit) []Proposal {
	latest := map[string]Lesson{}
	for _, l := range s.lessons.List(tx, func(l Lesson) bool {
		return l.KitID == k.ID && l.MachineID == k.MachineID && l.From >= k.MovedAt.Unix()-60
	}) {
		latest[l.State] = l
	}
	var out []Proposal
	for _, x := range s.sensorsOf(tx, k.ID, false) {
		if !x.Taught() {
			continue
		}
		p := Proposal{Sensor: x, Off: latest[signal.Off].Stats[x.Name], Idle: latest[signal.Idle].Stats[x.Name], Run: latest[signal.Run].Stats[x.Name]}
		switch {
		case p.Run.N == 0:
			p.Problem = "Teach the machine while it works."
		case p.Off.N+p.Idle.N == 0:
			p.Problem = "Teach the machine while it is off or on without working."
		default:
			below := p.Idle
			if below.N == 0 || (x.Kind == signal.Vibration && p.Off.High > below.High) {
				below = p.Off
			}
			if p.High, p.HighQuality = signal.Between(below, p.Run); p.HighQuality == signal.Overlap {
				p.Problem = "This sensor shows the same while the machine works and while it does not. Try another place, such as the cable of the main spindle motor instead of the main supply."
				break
			}
			switch {
			case x.Kind == signal.Vibration:
			case p.Idle.N == 0: // cannot tell on from off, so everything below works counts as off
				p.Low, p.WithoutOther = p.High, true
			case p.Off.N == 0:
				p.Low = p.Idle.Low / 2
			default:
				if p.Low, p.LowQuality = signal.Between(p.Off, p.Idle); p.LowQuality == signal.Overlap {
					p.Low = p.High
					p.WithoutOther = true
				}
			}
			p.Ready = true
		}
		out = append(out, p)
	}
	return out
}

// UseLessons sets the limits of a kit from its lessons and finds the states of
// the stored readings again.
func (s *Service) UseLessons(actor string, kit int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		k, err := s.kits.Get(tx, kit)
		if err != nil {
			return err
		}
		set := 0
		for _, p := range s.propose(tx, k) {
			if !p.Ready {
				continue
			}
			x := p.Sensor
			x.Low, x.High = p.Low, p.High
			if err := s.sensors.Update(tx, &x); err != nil {
				return err
			}
			if err := s.log.Add(tx, actor, "set limits from lessons", "kit", kit, fmt.Sprintf("%s: on from %g, working from %g", x.Name, x.Low, x.High)); err != nil {
				return err
			}
			set++
		}
		if set == 0 {
			return fault.Invalid("", "The lessons do not give a limit yet.")
		}
		k.TaughtAt = s.now().UTC()
		if err := s.kits.Update(tx, &k); err != nil {
			return err
		}
		return s.derive(tx, kit)
	})
}
