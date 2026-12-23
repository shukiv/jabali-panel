package app

import "testing"

// C2b-4: the Docker handlers refuse a bring-up for a contained(docker) owner
// only if they hold the containment reader. Build both configs the way
// production does (from a fully wired Deps) and fail if it is nil.
func TestDockerHandlerConfigsCarryTheContainmentReader(t *testing.T) {
	deps := fullDeps()
	if deps.AccountContainments == nil {
		t.Fatal("fullDeps lost AccountContainments")
	}
	if adminDockerAppConfig(deps).Containments == nil {
		t.Error("admin docker-app handler config has no containment reader")
	}
	if tenantDockerAppConfig(deps).Containments == nil {
		t.Error("tenant docker-app handler config has no containment reader")
	}
}
