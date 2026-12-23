package containops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// memDockerApps is an in-memory DockerAppRepository: only the methods the
// docker effect uses are real, the embedded nil interface panics on the rest.
type memDockerApps struct {
	repository.DockerAppRepository
	apps []*models.DockerApp
}

func (m *memDockerApps) ListByUserID(_ context.Context, uid string) ([]*models.DockerApp, error) {
	var out []*models.DockerApp
	for _, a := range m.apps {
		if a.UserID != nil && *a.UserID == uid {
			out = append(out, a)
		}
	}
	return out, nil
}

func (m *memDockerApps) find(id string) *models.DockerApp {
	for _, a := range m.apps {
		if a.ID == id {
			return a
		}
	}
	return nil
}

func (m *memDockerApps) UpdateStatus(_ context.Context, id, status string, _ *string) error {
	m.find(id).Status = status
	return nil
}

func (m *memDockerApps) SetContainStopped(_ context.Context, id string, v bool) error {
	m.find(id).ContainStopped = v
	return nil
}

func dockerFixture(user *models.User) (*memDockerApps, *agent.MockClient, Deps) {
	uid := user.ID
	apps := &memDockerApps{apps: []*models.DockerApp{
		{ID: "run", UserID: &uid, Slug: "memos", InstanceSlug: "memos-a", Status: models.DockerAppStatusRunning},
		{ID: "stp", UserID: &uid, Slug: "memos", InstanceSlug: "memos-b", Status: models.DockerAppStatusStopped},
	}}
	ag := agent.NewMockClient().On("docker_app.stop", map[string]any{}).On("docker_app.start", map[string]any{})
	users := &memUsers{u: user}
	contained := newMemContainmentRepo()
	d := Deps{
		Containments: contained,
		Users:        users,
		Apply:        func(context.Context) []string { return nil },
		DockerStop:   NewDockerStop(apps, ag, nil),
		DockerStart:  NewDockerStart(apps, contained, ag, nil, OwnerSuspended(users), nil),
	}
	return apps, ag, d
}

type memUsers struct{ u *models.User }

func (m *memUsers) FindByID(context.Context, string) (*models.User, error) { return m.u, nil }

func callsOf(ag *agent.MockClient, cmd string) int {
	n := 0
	for _, c := range ag.Calls() {
		if c.Command == cmd {
			n++
		}
	}
	return n
}

func TestContainDocker_StopsRunningAppsOnly(t *testing.T) {
	u := mustUser("alice", 1000, false)
	apps, ag, d := dockerFixture(u)
	_, err := Contain(context.Background(), d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true}, Source: "manual"})
	if err != nil {
		t.Fatalf("Contain{Docker} must be supported, got %v", err)
	}
	if errors.Is(err, ErrEffectNotSupported) {
		t.Fatal("docker still reported unsupported")
	}
	if got := callsOf(ag, "docker_app.stop"); got != 2 {
		t.Fatalf("want a stop for the running app and the stopped one (safety net), got %d", got)
	}
	run, stp := apps.find("run"), apps.find("stp")
	if !run.ContainStopped || run.Status != models.DockerAppStatusStopped {
		t.Fatalf("running app: marker=%v status=%s", run.ContainStopped, run.Status)
	}
	if stp.ContainStopped {
		t.Fatal("an already-stopped app must carry no marker")
	}
}

func TestContainDocker_StopFailureIsAWarningAndKeepsNoMarker(t *testing.T) {
	u := mustUser("alice", 1000, false)
	apps, ag, d := dockerFixture(u)
	ag.OnError("docker_app.stop", errors.New("boom"))
	res, err := Contain(context.Background(), d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true}, Source: "manual"})
	if err != nil {
		t.Fatalf("a failed stop must not abort: %v", err)
	}
	if len(res.Warnings) == 0 || apps.find("run").ContainStopped {
		t.Fatalf("want a warning and no marker, got %v marker=%v", res.Warnings, apps.find("run").ContainStopped)
	}
}

func TestReleaseDocker_StartsMarkedAppsOnly(t *testing.T) {
	u := mustUser("alice", 1000, false)
	apps, ag, d := dockerFixture(u)
	ctx := context.Background()
	if _, err := Contain(ctx, d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true}, Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Release(ctx, d, u, nil); err != nil {
		t.Fatal(err)
	}
	if got := callsOf(ag, "docker_app.start"); got != 1 {
		t.Fatalf("want exactly the marked app started, got %d starts", got)
	}
	if apps.find("run").Status != models.DockerAppStatusRunning || apps.find("run").ContainStopped {
		t.Fatalf("marked app not restarted/cleared: %+v", apps.find("run"))
	}
	if apps.find("stp").Status != models.DockerAppStatusStopped {
		t.Fatal("the app stopped before containment must stay stopped")
	}
}

func TestReleaseDocker_SuspendedOwnerStartsNothingButClearsMarkers(t *testing.T) {
	u := mustUser("alice", 1000, false)
	u.Suspended = true
	apps, ag, d := dockerFixture(u)
	ctx := context.Background()
	if _, err := Contain(ctx, d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true}, Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Release(ctx, d, u, &Effects{Docker: true}); err != nil {
		t.Fatal(err)
	}
	if got := callsOf(ag, "docker_app.start"); got != 0 {
		t.Fatalf("suspended owner: want 0 starts, got %d", got)
	}
	if apps.find("run").ContainStopped || apps.find("run").Status != models.DockerAppStatusStopped {
		t.Fatalf("marker must clear and the app stay stopped: %+v", apps.find("run"))
	}
}

func TestReleaseDocker_PartialReleaseOfOtherEffectLeavesAppsStopped(t *testing.T) {
	u := mustUser("alice", 1000, false)
	apps, ag, d := dockerFixture(u)
	ctx := context.Background()
	if _, err := Contain(ctx, d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true, Egress: true}, Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Release(ctx, d, u, &Effects{Egress: true}); err != nil {
		t.Fatal(err)
	}
	if callsOf(ag, "docker_app.start") != 0 || !apps.find("run").ContainStopped {
		t.Fatal("releasing egress only must not start Docker apps or clear markers")
	}
	if _, err := Release(ctx, d, u, &Effects{Docker: true}); err != nil {
		t.Fatal(err)
	}
	if callsOf(ag, "docker_app.start") != 1 {
		t.Fatal("releasing docker must start the marked app")
	}
}

type errGetter struct{}

func (errGetter) Get(context.Context, string) (*models.AccountContainment, error) {
	return nil, errors.New("db down")
}

func TestDockerGuard(t *testing.T) {
	ctx := context.Background()
	uid := "u1"
	repo := newMemContainmentRepo()
	if err := DockerGuard(ctx, repo, &uid); err != nil {
		t.Fatalf("not contained: %v", err)
	}
	repo.rows[uid] = &models.AccountContainment{UserID: uid, Egress: true}
	if err := DockerGuard(ctx, repo, &uid); err != nil {
		t.Fatalf("egress-only containment must not refuse Docker: %v", err)
	}
	repo.rows[uid].Docker = true
	if err := DockerGuard(ctx, repo, &uid); !errors.Is(err, ErrAccountContained) {
		t.Fatalf("want ErrAccountContained, got %v", err)
	}
	if err := DockerGuard(ctx, repo, nil); err != nil {
		t.Fatalf("admin app (nil owner) must pass: %v", err)
	}
	if err := DockerGuard(ctx, errGetter{}, &uid); !errors.Is(err, ErrContainmentUnreadable) || errors.Is(err, ErrAccountContained) {
		t.Fatalf("a read error must refuse as unreadable, never as contained, got %v", err)
	}
}

func TestReleaseDocker_RecontainedMeanwhileStartsNothing(t *testing.T) {
	u := mustUser("alice", 1000, false)
	apps, ag, d := dockerFixture(u)
	ctx := context.Background()
	if _, err := Contain(ctx, d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true}, Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	// The record is back (a new Contain raced the release) when DockerStart runs.
	d.Containments.(*memContainmentRepo).rows[u.ID] = &models.AccountContainment{UserID: u.ID, Docker: true}
	if w := d.DockerStart(ctx, u.ID); len(w) == 0 {
		t.Fatal("want a refusal warning")
	}
	if callsOf(ag, "docker_app.start") != 0 || !apps.find("run").ContainStopped {
		t.Fatal("a re-contained owner's app must stay stopped and marked")
	}
}

func TestContainDocker_StopsEveryAppButMarksOnlyLiveOnes(t *testing.T) {
	u := mustUser("alice", 1000, false)
	apps, ag, d := dockerFixture(u)
	uid := u.ID
	apps.apps = append(apps.apps,
		&models.DockerApp{ID: "fld", UserID: &uid, Slug: "memos", InstanceSlug: "memos-f", Status: models.DockerAppStatusFailed},
		&models.DockerApp{ID: "pnd", UserID: &uid, Slug: "memos", InstanceSlug: "memos-p", Status: models.DockerAppStatusPending},
		&models.DockerApp{ID: "del", UserID: &uid, Slug: "memos", InstanceSlug: "memos-d", Status: models.DockerAppStatusDeleted},
	)
	if _, err := Contain(context.Background(), d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true}, Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	stopped := map[string]bool{}
	for _, c := range ag.Calls() {
		if c.Command == "docker_app.stop" {
			stopped[string(c.Params)] = true
		}
	}
	for _, slug := range []string{"memos-a", "memos-b", "memos-f"} {
		if !stopped[`{"slug":"`+slug+`"}`] {
			t.Errorf("want docker_app.stop for %s, got %v", slug, stopped)
		}
	}
	if len(stopped) != 3 {
		t.Errorf("pending and deleted must get no agent call, got %v", stopped)
	}
	if !apps.find("run").ContainStopped || apps.find("run").Status != models.DockerAppStatusStopped {
		t.Error("running app: want marker + stopped")
	}
	for _, id := range []string{"stp", "fld"} {
		if apps.find(id).ContainStopped {
			t.Errorf("%s must not get the marker", id)
		}
	}
	if apps.find("fld").Status != models.DockerAppStatusFailed || apps.find("stp").Status != models.DockerAppStatusStopped {
		t.Error("stopped/failed rows keep their status")
	}
}

func TestContainDocker_SafetyNetStopFailureIsOnlyAWarning(t *testing.T) {
	u := mustUser("alice", 1000, false)
	apps, ag, d := dockerFixture(u)
	apps.apps = apps.apps[1:] // only the stopped row
	ag.OnError("docker_app.stop", errors.New("boom"))
	res, err := Contain(context.Background(), d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true}, Source: "manual"})
	if err != nil || len(res.Warnings) != 1 || res.Warnings[0] != "docker_stop_failed: memos-b: boom" {
		t.Fatalf("want one docker_stop_failed warning, got %v err=%v", res.Warnings, err)
	}
}

func TestContainDocker_NotFoundStopOnNonLiveRowIsSilent(t *testing.T) {
	notFound := &agent.AgentError{Code: agent.CodeNotFound, Message: "compose.yml missing"}
	u := mustUser("alice", 1000, false)
	apps, ag, d := dockerFixture(u)
	uid := u.ID
	apps.apps = []*models.DockerApp{{ID: "fld", UserID: &uid, Slug: "memos", InstanceSlug: "memos-f", Status: models.DockerAppStatusFailed}}
	ag.OnError("docker_app.stop", notFound)
	res, err := Contain(context.Background(), d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true}, Source: "manual"})
	if err != nil || len(res.Warnings) != 0 {
		t.Fatalf("failed row + not_found: want no warning, got %v err=%v", res.Warnings, err)
	}
}

func TestContainDocker_NotFoundStopOnLiveRowStillWarns(t *testing.T) {
	notFound := &agent.AgentError{Code: agent.CodeNotFound, Message: "compose.yml missing"}
	u := mustUser("alice", 1000, false)
	apps, ag, d := dockerFixture(u)
	apps.apps = apps.apps[:1] // the running row
	ag.OnError("docker_app.stop", notFound)
	res, _ := Contain(context.Background(), d, u, ContainRequest{Reason: "x", Effects: Effects{Docker: true}, Source: "manual"})
	if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "docker_stop_failed: memos-a:") {
		t.Fatalf("running row + not_found must warn, got %v", res.Warnings)
	}
}
