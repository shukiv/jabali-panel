package reconciler

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type containDockerRepo struct {
	gateDockerRepo
	apps    []*models.DockerApp
	markers map[string]bool
}

func (f *containDockerRepo) ListAll(context.Context) ([]*models.DockerApp, error) { return f.apps, nil }
func (f *containDockerRepo) SetContainStopped(_ context.Context, id string, v bool) error {
	if f.markers == nil {
		f.markers = map[string]bool{}
	}
	f.markers[id] = v
	return nil
}

func containFixture(cont *memContainmentRepo) (*Reconciler, *gateAgent, *containDockerRepo) {
	uid := "u1"
	repo := &containDockerRepo{apps: []*models.DockerApp{
		{ID: "run", UserID: &uid, Slug: "memos", Status: models.DockerAppStatusRunning},
		{ID: "stp", UserID: &uid, Slug: "memos", InstanceSlug: "memos-b", Status: models.DockerAppStatusStopped},
		{ID: "pnd", UserID: &uid, Slug: "memos", InstanceSlug: "memos-c", Status: models.DockerAppStatusPending},
	}}
	ag := &gateAgent{}
	r := &Reconciler{agent: ag, dockerApps: repo, accountContainments: cont, users: alice(), log: slog.Default()}
	return r, ag, repo
}

func dispatchedFor(ag *gateAgent, repo *containDockerRepo, id, slug string) bool {
	for _, cmd := range []string{"docker_app.install", "docker_app.update", "docker_app.status"} {
		for _, p := range ag.calls[cmd] {
			if p["slug"] == slug {
				return true
			}
		}
	}
	_, changed := repo.status[id]
	return changed
}

func TestReconcileDockerApps_ContainedOwnerAppsAreStoppedNotDispatched(t *testing.T) {
	cont := newMemCont()
	cont.rows["u1"] = &models.AccountContainment{UserID: "u1", Docker: true}
	r, ag, repo := containFixture(cont)
	r.reconcileDockerApps(context.Background())

	if got := ag.calls["docker_app.stop"]; len(got) != 1 || got[0]["slug"] != "memos" {
		t.Fatalf("want exactly the running app stopped, got %v", got)
	}
	if !repo.markers["run"] || repo.status["run"] != models.DockerAppStatusStopped {
		t.Fatalf("running app must be marked and stopped: markers=%v status=%v", repo.markers, repo.status)
	}
	if repo.markers["stp"] || repo.markers["pnd"] {
		t.Fatalf("stopped/pending apps carry no marker: %v", repo.markers)
	}
	if dispatchedFor(ag, repo, "pnd", "memos-c") || len(ag.calls["docker_app.install"]) != 0 || len(ag.calls["docker_app.update"]) != 0 {
		t.Fatal("no install/update/status dispatch for a contained owner")
	}
}

func TestReconcileDockerApps_UncontainedOwnerIsDispatchedAsBefore(t *testing.T) {
	r, ag, repo := containFixture(newMemCont())
	r.reconcileDockerApps(context.Background())
	if len(ag.calls["docker_app.stop"]) != 0 {
		t.Fatalf("an uncontained owner must not be stopped: %v", ag.calls["docker_app.stop"])
	}
	if !dispatchedFor(ag, repo, "pnd", "memos-c") {
		t.Fatal("control: an uncontained owner's pending app must be dispatched")
	}
}

func TestReconcileDockerApps_ContainmentListErrorDispatchesNoTenantApp(t *testing.T) {
	cont := newMemCont()
	cont.listErr = errors.New("db down")
	r, ag, repo := containFixture(cont)
	admin := &models.DockerApp{ID: "adm", Slug: "memos", InstanceSlug: "memos-admin", Status: models.DockerAppStatusRunning}
	repo.apps = append(repo.apps, admin)
	r.reconcileDockerApps(context.Background())

	for _, id := range []string{"run", "stp", "pnd"} {
		for _, a := range repo.apps {
			if a.ID == id && dispatchedFor(ag, repo, id, a.EffectiveSlug()) {
				t.Fatalf("tenant app %s dispatched on a containment read error", id)
			}
		}
	}
	if len(ag.calls["docker_app.stop"]) != 0 {
		t.Fatal("nothing is stopped or changed on a read error: keep the previous state")
	}
	if !dispatchedFor(ag, repo, "adm", "memos-admin") {
		t.Fatal("an admin (no owner) app proceeds on a containment read error")
	}
}
