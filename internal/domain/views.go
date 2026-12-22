package domain

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/audit"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/fault"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/store"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/signal"
)

// Alarm needs somebody.
type Alarm struct {
	Kind string // bad or warn
	Text string
	Link string
	Code string // machine or kit
}

// Figures are the numbers of a machine for a period.
type Figures struct {
	All      Slot
	Planned  Slot  // only the planned time
	PlanSecs int64 // planned time that has passed since the first data
}

// Utilisation is the working share of the planned time with data, in percent.
func (f Figures) Utilisation() float64 { return share(f.Planned.Run, f.Planned.Known()) }

// Coverage is the share of the planned time for which there is data.
func (f Figures) Coverage() float64 { return min(100, share(f.Planned.Known(), f.PlanSecs)) }

// Working is the working time.
func (f Figures) Working() time.Duration { return time.Duration(f.All.Run) * time.Second }

// Standing is the planned time in which the machine did not work.
func (f Figures) Standing() time.Duration {
	return time.Duration(f.Planned.Known()-f.Planned.Run) * time.Second
}

// PartsPerHour is the output for each working hour.
func (f Figures) PartsPerHour() float64 {
	if f.All.Run == 0 {
		return 0
	}
	return f.All.Parts / (float64(f.All.Run) / 3600)
}

// WastedShare is the part of the working and idle time in which the machine
// was on without working.
func (f Figures) WastedShare() float64 { return share(f.All.Idle, f.All.Idle+f.All.Run) }

func share(a, b int64) float64 {
	if b <= 0 {
		return 0
	}
	return float64(a) / float64(b) * 100
}

func (s *Service) figures(tx *store.Tx, m Machine, from, to time.Time) Figures {
	var f Figures
	a, b, now := from.Unix(), min(to.Unix(), s.now().Unix()), s.now().Unix()
	first, begun := int64(math.MaxInt64), int64(0)
	for _, d := range s.days.List(tx, func(d Day) bool { return d.MachineID == m.ID }) {
		for i, x := range d.Slots {
			t := d.Start + int64(i)*slotSeconds
			if n := x.Known() + x.None; n > 0 && t < first {
				first, begun = t, n
			}
			if t < a || t >= to.Unix() {
				continue
			}
			f.All.add(x)
			if m.Planned(time.Unix(t, 0)) {
				f.Planned.add(x)
			}
		}
	}
	a = max(a, first)
	if first == math.MaxInt64 {
		return f
	}
	for t := a - a%slotSeconds; t < b; t += slotSeconds {
		switch {
		case !m.Planned(time.Unix(t, 0)):
		case t == first: // the kit came during this half hour
			f.PlanSecs += begun
		default:
			f.PlanSecs += min(slotSeconds, now-t)
		}
	}
	return f
}

// Bar is a piece of the timeline, in percent of the day.
type Bar struct {
	State
	Left, Width float64
}

// DayStart returns the start of the local day of t.
func DayStart(t time.Time) time.Time {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

func (s *Service) timeline(tx *store.Tx, machine int64, day time.Time) []Bar {
	from, to := day.Unix(), day.AddDate(0, 0, 1).Unix()
	var out []Bar
	for _, x := range s.states.List(tx, func(x State) bool { return x.MachineID == machine && x.To > from && x.From < to }) {
		if x.State == signal.None {
			continue
		}
		a, b := max(x.From, from), min(x.To, to)
		out = append(out, Bar{x, float64(a-from) / float64(to-from) * 100, float64(b-a) / float64(to-from) * 100})
	}
	slices.SortFunc(out, func(a, b Bar) int { return cmp.Compare(a.From, b.From) })
	return out
}

// MachineRow is a machine with what it does now.
type MachineRow struct {
	Machine
	Kit     Kit
	Now     string // state
	Since   time.Time
	Reason  string
	StateNo int64 // the state that is open, for giving a reason
	Today   Figures
	Bars    []Bar
	Hours   float64
	Alarms  []Alarm
}

// NowText names the state.
func (m MachineRow) NowText() string {
	if m.Kit.ID == 0 {
		return "No kit"
	}
	return StateText(m.Now)
}

// NowKind is its colour.
func (m MachineRow) NowKind() string { return StateKind(m.Now) }

// ServiceLeft is the number of running hours until the next service.
func (m MachineRow) ServiceLeft() float64 { return m.ServiceBase + m.ServiceHours - m.Hours }

func (s *Service) row(tx *store.Tx, m Machine) MachineRow {
	now := s.now()
	today := DayStart(now)
	r := MachineRow{Machine: m, Now: signal.None, Hours: s.hours(tx, m), Today: s.figures(tx, m, today, today.AddDate(0, 0, 1)), Bars: s.timeline(tx, m.ID, today)}
	r.Kit, _ = s.kitOf(tx, m.ID)
	if x, err := s.states.Get(tx, m.StateID); err == nil && r.Kit.ID != 0 {
		// A kit can send in batches, so the last known state counts until it is late.
		if r.Kit.Offline(now) {
			r.Since = x.End()
		} else {
			r.Now, r.Since, r.Reason, r.StateNo = x.State, x.Start(), x.Reason, x.ID
		}
	}
	if m.Active && m.ServiceHours > 0 {
		link := fmt.Sprintf("/machines/%d", m.ID)
		switch left := r.ServiceLeft(); {
		case left <= 0:
			r.Alarms = append(r.Alarms, Alarm{"bad", fmt.Sprintf("Service is due since %.0f running hours", -left), link, m.Code})
		case left <= m.ServiceHours/10:
			r.Alarms = append(r.Alarms, Alarm{"warn", fmt.Sprintf("Service is due in %.0f running hours", left), link, m.Code})
		}
	}
	if r.Kit.ID != 0 {
		_, alarms := s.health(tx, r.Kit)
		r.Alarms = append(r.Alarms, alarms...)
	}
	return r
}

// Machines lists machines by code.
func (s *Service) Machines(search string, all bool) ([]MachineRow, error) {
	search = strings.ToLower(strings.TrimSpace(search))
	var out []MachineRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, m := range s.machines.List(tx, func(m Machine) bool {
			return (all || m.Active) && strings.Contains(strings.ToLower(m.Code+" "+m.Name+" "+m.Area+" "+m.Maker), search)
		}) {
			out = append(out, s.row(tx, m))
		}
		return nil
	})
	slices.SortFunc(out, func(a, b MachineRow) int { return cmp.Compare(a.Code, b.Code) })
	return out, err
}

// SensorView is a sensor with its last value.
type SensorView struct {
	Sensor
	Seen  signal.Seen
	Fresh bool   // it is in the last reading
	Now   string // what it says at the moment
}

// ValueText is the last value with its unit.
func (v SensorView) ValueText() string {
	if v.Seen.At == 0 {
		return "nothing yet"
	}
	return strings.TrimSpace(fmt.Sprintf("%.4g", v.Seen.Value) + " " + v.Unit)
}

// SeenAt is the time of the last value.
func (v SensorView) SeenAt() time.Time {
	if v.Seen.At == 0 {
		return time.Time{}
	}
	return time.Unix(v.Seen.At, 0)
}

// Battery is the forecast for a kit without a power supply.
type Battery struct {
	PerDay float64 // V, negative while it gets empty
	Days   float64 // until the limit
	Known  bool
}

// forecast draws a line through the lowest voltages of the last 30 days.
func (s *Service) forecast(tx *store.Tx, k Kit) Battery {
	var b Battery
	if k.BatteryLow <= 0 || k.Battery <= 0 {
		return b
	}
	from := s.now().AddDate(0, 0, -30).Unix()
	var x, y []float64
	for _, d := range s.kitDays.List(tx, func(d KitDay) bool { return d.KitID == k.ID && d.Start >= from && d.Battery > 0 }) {
		x, y = append(x, float64(d.Start)/86400), append(y, d.Battery)
	}
	if len(x) < 5 {
		return b
	}
	if b.PerDay = signal.Slope(x, y); b.PerDay < -0.0005 {
		b.Known, b.Days = true, max(0, (k.BatteryLow-k.Battery)/b.PerDay)
	}
	return b
}

// health looks at a kit and its sensors.
func (s *Service) health(tx *store.Tx, k Kit) ([]SensorView, []Alarm) {
	link := fmt.Sprintf("/kits/%d", k.ID)
	var alarms []Alarm
	add := func(kind, format string, args ...any) {
		alarms = append(alarms, Alarm{kind, fmt.Sprintf(format, args...), link, k.Code})
	}
	now := s.now()
	if k.Offline(now) {
		if k.SeenAt.IsZero() {
			add("warn", "The kit has not sent anything yet")
		} else {
			add("bad", "The kit is silent since %s", k.SeenAt.Local().Format("2 Jan 15:04"))
		}
	}
	if k.Battery > 0 && k.BatteryLow > 0 {
		if b := s.forecast(tx, k); k.Battery <= k.BatteryLow {
			add("bad", "The battery is empty at %.2f V", k.Battery)
		} else if b.Known && b.Days <= float64(s.config(tx).BatteryDays) {
			add("warn", "The battery lasts about %.0f more days", b.Days)
		}
	}
	var out []SensorView
	decides := false
	for _, x := range s.sensorsOf(tx, k.ID, true) {
		v := SensorView{Sensor: x, Seen: k.Track.Seen[x.Name]}
		v.Fresh = v.Seen.At != 0 && v.Seen.At == k.Track.LastAt
		if v.Fresh {
			v.Now = says(x, v.Seen, k.Track)
		}
		out = append(out, v)
		if !x.Active {
			continue
		}
		decides = decides || x.Decides
		switch {
		case x.Decides && !x.Limited():
			add("warn", "%s has no limits yet. Teach the kit", x.Title())
		case k.Track.LastAt == 0:
		case !v.Fresh:
			add("bad", "%s is missing in the readings", x.Title())
		case v.Seen.Bad != 0:
			add("bad", "%s shows impossible values since %s. Look at the sensor and its cable", x.Title(), time.Unix(v.Seen.Bad, 0).Format("2 Jan 15:04"))
		case x.Kind == signal.Other && x.High > 0 && v.Seen.Value > x.High:
			add("bad", "%s is %s, above %g", x.Title(), v.ValueText(), x.High)
		case x.Taught() && v.Seen.Value != 0 && v.Seen.At-v.Seen.Since >= 12*3600:
			add("warn", "%s has shown exactly %s for %d hours. It may be stuck", x.Title(), v.ValueText(), (v.Seen.At-v.Seen.Since)/3600)
		}
	}
	if !decides && k.MachineID != 0 {
		add("warn", "No sensor of the kit decides the state")
	}
	if len(k.Unknown) > 0 {
		add("warn", "The kit sends values without a sensor: %s", strings.Join(k.Unknown, ", "))
	}
	if k.Track.Jumps > 0 {
		add("warn", "%d jumps of the counter were not plausible and do not count", k.Track.Jumps)
	}
	return out, alarms
}

func says(x Sensor, v signal.Seen, t signal.Track) string {
	switch {
	case v.Bad != 0:
		return "broken"
	case !x.Limited():
		return "no limits"
	}
	switch x.Kind {
	case signal.Current:
		return []string{"off", "on", "working"}[v.Level]
	case signal.Vibration:
		return []string{"still", "still", "working"}[v.Level]
	case signal.Green, signal.Yellow, signal.Red:
		if v.Value >= 0.5 {
			return "lit"
		}
		return "dark"
	case signal.Pulse:
		if t.PulseAt > 0 && t.LastAt-t.PulseAt <= x.Timeout {
			return "counting"
		}
		return "still"
	}
	return ""
}

// Overview is the content of the dashboard.
type Overview struct {
	Machines []MachineRow
	Alarms   []Alarm
	Working  int
	Seen     int // machines with a known state
	Today    Figures
	Open     int // stops without a reason
	Idle     float64
}

// Overview collects the dashboard.
func (s *Service) Overview() (Overview, error) {
	var o Overview
	list, err := s.Machines("", false)
	if err != nil {
		return o, err
	}
	o.Machines = list
	for _, m := range list {
		o.Alarms = append(o.Alarms, m.Alarms...)
		if m.Now != signal.None {
			o.Seen++
		}
		if m.Now == signal.Run {
			o.Working++
		}
		o.Today.All.add(m.Today.All)
		o.Today.Planned.add(m.Today.Planned)
		o.Today.PlanSecs += m.Today.PlanSecs
	}
	slices.SortStableFunc(o.Alarms, func(a, b Alarm) int { return cmp.Compare(a.Kind, b.Kind) }) // bad before warn
	stops, err := s.Stops(0, true, s.now().AddDate(0, 0, -7), s.now())
	o.Open = len(stops)
	return o, err
}

// Chart is the line of a sensor over a day.
type Chart struct {
	Sensor Sensor
	Lines  []string // points of SVG polylines, interrupted at gaps
	Top    float64
	LowY   float64
	HighY  float64
}

// Size of a chart in SVG units.
const (
	chartWidth  = 960
	chartHeight = 100
)

func charts(sensors []Sensor, rows []Sample, gap int64, day time.Time) []Chart {
	from, length := day.Unix(), float64(day.AddDate(0, 0, 1).Unix()-day.Unix())
	var out []Chart
	for _, x := range sensors {
		if x.Kind != signal.Current && x.Kind != signal.Vibration && x.Kind != signal.Other {
			continue
		}
		c := Chart{Sensor: x, Top: x.High * 1.2}
		// One point for each step of two units, with the mean of its readings.
		type point struct{ at, sum, n float64 }
		var pts []point
		last := int64(0)
		for _, r := range rows {
			v, ok := r.V[x.Name]
			if !ok || (x.Max > x.Min && (v < x.Min || v > x.Max)) {
				continue
			}
			at := math.Floor(float64(r.T-from)/length*chartWidth/2) * 2
			if n := len(pts); n > 0 && pts[n-1].at == at {
				pts[n-1].sum, pts[n-1].n = pts[n-1].sum+v, pts[n-1].n+1
			} else {
				if n > 0 && r.T-last > gap {
					pts = append(pts, point{n: 0})
				}
				pts = append(pts, point{at, v, 1})
			}
			last = r.T
		}
		for _, p := range pts {
			if p.n > 0 {
				c.Top = max(c.Top, p.sum/p.n)
			}
		}
		if len(pts) == 0 || c.Top <= 0 {
			continue
		}
		var b strings.Builder
		for _, p := range pts {
			if p.n == 0 {
				c.Lines = append(c.Lines, b.String())
				b.Reset()
				continue
			}
			fmt.Fprintf(&b, "%.0f,%.1f ", p.at, y(p.sum/p.n, c.Top))
		}
		c.Lines = append(c.Lines, b.String())
		c.LowY, c.HighY = y(x.Low, c.Top), y(x.High, c.Top)
		out = append(out, c)
	}
	return out
}

func y(v, top float64) float64 { return chartHeight - max(0, v)/top*(chartHeight-4) }

// MachineView is everything on the page of a machine.
type MachineView struct {
	MachineRow
	Day     time.Time
	DayBars []Bar
	Of      Figures // the day that is shown
	States  []State // of the day, newest first
	Charts  []Chart
	Week    []DayFigures
	Checks  []CheckRow
	Counter []Sensor
	History []audit.Entry
}

// DayFigures are the numbers of one day.
type DayFigures struct {
	Day time.Time
	Figures
}

// CheckRow is a check with its sensor.
type CheckRow struct {
	Check
	Sensor Sensor
}

// MachineByID loads the page of a machine for a day.
func (s *Service) MachineByID(id int64, day time.Time) (MachineView, error) {
	v := MachineView{Day: DayStart(day)}
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, id)
		if err != nil {
			return err
		}
		v.MachineRow = s.row(tx, m)
		next := v.Day.AddDate(0, 0, 1)
		v.DayBars = s.timeline(tx, id, v.Day)
		v.Of = s.figures(tx, m, v.Day, next)
		v.States = s.states.List(tx, func(x State) bool {
			return x.MachineID == id && x.To > v.Day.Unix() && x.From < next.Unix()
		})
		slices.SortFunc(v.States, func(a, b State) int { return cmp.Compare(b.From, a.From) })
		if v.Kit.ID != 0 {
			sensors := s.sensorsOf(tx, v.Kit.ID, false)
			v.Charts = charts(sensors, s.samples(tx, v.Kit, v.Day.Unix(), next.Unix()-1), v.Kit.timing().Gap(), v.Day)
			for _, x := range sensors {
				if x.Kind == signal.Pulse {
					v.Counter = append(v.Counter, x)
				}
			}
		}
		for i := -13; i <= 0; i++ {
			d := v.Day.AddDate(0, 0, i)
			v.Week = append(v.Week, DayFigures{d, s.figures(tx, m, d, d.AddDate(0, 0, 1))})
		}
		for _, c := range s.checks.List(tx, func(c Check) bool { return c.MachineID == id }) {
			x, _ := s.sensors.Get(tx, c.SensorID) // sensors are never deleted
			v.Checks = append(v.Checks, CheckRow{c, x})
		}
		slices.Reverse(v.Checks)
		v.History = s.log.For(tx, "machine", id)
		return nil
	})
	return v, err
}

// MachineID finds a machine by its code.
func (s *Service) MachineID(c string) (int64, error) {
	var id int64
	err := s.db.View(func(tx *store.Tx) error {
		m, ok := s.machines.First(tx, func(m Machine) bool { return m.Code == code(c) })
		if !ok {
			return fault.Invalid("machine", "There is no machine %q.", c)
		}
		id = m.ID
		return nil
	})
	return id, err
}

// KitRow is a kit in the list.
type KitRow struct {
	Kit
	Machine Machine
	Alarms  []Alarm
	Sensors []SensorView
	Battery Battery
}

// StateText says how the kit is.
func (k KitRow) StateText() string {
	switch {
	case !k.Active:
		return "Not in use"
	case k.MachineID == 0:
		return "On the shelf"
	}
	for _, a := range k.Alarms {
		if a.Kind == "bad" {
			return "Needs help"
		}
	}
	if len(k.Alarms) > 0 {
		return "Look at it"
	}
	return "Fine"
}

// StateKind is the colour.
func (k KitRow) StateKind() string {
	switch k.StateText() {
	case "Needs help":
		return "bad"
	case "Look at it":
		return "warn"
	case "Fine":
		return "good"
	}
	return "muted"
}

func (s *Service) kitRow(tx *store.Tx, k Kit) KitRow {
	r := KitRow{Kit: k, Battery: s.forecast(tx, k)}
	r.Machine, _ = s.machines.Get(tx, k.MachineID) // zero on the shelf
	r.Sensors, r.Alarms = s.health(tx, k)
	return r
}

// Kits lists all kits.
func (s *Service) Kits() ([]KitRow, error) {
	var out []KitRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, k := range s.kits.List(tx, nil) {
			out = append(out, s.kitRow(tx, k))
		}
		return nil
	})
	slices.SortFunc(out, func(a, b KitRow) int { return cmp.Compare(a.Code, b.Code) })
	return out, err
}

// KitView is everything on the page of a kit.
type KitView struct {
	KitRow
	Last      []Sample // newest first
	Days      []KitDay
	Lessons   []Lesson
	Proposals []Proposal
	Ready     bool
	History   []audit.Entry
}

// KitByID loads the page of a kit.
func (s *Service) KitByID(id int64) (KitView, error) {
	var v KitView
	err := s.db.View(func(tx *store.Tx) error {
		k, err := s.kits.Get(tx, id)
		if err != nil {
			return err
		}
		v.KitRow = s.kitRow(tx, k)
		if b, err := s.blocks.Get(tx, k.BlockID); err == nil {
			v.Last = slices.Clone(b.Rows[max(0, len(b.Rows)-8):])
			slices.Reverse(v.Last)
		}
		v.Days = s.kitDays.List(tx, func(d KitDay) bool { return d.KitID == id })
		slices.SortFunc(v.Days, func(a, b KitDay) int { return cmp.Compare(b.Start, a.Start) })
		v.Days = v.Days[:min(len(v.Days), 14)]
		v.Lessons = s.lessons.List(tx, func(l Lesson) bool {
			return l.KitID == id && l.MachineID == k.MachineID && l.From >= k.MovedAt.Unix()-60
		})
		if k.MachineID != 0 {
			v.Proposals = s.propose(tx, k)
		}
		for _, p := range v.Proposals {
			v.Ready = v.Ready || p.Ready
		}
		v.History = s.log.For(tx, "kit", id)
		return nil
	})
	return v, err
}

// Day is the date of the row.
func (d KitDay) Day() time.Time { return time.Unix(d.Start, 0) }

// GapTime is the time without readings.
func (d KitDay) GapTime() time.Duration { return time.Duration(d.Gaps) * time.Second }

// SensorByID returns a sensor with its kit.
func (s *Service) SensorByID(id int64) (Sensor, Kit, error) {
	var x Sensor
	var k Kit
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if x, err = s.sensors.Get(tx, id); err != nil {
			return err
		}
		k, err = s.kits.Get(tx, x.KitID)
		return err
	})
	return x, k, err
}

// Stop is a state that needs a reason.
type Stop struct {
	State
	Machine Machine
	Planned time.Duration // the part in the planned time
	Open    bool          // it still lasts
}

// Stops lists the stops that began in a period, are long enough and lie in the
// planned time. machine 0 means all.
func (s *Service) Stops(machine int64, unexplained bool, from, to time.Time) ([]Stop, error) {
	var out []Stop
	err := s.db.View(func(tx *store.Tx) error {
		out = s.stops(tx, machine, unexplained, from, to)
		return nil
	})
	return out, err
}

func (s *Service) stops(tx *store.Tx, machine int64, unexplained bool, from, to time.Time) []Stop {
	least := time.Duration(s.config(tx).StopMin) * time.Minute
	machines := map[int64]Machine{}
	for _, m := range s.machines.List(tx, nil) {
		machines[m.ID] = m
	}
	var out []Stop
	for _, x := range s.states.List(tx, func(x State) bool {
		return x.Stopped() && (machine == 0 || x.MachineID == machine) && x.From >= from.Unix() && x.From < to.Unix() && x.Length() >= least && (!unexplained || x.Reason == "")
	}) {
		m := machines[x.MachineID]
		if p := planned(m, x); p >= least {
			out = append(out, Stop{x, m, p, m.StateID == x.ID})
		}
	}
	slices.SortFunc(out, func(a, b Stop) int { return cmp.Compare(b.From, a.From) })
	return out
}

// planned is the part of a state in the planned time of the machine.
func planned(m Machine, x State) time.Duration {
	sum := int64(0)
	for t := x.From; t < x.To; {
		end := min(x.To, t-t%slotSeconds+slotSeconds)
		if m.Planned(time.Unix(t, 0)) {
			sum += end - t
		}
		t = end
	}
	return time.Duration(sum) * time.Second
}

// ReportRow is a machine in the report.
type ReportRow struct {
	Machine Machine
	Figures
	Stops   int
	Average time.Duration // of a stop
}

// Pace compares the output with the target time for each part, in percent.
func (r ReportRow) Pace() float64 {
	if r.All.Run == 0 {
		return 0
	}
	return r.All.Parts * r.Machine.IdealSec / float64(r.All.Run) * 100
}

// ReasonRow is a cause of lost time.
type ReasonRow struct {
	Reason string
	Stops  int
	Lost   time.Duration
	Share  float64
}

// Report returns the figures by machine and the lost time by reason.
func (s *Service) Report(from, to time.Time) ([]ReportRow, []ReasonRow, error) {
	var rows []ReportRow
	reasons := map[string]*ReasonRow{}
	total := time.Duration(0)
	err := s.db.View(func(tx *store.Tx) error {
		stops := s.stops(tx, 0, false, from, to)
		for _, m := range s.machines.List(tx, nil) {
			r := ReportRow{Machine: m, Figures: s.figures(tx, m, from, to)}
			for _, x := range stops {
				if x.MachineID == m.ID {
					r.Stops++
					r.Average += x.Planned
				}
			}
			if r.Stops > 0 {
				r.Average /= time.Duration(r.Stops)
			}
			if m.Active || r.All.Known() > 0 {
				rows = append(rows, r)
			}
		}
		for _, x := range stops {
			name := cmp.Or(x.Reason, "No reason yet")
			if reasons[name] == nil {
				reasons[name] = &ReasonRow{Reason: name}
			}
			reasons[name].Stops++
			reasons[name].Lost += x.Planned
			total += x.Planned
		}
		return nil
	})
	slices.SortFunc(rows, func(a, b ReportRow) int { return cmp.Compare(a.Machine.Code, b.Machine.Code) })
	var out []ReasonRow
	for _, r := range reasons {
		r.Share = share(int64(r.Lost), int64(total))
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b ReasonRow) int {
		return cmp.Or(cmp.Compare(b.Lost, a.Lost), cmp.Compare(a.Reason, b.Reason))
	})
	return rows, out, err
}

// StatesOf returns the states of a machine on a local day, oldest first.
func (s *Service) StatesOf(machine int64, day time.Time) ([]State, error) {
	from := DayStart(day)
	var out []State
	err := s.db.View(func(tx *store.Tx) error {
		out = s.states.List(tx, func(x State) bool {
			return x.MachineID == machine && x.To > from.Unix() && x.From < from.AddDate(0, 0, 1).Unix()
		})
		return nil
	})
	slices.SortFunc(out, func(a, b State) int { return cmp.Compare(a.From, b.From) })
	return out, err
}
