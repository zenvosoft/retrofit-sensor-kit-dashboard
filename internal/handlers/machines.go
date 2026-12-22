package handlers

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/domain"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/web"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/signal"
)

func (s *server) machineOptions() ([]web.Option, error) {
	rows, err := s.svc.Machines("", false)
	var out []web.Option
	for _, m := range rows {
		out = append(out, web.Option{Value: web.IDString(m.ID), Label: m.Label()})
	}
	return out, err
}

type machinesPage struct {
	F     *web.Form
	Rows  []domain.MachineRow
	Pager web.Pager
}

func (s *server) machineList(c *web.Ctx) error {
	d := machinesPage{F: filled(c, "q", "all")}
	rows, err := s.svc.Machines(c.Query("q"), c.Query("all") == "on")
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, rows, 50)
	return c.Render("machines", "Machines", d)
}

var phases = []web.Option{{Value: "3", Label: "Three phases"}, {Value: "1", Label: "One phase"}}

type weekday struct{ Field, Label string }

var weekdays = []weekday{{"d1", "Mon"}, {"d2", "Tue"}, {"d3", "Wed"}, {"d4", "Thu"}, {"d5", "Fri"}, {"d6", "Sat"}, {"d7", "Sun"}}

type machineForm struct {
	F                   *web.Form
	Title, Action, Back string
	Phases              []web.Option
	Weekdays            []weekday
}

func machineData(f *web.Form, id int64) machineForm {
	d := machineForm{f, "Add machine", "/machines/new", "/machines", phases, weekdays}
	if id != 0 {
		d.Title, d.Action, d.Back = "Edit machine", fmt.Sprintf("/machines/%d/edit", id), fmt.Sprintf("/machines/%d", id)
	}
	return d
}

func (s *server) machineNew(c *web.Ctx) error {
	d := machineData(web.NewForm(map[string]string{
		"active": "on", "volts": "400", "phases": "3", "cos_phi": "0.8", "from": "06:00", "to": "14:00",
		"d1": "on", "d2": "on", "d3": "on", "d4": "on", "d5": "on", "ideal_sec": "0", "hours_start": "0", "service_hours": "0",
	}), 0)
	return c.Render("machine_form", d.Title, d)
}

func clockText(minutes int64) string { return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60) }

func (s *server) machineEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, err := s.svc.MachineByID(id, time.Now())
	if err != nil {
		return err
	}
	v := map[string]string{
		"code": m.Code, "name": m.Name, "area": m.Area, "maker": m.Maker, "notes": m.Notes, "active": web.Checked(m.Active),
		"volts": web.FormatFloat(m.Volts), "phases": whole(m.Phases), "cos_phi": web.FormatFloat(m.CosPhi), "ideal_sec": web.FormatFloat(m.IdealSec),
		"from": clockText(m.From), "to": clockText(m.To), "hours_start": web.FormatFloat(m.HoursStart), "service_hours": web.FormatFloat(m.ServiceHours),
	}
	if m.Year > 0 {
		v["year"] = whole(m.Year)
	}
	for _, d := range m.Days {
		v["d"+string(d)] = "on"
	}
	d := machineData(web.NewForm(v), id)
	return c.Render("machine_form", d.Title, d)
}

// minutes reads a time of day.
func minutes(f *web.Form, name, label string) int64 {
	v := f.Text(name, label, 5, true)
	t, err := time.Parse("15:04", v)
	if err != nil && v != "" {
		f.Fail(name, label+" is a time such as 06:00.")
	}
	return int64(t.Hour()*60 + t.Minute())
}

func (s *server) machineSave(c *web.Ctx) error {
	var id int64
	var err error
	if c.R.PathValue("id") != "" {
		if id, err = c.PathID(); err != nil {
			return err
		}
	}
	f := c.Form()
	ph, _ := strconv.ParseInt(f.Choice("phases", "Phases", phases, true), 10, 64) // Choice allows only numbers
	in := domain.Machine{
		Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 100, false), Area: f.Text("area", "Area", 60, false), Maker: f.Text("maker", "Maker and type", 100, false),
		Year: f.Int("year", "Year", 1850, 2200, false), Notes: f.Text("notes", "Notes", 2000, false), Active: f.Bool("active"),
		Volts: f.Float("volts", "Voltage", 12, 1000, true), Phases: ph, CosPhi: f.Float("cos_phi", "Power factor", 0.1, 1, true), IdealSec: f.Float("ideal_sec", "Seconds for a part", 0, 86400, false),
		From: minutes(f, "from", "Start"), To: minutes(f, "to", "End"), HoursStart: f.Float("hours_start", "Running hours before", 0, 1e6, false), ServiceHours: f.Float("service_hours", "Service interval", 0, 1e5, false),
	}
	for _, d := range weekdays {
		if f.Bool(d.Field) {
			in.Days += strings.TrimPrefix(d.Field, "d")
		}
	}
	d := machineData(f, id)
	if f.OK() {
		if id, err = s.svc.SaveMachine(c.Actor(), id, in); err == nil {
			return c.Redirect(fmt.Sprintf("/machines/%d", id), "ok", "Machine saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("machine_form", d.Title, d)
}

type machinePage struct {
	domain.MachineView
	F     *web.Form
	Prev  string
	Next  string
	Until string
	Hour  string
	Use   []web.Point
}

func (s *server) machineView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := filled(c, "day")
	day := f.Date("day", "Day", false)
	if day.IsZero() {
		day = time.Now()
	}
	v, err := s.svc.MachineByID(id, day)
	if err != nil {
		return err
	}
	f.Values.Set("day", web.FormatDate(v.Day))
	now := time.Now()
	d := machinePage{MachineView: v, F: f, Prev: web.FormatDate(v.Day.AddDate(0, 0, -1)), Until: web.FormatDateTime(now), Hour: web.FormatDateTime(now.Add(-time.Hour))}
	if next := v.Day.AddDate(0, 0, 1); !next.After(now) {
		d.Next = web.FormatDate(next)
	}
	for _, x := range v.Week {
		d.Use = append(d.Use, web.Point{Label: x.Day.Format("Mon 2"), Value: x.Utilisation(), Text: fmt.Sprintf("%.0f%%", x.Utilisation())})
	}
	d.States = d.States[:min(len(d.States), 100)]
	d.History = d.History[:min(len(d.History), 30)]
	return c.Render("machine", v.Code, d)
}

func (s *server) machineService(c *web.Ctx) error {
	return post(c, to("/machines/%d"), "Service noted. The interval starts again.", func(id int64, f *web.Form) error {
		note := f.Text("note", "What was done", 300, true)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.Service(c.Actor(), id, note)
	})
}

func (s *server) kitList(c *web.Ctx) error {
	rows, err := s.svc.Kits()
	if err != nil {
		return err
	}
	return c.Render("kits", "Sensor kits", rows)
}

type kitForm struct {
	F                   *web.Form
	Title, Action, Back string
}

func kitData(f *web.Form, id int64) kitForm {
	d := kitForm{f, "Add sensor kit", "/kits/new", "/kits"}
	if id != 0 {
		d.Title, d.Action, d.Back = "Edit sensor kit", fmt.Sprintf("/kits/%d/edit", id), fmt.Sprintf("/kits/%d", id)
	}
	return d
}

func (s *server) kitNew(c *web.Ctx) error {
	d := kitData(web.NewForm(map[string]string{"interval": "10", "hold": "20", "battery_low": "0", "active": "on"}), 0)
	return c.Render("kit_form", d.Title, d)
}

func (s *server) kitEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	k, err := s.svc.KitByID(id)
	if err != nil {
		return err
	}
	d := kitData(web.NewForm(map[string]string{
		"code": k.Code, "name": k.Name, "hardware": k.Hardware, "interval": whole(k.Interval), "hold": whole(k.Hold),
		"battery_low": web.FormatFloat(k.BatteryLow), "notes": k.Notes, "active": web.Checked(k.Active),
	}), id)
	return c.Render("kit_form", d.Title, d)
}

func (s *server) kitSave(c *web.Ctx) error {
	var id int64
	var err error
	if c.R.PathValue("id") != "" {
		if id, err = c.PathID(); err != nil {
			return err
		}
	}
	f := c.Form()
	in := domain.Kit{
		Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 100, false), Hardware: f.Text("hardware", "Hardware", 200, false),
		Interval: f.Int("interval", "Seconds between readings", 1, 3600, true), Hold: f.Int("hold", "Seconds for a new state", 0, 3600, true),
		BatteryLow: f.Float("battery_low", "Empty battery", 0, 100, false), Notes: f.Text("notes", "Notes", 2000, false), Active: f.Bool("active"),
	}
	d := kitData(f, id)
	if f.OK() {
		if id, err = s.svc.SaveKit(c.Actor(), id, in); err == nil {
			return c.Redirect(fmt.Sprintf("/kits/%d", id), "ok", "Sensor kit saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("kit_form", d.Title, d)
}

var lessonStates = []web.Option{{Value: signal.Off, Label: "It was off"}, {Value: signal.Idle, Label: "It was on and did not work"}, {Value: signal.Run, Label: "It worked"}}

type kitPage struct {
	domain.KitView
	Machines []web.Option
	States   []web.Option
	Now      string
	Before   string
}

func (s *server) kitView(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := s.svc.KitByID(id)
	if err != nil {
		return err
	}
	d := kitPage{KitView: v, States: lessonStates, Now: web.FormatDateTime(time.Now()), Before: web.FormatDateTime(time.Now().Add(-5 * time.Minute))}
	list, err := s.svc.Machines("", false)
	if err != nil {
		return err
	}
	for _, m := range list {
		if m.Kit.ID == 0 {
			d.Machines = append(d.Machines, web.Option{Value: web.IDString(m.ID), Label: m.Label()})
		}
	}
	d.History = d.History[:min(len(d.History), 30)]
	return c.Render("kit", v.Code, d)
}

func (s *server) kitMove(c *web.Ctx) error {
	return post(c, to("/kits/%d"), "Kit moved.", func(id int64, f *web.Form) error {
		machine, at := f.ID("machine_id", "Machine", false), f.DateTime("at", "Time", false)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.MoveKit(c.Actor(), id, machine, at)
	})
}

func (s *server) kitTeach(c *web.Ctx) error {
	return post(c, to("/kits/%d"), "Lesson saved.", func(id int64, f *web.Form) error {
		state, from, until := f.Choice("state", "State", lessonStates, true), f.DateTime("from", "From", true), f.DateTime("to", "To", true)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.Teach(c.Actor(), id, state, from, until)
	})
}

func (s *server) kitLimits(c *web.Ctx) error {
	return post(c, to("/kits/%d"), "Limits set. The stored readings were evaluated again.", func(id int64, _ *web.Form) error {
		return s.svc.UseLessons(c.Actor(), id)
	})
}

func (s *server) lessonDelete(c *web.Ctx) error {
	kit := int64(0)
	return post(c, func(int64) string { return fmt.Sprintf("/kits/%d", kit) }, "Lesson deleted.", func(id int64, _ *web.Form) error {
		var err error
		kit, err = s.svc.ForgetLesson(c.Actor(), id)
		return err
	})
}

var sensorKinds = func() []web.Option {
	var out []web.Option
	for _, k := range []string{signal.Current, signal.Vibration, signal.Green, signal.Yellow, signal.Red, signal.Pulse, signal.Other} {
		out = append(out, web.Option{Value: k, Label: domain.KindText(k)})
	}
	return out
}()

type sensorForm struct {
	F                   *web.Form
	Title, Action, Back string
	Kinds               []web.Option
	Unknown             []string
}

func (s *server) sensorNew(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	k, err := s.svc.KitByID(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"decides": "on", "active": "on", "low": "0", "high": "0", "min": "0", "max": "0", "parts": "1", "timeout": "60", "per_min": "0", "name": c.Query("name")})
	return c.Render("sensor_form", "Add sensor", sensorForm{f, "Add sensor to " + k.Code, fmt.Sprintf("/kits/%d/sensors/new", id), fmt.Sprintf("/kits/%d", id), sensorKinds, k.Unknown})
}

func (s *server) sensorEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	x, k, err := s.svc.SensorByID(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{
		"name": x.Name, "label": x.Label, "kind": x.Kind, "unit": x.Unit, "decides": web.Checked(x.Decides), "active": web.Checked(x.Active),
		"low": web.FormatFloat(x.Low), "high": web.FormatFloat(x.High), "min": web.FormatFloat(x.Min), "max": web.FormatFloat(x.Max),
		"parts": web.FormatFloat(x.Parts), "timeout": whole(x.Timeout), "per_min": web.FormatFloat(x.PerMin),
	})
	return c.Render("sensor_form", "Edit sensor", sensorForm{f, "Edit sensor of " + k.Code, fmt.Sprintf("/sensors/%d/edit", id), fmt.Sprintf("/kits/%d", k.ID), sensorKinds, nil})
}

func (s *server) sensorSave(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	kit, sensor := id, int64(0)
	d := sensorForm{Title: "Add sensor", Action: fmt.Sprintf("/kits/%d/sensors/new", id), Kinds: sensorKinds}
	if strings.HasPrefix(c.R.URL.Path, "/sensors/") {
		_, k, err := s.svc.SensorByID(id)
		if err != nil {
			return err
		}
		kit, sensor = k.ID, id
		d.Title, d.Action = "Edit sensor", fmt.Sprintf("/sensors/%d/edit", id)
	}
	d.Back = fmt.Sprintf("/kits/%d", kit)
	f := c.Form()
	d.F = f
	const big = 1e9
	in := domain.Sensor{
		Name: f.Text("name", "Name", 40, true), Label: f.Text("label", "Label", 60, false), Kind: f.Choice("kind", "Kind", sensorKinds, true), Unit: f.Text("unit", "Unit", 15, false),
		Decides: f.Bool("decides"), Active: f.Bool("active"), Low: f.Float("low", "Limit for on", 0, big, false), High: f.Float("high", "Limit for working", 0, big, false),
		Min: f.Float("min", "Lowest value", -big, big, false), Max: f.Float("max", "Highest value", -big, big, false),
		Parts: f.Float("parts", "Parts for each pulse", 0, 10000, false), Timeout: f.Int("timeout", "Seconds", 0, 86400, false), PerMin: f.Float("per_min", "Pulses per minute", 0, big, false),
	}
	if f.OK() {
		if _, err = s.svc.SaveSensor(c.Actor(), kit, sensor, in); err == nil {
			return c.Redirect(d.Back, "ok", "Sensor saved. The stored readings were evaluated again.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("sensor_form", d.Title, d)
}

func (s *server) counterCheck(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	_, k, err := s.svc.SensorByID(id)
	if err != nil {
		return err
	}
	return post(c, func(int64) string { return fmt.Sprintf("/machines/%d#checks", k.MachineID) }, "Check saved.", func(id int64, f *web.Form) error {
		from, until := f.DateTime("from", "From", true), f.DateTime("to", "To", true)
		counted, note := f.Float("counted", "Counted parts", 0, 1e6, true), f.Text("note", "Note", 200, false)
		if err := formFault(f); err != nil {
			return err
		}
		_, err := s.svc.AddCheck(c.Actor(), id, from, until, counted, note)
		return err
	})
}

func (s *server) checkApply(c *web.Ctx) error {
	machine := int64(0)
	return post(c, func(int64) string { return fmt.Sprintf("/machines/%d", machine) }, "The counter uses the new factor from now on.", func(id int64, _ *web.Form) error {
		var err error
		machine, err = s.svc.ApplyCheck(c.Actor(), id)
		return err
	})
}
