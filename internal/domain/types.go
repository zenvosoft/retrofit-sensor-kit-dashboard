// Package domain makes old machines visible: kits of sensors send readings, and
// the application derives from them when a machine works, stands or is off.
package domain

import (
	"strings"
	"time"

	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/store"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/signal"
)

// Settings hold for the whole application.
type Settings struct {
	store.Meta
	StopMin     int64    `json:"stop_min"`     // shorter stops need no reason
	RawDays     int64    `json:"raw_days"`     // readings are kept for this time
	StateDays   int64    `json:"state_days"`   // states with their reasons
	BatteryDays int64    `json:"battery_days"` // warn when a battery lasts less
	Reasons     []string `json:"reasons"`
}

func defaults() Settings {
	return Settings{StopMin: 5, RawDays: 14, StateDays: 90, BatteryDays: 21,
		Reasons: []string{"Setup", "No material", "No operator", "Tool change", "Breakdown", "Break", "Cleaning", "No order"}}
}

// Machine is an old machine without data of its own.
type Machine struct {
	store.Meta
	Code   string `json:"code"`
	Name   string `json:"name"`
	Area   string `json:"area"`
	Maker  string `json:"maker"`
	Year   int64  `json:"year"`
	Notes  string `json:"notes"`
	Active bool   `json:"active"`

	Volts    float64 `json:"volts"` // for the estimate of the energy
	Phases   int64   `json:"phases"`
	CosPhi   float64 `json:"cos_phi"`
	IdealSec float64 `json:"ideal_sec"` // seconds for each part, 0 = not known

	Days string `json:"days"` // planned weekdays, 1 = Monday to 7 = Sunday
	From int64  `json:"from"` // planned start and end, minutes after midnight
	To   int64  `json:"to"`   // equal to From = around the clock

	HoursStart   float64   `json:"hours_start"` // running hours before the kit came
	ServiceHours float64   `json:"service_hours"`
	ServiceBase  float64   `json:"service_base"` // running hours at the last service
	ServiceAt    time.Time `json:"service_at"`

	StateID int64 `json:"state_id"` // the state that is still open
	DayID   int64 `json:"day_id"`   // where the last reading was counted
}

// Label is the code with the name.
func (m Machine) Label() string { return strings.TrimSpace(m.Code + " " + m.Name) }

// Planned reports whether t is in the planned time.
func (m Machine) Planned(t time.Time) bool {
	t = t.Local()
	minute, day := int64(t.Hour()*60+t.Minute()), t.Weekday()
	if m.To <= m.From && minute < m.To {
		day = (day + 6) % 7 // the shift began the day before
	} else if m.From != m.To && (minute < m.From || (m.To > m.From && minute >= m.To)) {
		return false
	}
	if m.From == m.To {
		day = t.Weekday()
	}
	if day == time.Sunday {
		day = 7
	}
	return strings.ContainsRune(m.Days, rune('0'+int(day)))
}

// Kit is a set of sensors with a sender. It can move from machine to machine.
type Kit struct {
	store.Meta
	Code       string    `json:"code"`
	Name       string    `json:"name"`
	Hardware   string    `json:"hardware"`
	MachineID  int64     `json:"machine_id"` // 0 = on the shelf
	MovedAt    time.Time `json:"moved_at"`
	Interval   int64     `json:"interval"` // seconds between two readings
	Hold       int64     `json:"hold"`     // seconds that a new state must last
	BatteryLow float64   `json:"battery_low"`
	Active     bool      `json:"active"`
	Notes      string    `json:"notes"`

	TaughtAt time.Time    `json:"taught_at"`
	SeenAt   time.Time    `json:"seen_at"` // arrival of the last message
	Battery  float64      `json:"battery"` // V
	Signal   float64      `json:"signal"`  // dBm
	Unknown  []string     `json:"unknown"` // values without a sensor
	Track    signal.Track `json:"track"`
	BlockID  int64        `json:"block_id"`
}

// Label is the code with the name.
func (k Kit) Label() string { return strings.TrimSpace(k.Code + " " + k.Name) }

func (k Kit) timing() signal.Timing { return signal.Timing{Interval: k.Interval, Hold: k.Hold} }

// Offline reports whether the kit is late with its message. Kits that send in
// batches get at least 15 minutes.
func (k Kit) Offline(now time.Time) bool {
	return k.Active && k.MachineID != 0 && now.Sub(k.SeenAt) > max(15*time.Minute, time.Duration(3*k.Interval)*time.Second)
}

// Sensor is one input of a kit.
type Sensor struct {
	store.Meta
	KitID   int64   `json:"kit_id"`
	Name    string  `json:"name"` // the name in the messages of the kit
	Label   string  `json:"label"`
	Kind    string  `json:"kind"`
	Unit    string  `json:"unit"`
	Decides bool    `json:"decides"`
	Low     float64 `json:"low"`
	High    float64 `json:"high"` // other: warn above
	Min     float64 `json:"min"`
	Max     float64 `json:"max"`
	Timeout int64   `json:"timeout"`
	PerMin  float64 `json:"per_min"`
	Parts   float64 `json:"parts"` // for each pulse
	Active  bool    `json:"active"`
}

// Limited reports whether a sensor that needs a limit has one.
func (s Sensor) Limited() bool { return !s.Taught() || s.High > 0 }

func (s Sensor) rule() signal.Rule {
	return signal.Rule{Name: s.Name, Kind: s.Kind, Decides: s.Decides && s.Limited(), Low: s.Low, High: s.High, Min: s.Min, Max: s.Max, Timeout: s.Timeout, PerMin: s.PerMin}
}

// Title is the label, or the name without one.
func (s Sensor) Title() string {
	if s.Label != "" {
		return s.Label
	}
	return s.Name
}

// Taught reports whether limits come from teaching.
func (s Sensor) Taught() bool { return s.Kind == signal.Current || s.Kind == signal.Vibration }

// KindText names a kind of sensor.
func KindText(kind string) string {
	switch kind {
	case signal.Current:
		return "Current clamp"
	case signal.Vibration:
		return "Vibration"
	case signal.Green:
		return "Green lamp"
	case signal.Yellow:
		return "Yellow lamp"
	case signal.Red:
		return "Red lamp"
	case signal.Pulse:
		return "Counter"
	}
	return "Other value"
}

// KindText names the kind.
func (s Sensor) KindText() string { return KindText(s.Kind) }

// Sample is one reading, with the time in Unix seconds.
type Sample struct {
	T int64              `json:"t"`
	V map[string]float64 `json:"v"`
}

// At is the time for the pages.
func (s Sample) At() time.Time { return time.Unix(s.T, 0) }

// Block holds the readings of a few minutes.
type Block struct {
	store.Meta
	KitID     int64    `json:"kit_id"`
	MachineID int64    `json:"machine_id"`
	Rows      []Sample `json:"rows"`
}

const blockSeconds = 600

// State is a time in which a machine did not change its state.
type State struct {
	store.Meta
	MachineID int64  `json:"machine_id"`
	State     string `json:"state"`
	From      int64  `json:"from"`
	To        int64  `json:"to"`
	Reason    string `json:"reason"`
	Note      string `json:"note"`
	By        string `json:"by"`
}

// Start, End and Length are for the pages.
func (s State) Start() time.Time { return time.Unix(s.From, 0) }

// End is the end of the state, or the last reading while it lasts.
func (s State) End() time.Time { return time.Unix(s.To, 0) }

// Length is the time between them.
func (s State) Length() time.Duration { return time.Duration(s.To-s.From) * time.Second }

// Text names the state.
func (s State) Text() string { return StateText(s.State) }

// Kind is the colour.
func (s State) Kind() string { return StateKind(s.State) }

// Stopped reports whether the machine should have an explanation.
func (s State) Stopped() bool {
	return s.State == signal.Off || s.State == signal.Idle || s.State == signal.Alarm
}

// StateText names a state.
func StateText(state string) string {
	switch state {
	case signal.Run:
		return "Working"
	case signal.Idle:
		return "On, not working"
	case signal.Off:
		return "Off"
	case signal.Alarm:
		return "Fault"
	}
	return "No data"
}

// StateKind is the colour of a state.
func StateKind(state string) string {
	switch state {
	case signal.Run:
		return "good"
	case signal.Idle:
		return "warn"
	case signal.Alarm:
		return "bad"
	}
	return "muted"
}

// Slot is the sum of half an hour, which fits the offsets of nearly all time zones.
type Slot struct {
	Run    int64   `json:"r,omitempty"` // seconds
	Idle   int64   `json:"i,omitempty"`
	Off    int64   `json:"o,omitempty"`
	Alarm  int64   `json:"a,omitempty"`
	None   int64   `json:"n,omitempty"`
	Pulses float64 `json:"p,omitempty"`
	Parts  float64 `json:"c,omitempty"`
	KWh    float64 `json:"e,omitempty"`
}

const slotSeconds = 1800

func (s *Slot) of(state string) *int64 {
	switch state {
	case signal.Run:
		return &s.Run
	case signal.Idle:
		return &s.Idle
	case signal.Off:
		return &s.Off
	case signal.Alarm:
		return &s.Alarm
	}
	return &s.None
}

func (s *Slot) add(x Slot) {
	s.Run, s.Idle, s.Off, s.Alarm, s.None = s.Run+x.Run, s.Idle+x.Idle, s.Off+x.Off, s.Alarm+x.Alarm, s.None+x.None
	s.Pulses, s.Parts, s.KWh = s.Pulses+x.Pulses, s.Parts+x.Parts, s.KWh+x.KWh
}

// Known is the time with data.
func (s Slot) Known() int64 { return s.Run + s.Idle + s.Off + s.Alarm }

// Day holds the 48 slots of a day in UTC.
type Day struct {
	store.Meta
	MachineID int64  `json:"machine_id"`
	Start     int64  `json:"start"`
	Slots     []Slot `json:"slots"`
}

// KitDay is the health of a kit on a day in UTC.
type KitDay struct {
	store.Meta
	KitID    int64   `json:"kit_id"`
	Start    int64   `json:"start"`
	Readings int64   `json:"readings"`
	Battery  float64 `json:"battery"` // the lowest
	Signal   float64 `json:"signal"`  // the weakest
	Gaps     int64   `json:"gaps"`    // seconds without readings
}

// Lesson says what the sensors showed while a person saw the machine in a state.
type Lesson struct {
	store.Meta
	KitID     int64                   `json:"kit_id"`
	MachineID int64                   `json:"machine_id"`
	State     string                  `json:"state"`
	From      int64                   `json:"from"`
	To        int64                   `json:"to"`
	Stats     map[string]signal.Stats `json:"stats"`
	By        string                  `json:"by"`
}

// Start and End are for the pages.
func (l Lesson) Start() time.Time { return time.Unix(l.From, 0) }

// End is the end of the lesson.
func (l Lesson) End() time.Time { return time.Unix(l.To, 0) }

// Text names the state.
func (l Lesson) Text() string { return StateText(l.State) }

// Check compares the counter with parts that a person counted.
type Check struct {
	store.Meta
	MachineID int64   `json:"machine_id"`
	SensorID  int64   `json:"sensor_id"`
	From      int64   `json:"from"`
	To        int64   `json:"to"`
	Counted   float64 `json:"counted"`
	Pulses    float64 `json:"pulses"`
	Shown     float64 `json:"shown"` // pulses x parts for each pulse at that time
	Note      string  `json:"note"`
	By        string  `json:"by"`
	Applied   bool    `json:"applied"`
}

// Start is the beginning of the check.
func (c Check) Start() time.Time { return time.Unix(c.From, 0) }

// Error is the deviation of the display in percent.
func (c Check) Error() float64 {
	if c.Counted == 0 {
		return 0
	}
	return (c.Shown - c.Counted) / c.Counted * 100
}

// Factor would make the display right.
func (c Check) Factor() float64 {
	if c.Pulses == 0 {
		return 0
	}
	return c.Counted / c.Pulses
}

func code(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

func validCode(s string) bool {
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)) {
			return false
		}
	}
	return s != ""
}
