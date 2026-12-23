package app

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containwire"
)

// The Deps the user handler gets leave no field unset when every input is wired.
func TestContainmentDeps_FullDepsLeaveNothingUnset(t *testing.T) {
	d := containmentDeps(fullDeps())
	if unset := containwire.UnsetFields(d); len(unset) > 0 {
		t.Fatalf("containment Deps has unset fields: %v", unset)
	}
}

// A missing input must not stop the boot: the Deps stay zero and the routes
// answer 503 containment_unavailable.
func TestContainmentDeps_MissingInputDoesNotPanic(t *testing.T) {
	deps := fullDeps()
	deps.CronJobs = nil
	d := containmentDeps(deps)
	if d.Containments != nil || d.Users != nil {
		t.Fatalf("want zero Deps after a Build error, got %+v", d)
	}
}

// Workers and packages feed the worker hold: without them the containment
// routes stay off (fail closed) rather than leaving a contained account's
// workers running.
func TestContainmentDeps_MissingWorkerInputsDisableTheRoutes(t *testing.T) {
	for name, mutate := range map[string]func(*Deps){
		"BackgroundWorkers": func(d *Deps) { d.BackgroundWorkers = nil },
		"Packages":          func(d *Deps) { d.Packages = nil },
	} {
		deps := fullDeps()
		mutate(&deps)
		if d := containmentDeps(deps); d.Containments != nil {
			t.Errorf("%s nil: want zero Deps, got %+v", name, d)
		}
	}
}
