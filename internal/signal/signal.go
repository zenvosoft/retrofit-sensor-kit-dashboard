// Package signal turns the values of sensors that were added to an old machine
// into the state of the machine. It has no storage and no clock of its own.
package signal

import (
	"maps"
	"math"
	"slices"
)

// States of a machine.
const (
	Off   = "off"
	Idle  = "idle"
	Run   = "run"
	Alarm = "alarm"
	None  = "none" // no data
)

// Kinds of sensors.
const (
	Current   = "current"   // clamp around a supply conductor, in A
	Vibration = "vibration" // velocity RMS, in mm/s
	Green     = "green"     // light sensors on the lamps of a stack light
	Yellow    = "yellow"
	Red       = "red"
	Pulse     = "pulse" // counter that only goes up, one step for each stroke or part
	Other     = "other" // watched with limits, says nothing about the state
)

// Rule says what a sensor means.
type Rule struct {
	Name    string
	Kind    string
	Decides bool
	Low     float64 // current: from here on the machine is switched on
	High    float64 // current, vibration: from here on it works
	Min     float64 // values outside Min to Max mean a broken sensor or wire
	Max     float64 // 0 with Min 0 = no check
	Timeout int64   // pulse: seconds after a pulse during which the machine works
	PerMin  float64 // pulse: more pulses per minute are not plausible, 0 = no check
}

// Hysteresis: a value must fall this share below a limit to count as below, so
// that a value close to the limit does not make the state flicker.
const Hysteresis = 0.05

// Seen is the last value of a sensor.
type Seen struct {
	Value float64 `json:"value"`
	At    int64   `json:"at"`
	Since int64   `json:"since"` // it has had exactly this value since then
	Bad   int64   `json:"bad"`   // out of its range since then, 0 = fine
	Level int     `json:"level"` // current and vibration: 0 off, 1 on, 2 working
}

// Track is the memory between two readings of a kit. Times are Unix seconds.
type Track struct {
	LastAt  int64           `json:"last_at"`
	State   string          `json:"state"`
	AwayAt  int64           `json:"away_at"` // since when the readings say something else, 0 = they do not
	PulseAt int64           `json:"pulse_at"`
	Seen    map[string]Seen `json:"seen"`
	Jumps   int64           `json:"jumps"` // counter steps that were not plausible
}

// Timing of a kit, in seconds.
type Timing struct {
	Interval int64 // between two readings
	Hold     int64 // a new state must last this long
}

// Gap is the time without readings after which the state is unknown.
func (t Timing) Gap() int64 { return max(3*t.Interval, 60) }

// Change says that the machine is in State from From on.
type Change struct {
	State string
	From  int64
}

// Result is what one reading tells.
type Result struct {
	Changes []Change
	Pulses  map[string]float64 // new pulses by sensor
	Covered int64              // seconds since the last reading, 0 after a gap
}

// Step takes the next reading. at must be later than the reading before.
func (t *Track) Step(rules []Rule, tm Timing, at int64, values map[string]float64) Result {
	r := Result{Pulses: map[string]float64{}}
	seen := maps.Clone(t.Seen)
	if seen == nil {
		seen = map[string]Seen{}
	}
	dt := at - t.LastAt
	first := t.LastAt == 0
	gap := !first && dt > tm.Gap()
	if !first && !gap {
		r.Covered = dt
	}
	for _, rule := range rules {
		v, ok := values[rule.Name]
		if !ok {
			continue
		}
		old, known := seen[rule.Name]
		x := Seen{Value: v, At: at, Since: at, Level: old.Level}
		if known && old.Value == v {
			x.Since = old.Since
		}
		if rule.Max > rule.Min && (v < rule.Min || v > rule.Max) {
			if x.Bad = old.Bad; x.Bad == 0 {
				x.Bad = at
			}
			if rule.Kind == Pulse {
				x.Value = old.Value // keep the last good count
			}
			seen[rule.Name] = x
			continue
		}
		switch rule.Kind {
		case Current:
			x.Level = level(level(0, v, rule.Low, old.Level >= 1), v, rule.High, old.Level >= 2)
		case Vibration:
			x.Level = 2 * level(0, v, rule.High, old.Level >= 2)
		case Pulse:
			if known {
				n := v - old.Value
				if n < 0 {
					n = v // the kit was restarted and counts from zero
				}
				if rule.PerMin > 0 && n > math.Ceil(rule.PerMin*float64(max(at-old.At, 60))/60) {
					t.Jumps++
					n = 0
				}
				if n > 0 {
					r.Pulses[rule.Name] = n
					if rule.Decides {
						t.PulseAt = at
					}
				}
			}
		}
		seen[rule.Name] = x
	}
	t.Seen = seen
	state := t.read(rules, at)
	switch {
	case first:
		r.Changes = []Change{{state, at}}
	case gap:
		r.Changes = []Change{{None, t.LastAt + tm.Interval}, {state, at}}
	case state == t.State:
		t.AwayAt = 0
	default:
		if t.AwayAt == 0 {
			t.AwayAt = at
		}
		if at-t.AwayAt >= tm.Hold {
			r.Changes = []Change{{state, t.AwayAt}}
		}
	}
	if len(r.Changes) > 0 {
		t.State, t.AwayAt = state, 0
	}
	t.LastAt = at
	return r
}

// level adds a step if v is above the limit.
func level(base int, v, limit float64, was bool) int {
	if was {
		limit -= math.Abs(limit) * Hysteresis
	}
	if v >= limit {
		return base + 1
	}
	return base
}

// read combines the sensors: a red lamp wins, then anything that shows work,
// then anything that shows that the machine is on.
func (t *Track) read(rules []Rule, at int64) string {
	var alarm, run, on, off, any bool
	for _, r := range rules {
		x, ok := t.Seen[r.Name]
		if !r.Decides || !ok || x.At != at || x.Bad != 0 {
			continue
		}
		any = true
		switch r.Kind {
		case Red:
			alarm = alarm || x.Value >= 0.5
		case Green:
			run = run || x.Value >= 0.5
		case Yellow:
			on = on || x.Value >= 0.5
		case Current:
			run = run || x.Level >= 2
			on = on || x.Level == 1
			off = off || x.Level == 0
		case Vibration:
			run = run || x.Level >= 2
		case Pulse:
			run = run || (t.PulseAt > 0 && at-t.PulseAt <= r.Timeout)
		}
	}
	switch {
	case !any:
		return None
	case alarm:
		return Alarm
	case run:
		return Run
	case off && !on:
		return Off
	}
	return Idle
}

// Stats describes the values of a sensor while the machine was in one state.
type Stats struct {
	N      int     `json:"n"`
	Low    float64 `json:"low"` // 5 % of the values are smaller
	Median float64 `json:"median"`
	High   float64 `json:"high"` // 5 % are larger
}

// Learn computes the statistics. Single outliers do not matter.
func Learn(values []float64) Stats {
	if len(values) == 0 {
		return Stats{}
	}
	v := slices.Sorted(slices.Values(values))
	at := func(p float64) float64 { // linear between neighbours
		x := p * float64(len(v)-1)
		i := int(x)
		if i+1 >= len(v) {
			return v[len(v)-1]
		}
		return v[i] + (x-float64(i))*(v[i+1]-v[i])
	}
	return Stats{len(v), at(0.05), at(0.5), at(0.95)}
}

// Quality of a limit between two states.
const (
	Clear   = "clear"
	Narrow  = "narrow"
	Overlap = "overlap"
)

// Between puts a limit in the middle between two states. The quality is the
// free space between them as a share of the distance of their medians.
func Between(lower, upper Stats) (limit float64, quality string) {
	free, distance := upper.Low-lower.High, upper.Median-lower.Median
	switch {
	case free <= 0 || distance <= 0:
		return 0, Overlap
	case free/distance < 0.5:
		quality = Narrow
	default:
		quality = Clear
	}
	return round(lower.High + free/2), quality
}

// round keeps three significant digits, more would pretend precision.
func round(v float64) float64 {
	if v == 0 {
		return 0
	}
	f := math.Pow(10, 2-math.Floor(math.Log10(math.Abs(v))))
	return math.Round(v*f) / f
}

// Slope is the change of y for each x by least squares, 0 if it is not defined.
func Slope(x, y []float64) float64 {
	n := float64(len(x))
	if len(x) < 2 {
		return 0
	}
	var sx, sy, sxx, sxy float64
	for i := range x {
		sx, sy = sx+x[i], sy+y[i]
		sxx, sxy = sxx+x[i]*x[i], sxy+x[i]*y[i]
	}
	d := n*sxx - sx*sx
	if d <= 0 {
		return 0
	}
	return (n*sxy - sx*sy) / d
}

// Power estimates the active power in kW from the current of one conductor. It
// assumes that all phases carry the same current.
func Power(amps, volts float64, phases int64, cosPhi float64) float64 {
	p := volts * amps * cosPhi / 1000
	if phases == 3 {
		p *= math.Sqrt(3) // volts is the voltage between two phases
	}
	return math.Max(p, 0)
}
