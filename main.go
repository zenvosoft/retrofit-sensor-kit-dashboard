// Command retrofit-sensor-kit-dashboard shows what old machines do, from a few
// sensors that were added to them.
package main

import (
	"log"

	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/domain"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/handlers"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/auth"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/web"
	"zenvosoft.com/retrofit-sensor-kit-dashboard/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:      "Retrofit Dashboard",
		Tagline:   "Shows when old machines work, stand still or are off, from a current clamp, a light sensor or a counter that you add from the outside.",
		Accent:    "#b45309",
		Port:      8045,
		RoleNames: map[string]string{auth.Operator: "Machine operator", auth.Supervisor: "Maintenance engineer"},
		Nav: []web.NavItem{
			{Label: "Dashboard", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Stops", Path: "/stops", Role: auth.Viewer},
			{Label: "Machines", Path: "/machines", Role: auth.Viewer},
			{Label: "Sensor kits", Path: "/kits", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Load a logger file", Path: "/import", Role: auth.Supervisor},
			{Label: "Settings", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	app.OnStart(svc.Start)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
