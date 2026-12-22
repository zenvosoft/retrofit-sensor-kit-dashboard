package domain

import (
	"math"
	"strings"
	"testing"
	"time"

	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/audit"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/fault"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/store"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/signal"
)

type fixture struct {
	*Service
	t                    *testing.T
	clock                time.Time
	machine, kit, sensor int64
	pulses               int64
}

// start makes a machine with a kit that has a current clamp and a counter. The
// clock stands at noon of a Wednesday.
func start(t *testing.T) *fixture {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := &fixture{Service: New(db, audit.New(db)), t: t, clock: time.Date(2026, 3, 4, 12, 0, 0, 0, time.Local)}
	f.ok(db.Load())
	f.now = func() time.Time { return f.clock }
	f.machine, err = f.SaveMachine("eng", 0, Machine{Code: "lathe-1", Active: true, Volts: 400, Phases: 3, CosPhi: 0.8, Days: "12345", From: 360, To: 840, ServiceHours: 100, HoursStart: 1000})
	f.ok(err)
	f.kit, err = f.SaveKit("eng", 0, Kit{Code: "K1", Interval: 10, Hold: 20, BatteryLow: 3.3, Active: true})
	f.ok(err)
	f.sensor, err = f.SaveSensor("eng", f.kit, 0, Sensor{Name: "amps", Kind: signal.Current, Decides: true, Low: 1, High: 5, Active: true})
	f.ok(err)
	f.pulses, err = f.SaveSensor("eng", f.kit, 0, Sensor{Name: "n", Kind: signal.Pulse, Parts: 2, Timeout: 60, Active: true})
	f.ok(err)
	f.ok(f.MoveKit("eng", f.kit, f.machine, f.at("06:00")))
	return f
}

func (f *fixture) ok(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) refused(err error, part string) {
	f.t.Helper()
	if x, ok := fault.As(err); !ok || !strings.Contains(x.Message, part) {
		f.t.Fatalf("want a refusal with %q, got %v", part, err)
	}
}

func (f *fixture) at(hhmm string) time.Time {
	f.t.Helper()
	t, err := time.Parse("15:04", hhmm)
	f.ok(err)
	return time.Date(2026, 3, 4, t.Hour(), t.Minute(), 0, 0, time.Local)
}

// send fills the time from a up to b with one reading every ten seconds.
func (f *fixture) send(a, b string, amps float64, count func(i int) float64) Receipt {
	f.t.Helper()
	m := Message{Kit: "k1"}
	for i, t := 0, f.at(a); t.Before(f.at(b)); i, t = i+1, t.Add(10*time.Second) {
		v := map[string]float64{"amps": amps}
		if count != nil {
			v["n"] = count(i)
		}
		m.Readings = append(m.Readings, Reading{At: t, Values: v})
	}
	r, err := f.Receive(m)
	f.ok(err)
	return r
}

func (f *fixture) view() MachineView {
	f.t.Helper()
	v, err := f.MachineByID(f.machine, f.clock)
	f.ok(err)
	return v
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestDayOfALathe(t *testing.T) {
	f := start(t)
	f.send("06:00", "07:00", 2, nil)
	f.send("07:00", "09:00", 10, func(i int) float64 { return float64(i / 6) }) // one pulse a minute
	r := f.send("09:00", "10:00", 0, nil)
	if r.State != signal.Off || r.Accepted != 360 {
		t.Fatalf("%+v", r)
	}
	if again := f.send("09:00", "10:00", 0, nil); again.Accepted != 0 || again.Skipped != 360 {
		t.Fatalf("a repeated message must do no harm: %+v", again)
	}
	v := f.view()
	x := v.Of.All
	if x.Idle != 3600 || x.Run != 7200 || x.Off != 3590 || x.Pulses != 119 || x.Parts != 238 {
		t.Fatalf("%+v", x)
	}
	// 4.43 kW x 2 h + 1.109 kW x 1 h, less the first reading
	if !near(x.KWh, (signal.Power(10, 400, 3, 0.8)*7200+signal.Power(2, 400, 3, 0.8)*3590)/3600) {
		t.Fatalf("%v kWh", x.KWh)
	}
	if u := v.Of.Utilisation(); !near(u, 7200.0/14390*100) || !near(v.Hours, 1002) || v.Of.PlanSecs != 6*3600 {
		t.Fatalf("%v %% %v h %d", u, v.Hours, v.Of.PlanSecs)
	}
	if len(v.States) != 3 || len(v.Charts) != 1 || len(v.DayBars) != 3 || !near(v.DayBars[0].Left, 25) {
		t.Fatalf("%d states, %d charts, %+v", len(v.States), len(v.Charts), v.DayBars)
	}
	stops, err := f.Stops(0, true, f.at("00:00"), f.clock)
	f.ok(err)
	if len(stops) != 2 || stops[0].Planned != 3590*time.Second || !stops[0].Open {
		t.Fatalf("%+v", stops)
	}
	f.refused(f.GiveReason("op", stops[1].ID, "Magic", ""), "from the list")
	f.ok(f.GiveReason("op", stops[1].ID, "Setup", "New job"))
	f.refused(f.GiveReason("op", v.States[1].ID, "Setup", ""), "Only a stop")

	// Other limits: 2 A now counts as off. The reason stays with the stop.
	s, _, err := f.SensorByID(f.sensor)
	f.ok(err)
	s.Low = 3
	_, err = f.SaveSensor("eng", f.kit, s.ID, s)
	f.ok(err)
	v = f.view()
	if y := v.Of.All; y.Idle != 0 || y.Off != 7190 || y.Run != 7200 || y.Parts != 238 || !near(y.KWh, x.KWh) {
		t.Fatalf("%+v", y)
	}
	if last := v.States[2]; last.State != signal.Off || last.Reason != "Setup" {
		t.Fatalf("%+v", last)
	}
	rows, reasons, err := f.Report(f.at("00:00"), f.at("00:00").AddDate(0, 0, 1))
	f.ok(err)
	if rows[0].Stops != 2 || len(reasons) != 2 || reasons[0].Reason != "Setup" || reasons[0].Lost != time.Hour {
		t.Fatalf("%+v %+v", rows, reasons)
	}
}

func TestGapAndClock(t *testing.T) {
	f := start(t)
	f.send("06:00", "06:30", 10, nil)
	f.send("07:15", "07:30", 10, nil)
	x := f.view().Of.All
	// 06:30:00 is the end of the last known interval.
	if x.Run != 1800+890 || x.None != 2700 {
		t.Fatalf("%+v", x)
	}
	ago := 30.0
	r, err := f.Receive(Message{Kit: "K1", Readings: []Reading{{Ago: &ago, Values: map[string]float64{"amps": 1, "temp": 4}}}})
	f.ok(err)
	if r.Accepted != 1 || len(r.Unknown) != 1 || r.Unknown[0] != "temp" {
		t.Fatalf("%+v", r)
	}
	_, err = f.Receive(Message{Kit: "K1", Readings: []Reading{{At: f.clock.Add(time.Hour), Values: map[string]float64{"amps": 1}}}})
	f.refused(err, "1h0m0s ahead")
	_, err = f.Receive(Message{Kit: "K9", Readings: []Reading{{Values: map[string]float64{"amps": 1}}}})
	f.refused(err, "no kit")
}

func TestTeachAndMove(t *testing.T) {
	f := start(t)
	f.send("06:00", "06:10", 0.2, nil)
	f.send("06:10", "06:20", 3, nil)
	f.send("06:20", "06:40", 4.5, nil) // the lathe works, but 5 A is never reached
	if x := f.view().Of.All; x.Run != 0 {
		t.Fatalf("%+v", x)
	}
	f.refused(f.UseLessons("eng", f.kit), "do not give a limit")
	f.refused(f.Teach("eng", f.kit, signal.Off, f.at("08:00"), f.at("08:10")), "0 readings")
	f.refused(f.Teach("eng", f.kit, signal.Off, f.at("05:00"), f.at("06:10")), "came to this machine")
	f.ok(f.Teach("eng", f.kit, signal.Off, f.at("06:00"), f.at("06:09")))
	f.ok(f.Teach("eng", f.kit, signal.Idle, f.at("06:11"), f.at("06:19")))
	f.ok(f.Teach("eng", f.kit, signal.Run, f.at("06:21"), f.at("06:39")))
	f.ok(f.UseLessons("eng", f.kit))
	s, k, err := f.SensorByID(f.sensor)
	f.ok(err)
	if !near(s.Low, 1.6) || !near(s.High, 3.75) || k.TaughtAt.IsZero() {
		t.Fatalf("%v %v", s.Low, s.High)
	}
	if x := f.view().Of.All; x.Run != 1190 || x.Idle != 600 || x.Off != 600 {
		t.Fatalf("%+v", x)
	}
	other, err := f.SaveMachine("eng", 0, Machine{Code: "SAW", Active: true, Volts: 230, Phases: 1, CosPhi: 0.8})
	f.ok(err)
	f.ok(f.MoveKit("eng", f.kit, other, f.at("08:00")))
	f.send("08:00", "08:10", 4.5, nil)
	v, err := f.KitByID(f.kit)
	f.ok(err)
	if !v.TaughtAt.IsZero() || len(v.Lessons) != 0 {
		t.Fatal("lessons of the lathe must not count for the saw")
	}
	if x := f.view().Of.All; x.Run != 1190 {
		t.Fatalf("the lathe changed: %+v", x)
	}
	f.refused(f.MoveKit("eng", f.kit, f.machine, f.at("06:00")), "present place")
	f.refused(f.Teach("eng", f.kit, signal.Run, f.at("06:21"), f.at("06:39")), "came to this machine")
}

func TestCheckOfTheCounter(t *testing.T) {
	f := start(t)
	f.send("06:00", "07:00", 10, func(i int) float64 { return float64(i / 6) })
	id, err := f.AddCheck("op", f.pulses, f.at("06:00"), f.at("06:50"), 150, "")
	f.ok(err)
	v := f.view()
	c := v.Checks[0]
	if c.Pulses != 50 || c.Shown != 100 || !near(c.Error(), -33.333) || c.Factor() != 3 {
		t.Fatalf("%+v", c)
	}
	_, err = f.ApplyCheck("eng", id)
	f.ok(err)
	_, err = f.ApplyCheck("eng", id)
	f.refused(err, "no new factor")
	if s, _, _ := f.SensorByID(f.pulses); s.Parts != 3 {
		t.Fatal(s.Parts)
	}
	_, err = f.AddCheck("op", f.pulses, f.at("08:00"), f.at("08:50"), 150, "")
	f.refused(err, "no readings")
}

func TestAlarmsAndService(t *testing.T) {
	f := start(t)
	f.clock = f.at("06:10")
	f.send("06:00", "06:10", 10, nil)
	texts := func() string {
		var out []string
		for _, a := range f.view().Alarms {
			out = append(out, a.Text)
		}
		return strings.Join(out, "; ")
	}
	if got := texts(); got != "n is missing in the readings" {
		t.Fatal(got)
	}
	f.clock = f.at("06:40")
	if v := f.view(); v.Now != signal.None || !strings.Contains(texts(), "silent since 4 Mar 06:10") {
		t.Fatalf("%s %s", v.Now, texts())
	}
	// Ten days with 0.02 V less each day: (3.6 - 3.3) / 0.02 = 15 days.
	f.clock = f.at("12:00")
	for i := range 10 {
		f.clock = f.clock.AddDate(0, 0, 1)
		_, err := f.Receive(Message{Kit: "K1", Battery: 3.78 - 0.02*float64(i), Readings: []Reading{{Values: map[string]float64{"amps": 0, "n": 1}}}})
		f.ok(err)
	}
	if got := texts(); !strings.Contains(got, "about 15 more days") {
		t.Fatal(got)
	}
	m := f.view().Machine
	m.HoursStart, m.ServiceHours = 1200, 0.1
	_, err := f.SaveMachine("eng", m.ID, m)
	f.ok(err)
	if got := texts(); !strings.Contains(got, "Service is due since") {
		t.Fatal(got)
	}
	f.ok(f.Service.Service("eng", m.ID, "Oil"))
	if v := f.view(); !near(v.ServiceLeft(), 0.1) || !near(v.Hours, 1200+590.0/3600) && !near(v.Hours, 1200+600.0/3600) {
		t.Fatalf("%v %v", v.ServiceLeft(), v.Hours)
	}
}

func TestPlannedTime(t *testing.T) {
	night := Machine{Days: "5", From: 22 * 60, To: 6 * 60} // from Friday evening
	fri := time.Date(2026, 3, 6, 0, 0, 0, 0, time.Local)
	for _, c := range []struct {
		h    float64
		want bool
	}{{3, false}, {21.5, false}, {22, true}, {26, true}, {29.9, true}, {30, false}, {46, false}} {
		if got := night.Planned(fri.Add(time.Duration(c.h * float64(time.Hour)))); got != c.want {
			t.Errorf("Friday + %v h: %v", c.h, got)
		}
	}
	if all := (Machine{Days: "7"}); !all.Planned(fri.AddDate(0, 0, 2)) || all.Planned(fri) {
		t.Error("around the clock on Sunday only")
	}
}

func TestLoggerFile(t *testing.T) {
	f := start(t)
	r, err := f.ImportLog("K1", []byte("time;amps;n\n2026-03-04 06:00;0,5;1\n2026-03-04 06:01;7,5;2\n"))
	f.ok(err)
	if r.Accepted != 2 || f.view().Kit.Track.Seen["amps"].Value != 7.5 {
		t.Fatalf("%+v", r)
	}
	for in, want := range map[string]string{
		"a,b\n1,2\n":                      "no column named time",
		"time,amps\nnoon,2\n":             "Line 2: the time",
		"time,amps\n2026-03-04 07:00,x\n": "not a number",
		"time,amps\n2026-03-04 07:00,1\n2026-03-04 06:00,1\n": "must go up",
		`{"kit":"K2","readings":[]}`:                          "from the kit K2",
		`{"readings":[{"ago":5}]}`:                            "needs at",
		"\x00":                                                "not a text file",
	} {
		_, err := f.ImportLog("K1", []byte(in))
		f.refused(err, want)
	}
}

func TestPrune(t *testing.T) {
	f := start(t)
	f.send("06:00", "07:00", 10, nil)
	f.clock = f.clock.AddDate(0, 0, 200)
	f.ok(f.Prune())
	v := f.view()
	if !near(v.Hours, 1000+3590.0/3600) {
		t.Fatal("the hour meter lost time: ", v.Hours)
	}
	f.ok(f.db.View(func(tx *store.Tx) error {
		if n := f.blocks.Count(tx, nil); n != 0 {
			t.Fatalf("%d blocks left", n)
		}
		return nil
	}))
	_, err := f.Receive(Message{Kit: "K1", Readings: []Reading{{Values: map[string]float64{"amps": 0, "n": 1}}}})
	f.ok(err)
}
