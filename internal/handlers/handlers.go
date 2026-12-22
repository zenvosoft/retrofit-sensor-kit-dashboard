// Package handlers connects the web pages and the API to the domain.
package handlers

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/domain"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/auth"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/fault"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/web"
)

type server struct{ svc *domain.Service }

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	s := &server{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, s.dashboard)

	app.Page("GET /stops", auth.Viewer, s.stopList)
	app.Page("GET /stops/export.csv", auth.Viewer, s.stopExport)
	app.Page("POST /stops/{id}/reason", auth.Operator, s.stopReason)

	app.Page("GET /machines", auth.Viewer, s.machineList)
	app.Page("GET /machines/new", auth.Supervisor, s.machineNew)
	app.Page("POST /machines/new", auth.Supervisor, s.machineSave)
	app.Page("GET /machines/{id}", auth.Viewer, s.machineView)
	app.Page("GET /machines/{id}/edit", auth.Supervisor, s.machineEdit)
	app.Page("POST /machines/{id}/edit", auth.Supervisor, s.machineSave)
	app.Page("POST /machines/{id}/service", auth.Supervisor, s.machineService)

	app.Page("GET /kits", auth.Viewer, s.kitList)
	app.Page("GET /kits/new", auth.Supervisor, s.kitNew)
	app.Page("POST /kits/new", auth.Supervisor, s.kitSave)
	app.Page("GET /kits/{id}", auth.Viewer, s.kitView)
	app.Page("GET /kits/{id}/edit", auth.Supervisor, s.kitEdit)
	app.Page("POST /kits/{id}/edit", auth.Supervisor, s.kitSave)
	app.Page("POST /kits/{id}/move", auth.Supervisor, s.kitMove)
	app.Page("POST /kits/{id}/teach", auth.Supervisor, s.kitTeach)
	app.Page("POST /kits/{id}/limits", auth.Supervisor, s.kitLimits)
	app.Page("POST /lessons/{id}/delete", auth.Supervisor, s.lessonDelete)
	app.Page("GET /kits/{id}/sensors/new", auth.Supervisor, s.sensorNew)
	app.Page("POST /kits/{id}/sensors/new", auth.Supervisor, s.sensorSave)
	app.Page("GET /sensors/{id}/edit", auth.Supervisor, s.sensorEdit)
	app.Page("POST /sensors/{id}/edit", auth.Supervisor, s.sensorSave)
	app.Page("POST /sensors/{id}/check", auth.Operator, s.counterCheck)
	app.Page("POST /checks/{id}/apply", auth.Supervisor, s.checkApply)

	app.Page("GET /import", auth.Supervisor, s.importForm)
	app.Page("POST /import", auth.Supervisor, s.importFile)
	app.Page("GET /reports", auth.Viewer, s.reports)
	app.Page("GET /reports/export.csv", auth.Viewer, s.reportExport)
	app.Page("GET /settings", auth.Supervisor, s.settingsForm)
	app.Page("POST /settings", auth.Supervisor, s.settingsSave)

	app.API("POST /api/v1/readings", auth.Operator, s.apiReadings)
	app.API("GET /api/v1/machines", auth.Viewer, s.apiMachines)
	app.API("GET /api/v1/states", auth.Viewer, s.apiStates)
	app.API("GET /api/v1/alarms", auth.Viewer, s.apiAlarms)
}

func formFault(f *web.Form) error {
	if f.OK() {
		return nil
	}
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

// post runs a small form that belongs to one record and shows the page back.
func post(c *web.Ctx, back func(id int64) string, done string, run func(id int64, f *web.Form) error) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := run(id, c.Form()); err != nil {
		return err
	}
	return c.Redirect(back(id), "ok", done)
}

func to(format string) func(int64) string {
	return func(id int64) string { return fmt.Sprintf(format, id) }
}

func whole(n int64) string { return strconv.FormatInt(n, 10) }

func one(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func filled(c *web.Ctx, names ...string) *web.Form {
	v := map[string]string{}
	for _, n := range names {
		v[n] = c.Query(n)
	}
	return web.NewForm(v)
}

func (s *server) dashboard(c *web.Ctx) error {
	o, err := s.svc.Overview()
	if err != nil {
		return err
	}
	return c.Render("dashboard", "Dashboard", o)
}

// period reads from and to, both included.
func period(c *web.Ctx, days int) (f *web.Form, from, until time.Time) {
	f = filled(c, "from", "to", "machine", "open")
	from, until = f.Date("from", "From", false), f.Date("to", "To", false)
	if until.IsZero() {
		until = domain.DayStart(time.Now())
	}
	if from.IsZero() {
		from = until.AddDate(0, 0, 1-days)
	}
	if until.Before(from) {
		f.Fail("to", "The end date is before the start date.")
	}
	f.Values.Set("from", web.FormatDate(from))
	f.Values.Set("to", web.FormatDate(until))
	return f, from, until.AddDate(0, 0, 1)
}

type stopsPage struct {
	F        *web.Form
	Machines []web.Option
	Reasons  []string
	Rows     []domain.Stop
	Total    int
	Least    int64
	Pager    web.Pager
	Export   string
}

func (s *server) stops(c *web.Ctx) (*web.Form, []domain.Stop, error) {
	f, from, until := period(c, 7)
	machine, _ := strconv.ParseInt(c.Query("machine"), 10, 64) // anything else means all
	rows, err := s.svc.Stops(machine, c.Query("open") == "on", from, until)
	return f, rows, err
}

func (s *server) stopList(c *web.Ctx) error {
	f, rows, err := s.stops(c)
	if err != nil {
		return err
	}
	d := stopsPage{F: f, Total: len(rows), Export: "/stops/export.csv?" + c.R.URL.RawQuery}
	if d.Machines, err = s.machineOptions(); err != nil {
		return err
	}
	x, err := s.svc.Settings()
	if err != nil {
		return err
	}
	d.Reasons, d.Least = x.Reasons, x.StopMin
	d.Rows, d.Pager = web.Paginate(c, rows, 50)
	return c.Render("stops", "Stops", d)
}

func (s *server) stopExport(c *web.Ctx) error {
	_, list, err := s.stops(c)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, x := range list {
		rows = append(rows, []string{x.Machine.Code, x.Text(), stamp(x.Start()), stamp(x.End()), one(x.Length().Minutes()), one(x.Planned.Minutes()), x.Reason, x.Note, x.By})
	}
	return c.CSV("stops.csv", []string{"machine", "state", "from", "to", "minutes", "minutes_in_planned_time", "reason", "note", "by"}, rows)
}

func (s *server) stopReason(c *web.Ctx) error {
	back := func(int64) string { return "/stops?open=on" }
	return post(c, back, "Reason saved.", func(id int64, f *web.Form) error {
		reason, note := f.Text("reason", "Reason", 60, true), f.Text("note", "Note", 200, false)
		if err := formFault(f); err != nil {
			return err
		}
		return s.svc.GiveReason(c.Actor(), id, reason, note)
	})
}

type reportPage struct {
	F       *web.Form
	Rows    []domain.ReportRow
	Reasons []domain.ReasonRow
	Export  string
}

func (s *server) reports(c *web.Ctx) error {
	f, from, until := period(c, 7)
	d := reportPage{F: f, Export: "/reports/export.csv?" + c.R.URL.RawQuery}
	var err error
	if d.Rows, d.Reasons, err = s.svc.Report(from, until); err != nil {
		return err
	}
	return c.Render("reports", "Reports", d)
}

func (s *server) reportExport(c *web.Ctx) error {
	_, from, until := period(c, 7)
	list, _, err := s.svc.Report(from, until)
	if err != nil {
		return err
	}
	hours := func(sec int64) string { return strconv.FormatFloat(float64(sec)/3600, 'f', 2, 64) }
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		rows = append(rows, []string{r.Machine.Code, r.Machine.Name, r.Machine.Area, hours(r.All.Run), hours(r.All.Idle), hours(r.All.Off), hours(r.All.Alarm), hours(r.All.None), one(r.Utilisation()), one(r.Coverage()), one(r.All.Parts), one(r.All.KWh), strconv.Itoa(r.Stops), one(r.Average.Minutes())})
	}
	return c.CSV("machines.csv", []string{"machine", "name", "area", "working_h", "on_not_working_h", "off_h", "fault_h", "no_data_h", "utilisation_percent", "coverage_percent", "parts", "kwh_estimated", "stops", "average_stop_min"}, rows)
}

type importPage struct {
	F    *web.Form
	Kits []web.Option
}

func (s *server) importPage(c *web.Ctx, f *web.Form) error {
	kits, err := s.svc.Kits()
	if err != nil {
		return err
	}
	d := importPage{F: f}
	for _, k := range kits {
		if k.Active {
			d.Kits = append(d.Kits, web.Option{Value: k.Code, Label: k.Label()})
		}
	}
	if !f.OK() {
		return c.RenderInvalid("import", "Load a logger file", d)
	}
	return c.Render("import", "Load a logger file", d)
}

func (s *server) importForm(c *web.Ctx) error { return s.importPage(c, web.NewForm(nil)) }

func (s *server) importFile(c *web.Ctx) error {
	f := c.Form()
	kit := f.Text("kit", "Kit", 40, true)
	raw := []byte(f.Values.Get("text"))
	if strings.TrimSpace(string(raw)) == "" {
		var err error
		if raw, err = c.Upload("file"); err != nil && !f.Absorb(err) {
			return err
		}
	}
	if f.OK() {
		r, err := s.svc.ImportLog(kit, raw)
		if err == nil {
			msg := fmt.Sprintf("%d readings loaded, %d skipped because they were there or are too old.", r.Accepted, r.Skipped)
			if len(r.Unknown) > 0 {
				msg += " Columns without a sensor: " + strings.Join(r.Unknown, ", ") + "."
			}
			return c.Redirect("/import", "ok", msg)
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return s.importPage(c, f)
}

func (s *server) settingsForm(c *web.Ctx) error {
	x, err := s.svc.Settings()
	if err != nil {
		return err
	}
	return c.Render("settings", "Settings", web.NewForm(map[string]string{
		"stop_min": whole(x.StopMin), "raw_days": whole(x.RawDays), "state_days": whole(x.StateDays), "battery_days": whole(x.BatteryDays), "reasons": strings.Join(x.Reasons, "\n"),
	}))
}

func (s *server) settingsSave(c *web.Ctx) error {
	f := c.Form()
	in := domain.Settings{
		StopMin: f.Int("stop_min", "Shortest stop", 1, 240, true), RawDays: f.Int("raw_days", "Days for readings", 1, 90, true),
		StateDays: f.Int("state_days", "Days for states", 7, 730, true), BatteryDays: f.Int("battery_days", "Days before a battery is empty", 0, 365, true),
		Reasons: strings.Split(f.Text("reasons", "Reasons", 4000, true), "\n"),
	}
	if f.OK() {
		err := s.svc.SaveSettings(c.Actor(), in)
		if err == nil {
			return c.Redirect("/settings", "ok", "Settings saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("settings", "Settings", f)
}

func (s *server) apiReadings(c *web.Ctx) error {
	var in domain.Message
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	r, err := s.svc.Receive(in)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, r)
}

func (s *server) apiMachines(c *web.Ctx) error {
	rows, err := s.svc.Machines("", false)
	if err != nil {
		return err
	}
	type item struct {
		Code        string  `json:"code"`
		Name        string  `json:"name"`
		State       string  `json:"state"`
		Since       string  `json:"since,omitempty"`
		Reason      string  `json:"reason"`
		Kit         string  `json:"kit"`
		Utilisation float64 `json:"utilisation_today"`
		Parts       float64 `json:"parts_today"`
		KWh         float64 `json:"kwh_today_estimated"`
		Hours       float64 `json:"running_hours"`
	}
	out := make([]item, 0, len(rows))
	for _, m := range rows {
		out = append(out, item{m.Code, m.Name, m.Now, stamp(m.Since), m.Reason, m.Kit.Code, m.Today.Utilisation(), m.Today.All.Parts, m.Today.All.KWh, m.Hours})
	}
	return c.JSON(http.StatusOK, out)
}

func (s *server) apiStates(c *web.Ctx) error {
	id, err := s.svc.MachineID(c.Query("machine"))
	if err != nil {
		return err
	}
	day := time.Now()
	if q := c.Query("day"); q != "" {
		if day, err = time.ParseInLocation(time.DateOnly, q, time.Local); err != nil {
			return fault.Invalid("day", "day is a date such as 2026-03-01.")
		}
	}
	list, err := s.svc.StatesOf(id, day)
	if err != nil {
		return err
	}
	type item struct {
		State   string `json:"state"`
		From    string `json:"from"`
		To      string `json:"to"`
		Seconds int64  `json:"seconds"`
		Reason  string `json:"reason"`
	}
	out := make([]item, 0, len(list))
	for _, x := range list {
		out = append(out, item{x.State, stamp(x.Start()), stamp(x.End()), x.To - x.From, x.Reason})
	}
	return c.JSON(http.StatusOK, out)
}

func (s *server) apiAlarms(c *web.Ctx) error {
	o, err := s.svc.Overview()
	if err != nil {
		return err
	}
	type item struct {
		Code string `json:"code"`
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	out := make([]item, 0, len(o.Alarms))
	for _, a := range o.Alarms {
		out = append(out, item{a.Code, a.Kind, a.Text})
	}
	return c.JSON(http.StatusOK, map[string]any{"machines": len(o.Machines), "with_data": o.Seen, "working": o.Working, "alarms": out})
}
