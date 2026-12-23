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
