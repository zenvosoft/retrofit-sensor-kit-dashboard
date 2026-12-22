package signal

import (
	"math"
	"slices"
	"testing"
)

var clamp = Rule{Name: "i", Kind: Current, Decides: true, Low: 1, High: 5}

// feed sends one reading every ten seconds and returns the changes.
func feed(t *Track, rules []Rule, hold int64, name string, values ...float64) []Change {
	var out []Change
	at := t.LastAt
	if at == 0 {
		at = 990
	}
	for _, v := range values {
		at += 10
		out = append(out, t.Step(rules, Timing{10, hold}, at, map[string]float64{name: v}).Changes...)
	}
	return out
}

func TestStatesFromCurrent(t *testing.T) {
	var k Track
	got := feed(&k, []Rule{clamp}, 20, "i", 0.1, 0.1, 2, 2, 2, 7, 2, 7, 7, 7, 4.8, 4.8, 4.8, 4.7, 4.7, 4.7)
	// 7 for one reading only is an inrush, 4.8 is inside the hysteresis of 5.
	want := []Change{{Off, 1000}, {Idle, 1020}, {Run, 1070}, {Idle, 1130}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestGapAndMissingSensor(t *testing.T) {
	var k Track
	tm := Timing{10, 0}
	k.Step([]Rule{clamp}, tm, 1000, map[string]float64{"i": 7})
	r := k.Step([]Rule{clamp}, tm, 1300, map[string]float64{"i": 7})
	if !slices.Equal(r.Changes, []Change{{None, 1010}, {Run, 1300}}) || r.Covered != 0 {
		t.Fatalf("%+v", r)
	}
	r = k.Step([]Rule{clamp}, tm, 1310, map[string]float64{"x": 7})
	if !slices.Equal(r.Changes, []Change{{None, 1310}}) || r.Covered != 10 {
		t.Fatalf("%+v", r)
	}
	loop := clamp
	loop.Min, loop.Max = -1, 100
	r = k.Step([]Rule{loop}, tm, 1320, map[string]float64{"i": 999})
	if len(r.Changes) != 0 || k.Seen["i"].Bad != 1320 {
		t.Fatalf("a broken sensor must not decide: %+v %+v", r, k.Seen)
	}
}

func TestPulses(t *testing.T) {
	rules := []Rule{{Name: "n", Kind: Pulse, Decides: true, Timeout: 30, PerMin: 60}}
	var k Track
	total := 0.0
	var changes []Change
	for i, v := range []float64{100, 102, 103, 103, 103, 103, 103, 2, 3, 5000, 5001} {
		r := k.Step(rules, Timing{10, 0}, 1000+int64(i)*10, map[string]float64{"n": v})
		total += r.Pulses["n"]
		changes = append(changes, r.Changes...)
	}
	// 2 + 1, then a restart with 2 + 1, a jump that does not count, and 1.
	if total != 7 || k.Jumps != 1 {
		t.Fatalf("%v pulses, %d jumps", total, k.Jumps)
	}
	if want := []Change{{Idle, 1000}, {Run, 1010}, {Idle, 1060}, {Run, 1070}}; !slices.Equal(changes, want) {
		t.Fatalf("%v", changes)
	}
}

func TestLampsWin(t *testing.T) {
	rules := []Rule{clamp, {Name: "red", Kind: Red, Decides: true}, {Name: "green", Kind: Green, Decides: true}, {Name: "v", Kind: Vibration, High: 2, Decides: true}}
	for _, c := range []struct {
		i, red, green, v float64
		want             string
	}{{7, 1, 1, 0, Alarm}, {2, 0, 1, 0, Run}, {2, 0, 0, 0, Idle}, {0, 0, 0, 0, Off}, {0, 0, 0, 3, Run}} {
		var k Track
		if k.Step(rules, Timing{10, 0}, 1000, map[string]float64{"i": c.i, "red": c.red, "green": c.green, "v": c.v}); k.State != c.want {
			t.Errorf("%+v gives %s", c, k.State)
		}
	}
}

func TestTeach(t *testing.T) {
	off, idle := Learn([]float64{0, 0.1, 0.1, 0.2}), Learn([]float64{2, 2.1, 2.2, 2.4, 2.4})
	run := Learn([]float64{6, 7, 8, 9, 2.3, 7.5, 7, 8, 6.5, 7, 8, 9, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7})
	if l, q := Between(off, idle); q != Clear || l < 0.2 || l > 2 {
		t.Fatalf("%v %s", l, q)
	}
	if l, q := Between(idle, run); q != Clear || l < 2.4 || l > 6 {
		t.Fatalf("%v %s", l, q)
	}
	if _, q := Between(run, idle); q != Overlap {
		t.Fatal(q)
	}
	if s := Learn([]float64{1, 2, 3, 4, 5}); s.Median != 3 || math.Abs(s.Low-1.2) > 1e-9 {
		t.Fatalf("%+v", s)
	}
	if s := Slope([]float64{0, 1, 2}, []float64{4, 3.9, 3.8}); math.Abs(s+0.1) > 1e-9 {
		t.Fatal(s)
	}
	if p := Power(10, 400, 3, 0.8); math.Abs(p-5.5426) > 0.001 {
		t.Fatal(p)
	}
}
