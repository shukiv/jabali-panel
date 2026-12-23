package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// fakeContainments serves one containment row (or an error) by owner.
type fakeContainments struct {
	repository.AccountContainmentRepository
	rows map[string]*models.AccountContainment
	err  error
}

func (f *fakeContainments) Get(_ context.Context, uid string) (*models.AccountContainment, error) {
	if f.err != nil {
		return nil, f.err
	}
	if r, ok := f.rows[uid]; ok {
		return r, nil
	}
	return nil, repository.ErrNotFound
}

func containedDocker() *fakeContainments {
	return &fakeContainments{rows: map[string]*models.AccountContainment{"u1": {UserID: "u1", Docker: true}}}
}

func requireContained409(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"account_contained"`) ||
		!strings.Contains(rec.Body.String(), "its Docker apps stay stopped until the containment is released") {
		t.Fatalf("%s: want 409 account_contained, got %d %s", what, rec.Code, rec.Body.String())
	}
}

func postEmpty(r *gin.Engine, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
	return rec
}

// The app has NO contain_stopped marker (a new app / one stopped before the
// containment): the refusal keys on the containment record.
func TestTenantDocker_ContainedDocker_RefusesStartRestartInstall(t *testing.T) {
	for _, verb := range []string{"start", "restart"} {
		mock := agent.NewMockClient()
		mock.On("docker_app."+verb, map[string]any{"status": "ok"})
		cfg := dockerCgroupCfg(t, mock, models.DockerAppStatusStopped)
		cfg.Containments = containedDocker()
		rec := postEmpty(tenantRouter(t, cfg, true), "/api/v1/docker-apps/a1/"+verb)
		requireContained409(t, verb, rec)
		if len(mock.Calls()) != 0 {
			t.Fatalf("%s: no agent call may happen, got %v", verb, mock.Calls())
		}
	}
	cfg := dockerCgroupCfg(t, agent.NewMockClient(), models.DockerAppStatusStopped)
	cfg.Containments = containedDocker()
	rec := post(tenantRouter(t, cfg, true), `{"slug":"tdemo","name":"x","domain":"x.example.com"}`)
	requireContained409(t, "install", rec)
	if repo := cfg.Repo.(*fakeDockerRepo); len(repo.updated) != 0 || len(repo.deleted) != 0 {
		t.Fatal("install must refuse before any row is touched")
	}
}

func TestTenantDocker_ContainedDocker_StopStillWorksAndEgressOnlyDoesNotRefuse(t *testing.T) {
	mock := agent.NewMockClient().On("docker_app.stop", map[string]any{"status": "ok"}).On("docker_app.start", map[string]any{"status": "ok"})
	cfg := dockerCgroupCfg(t, mock, models.DockerAppStatusRunning)
	cfg.Containments = containedDocker()
	if rec := postEmpty(tenantRouter(t, cfg, true), "/api/v1/docker-apps/a1/stop"); rec.Code != http.StatusOK {
		t.Fatalf("stop must never be refused, got %d %s", rec.Code, rec.Body.String())
	}
	cfg.Containments = &fakeContainments{rows: map[string]*models.AccountContainment{"u1": {UserID: "u1", Egress: true}}}
	if rec := postEmpty(tenantRouter(t, cfg, true), "/api/v1/docker-apps/a1/start"); rec.Code != http.StatusOK {
		t.Fatalf("an egress-only containment must not refuse start, got %d %s", rec.Code, rec.Body.String())
	}
}

// A read error refuses the start but says so honestly: 500, not "contained".
func TestTenantDocker_ContainmentReadErrorRefusesStart(t *testing.T) {
	mock := agent.NewMockClient().On("docker_app.start", map[string]any{"status": "ok"})
	cfg := dockerCgroupCfg(t, mock, models.DockerAppStatusStopped)
	cfg.Containments = &fakeContainments{err: errors.New("db down")}
	rec := postEmpty(tenantRouter(t, cfg, true), "/api/v1/docker-apps/a1/start")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "account_contained") || !strings.Contains(rec.Body.String(), `"internal"`) {
		t.Fatalf("read error: want 500 internal (never account_contained), got %d %s", rec.Code, rec.Body.String())
	}
}

type adminDockerRepo struct {
	repository.DockerAppRepository
	app *models.DockerApp
}

func (f *adminDockerRepo) FindByID(context.Context, string) (*models.DockerApp, error) {
	return f.app, nil
}
func (f *adminDockerRepo) UpdateStatus(context.Context, string, string, *string) error { return nil }

func adminRouter(cfg DockerAppHandlerConfig) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := &dockerAppHandler{cfg: cfg}
	r := gin.New()
	r.POST("/:id/start", h.lifecycle("start"))
	r.POST("/:id/restart", h.lifecycle("restart"))
	r.POST("/:id/stop", h.lifecycle("stop"))
	r.POST("/:id/update", h.updateImage)
	r.POST("/:id/backups/:bid/restore", h.restoreBackup)
	return r
}

func TestAdminDocker_ContainedOwnerRefusesStartRestartUpdateRestore(t *testing.T) {
	mock := agent.NewMockClient().On("docker_app.start", map[string]any{}).On("docker_app.restart", map[string]any{}).
		On("docker_app.stop", map[string]any{}).On("docker_app.update", map[string]any{}).On("docker_app.restore", map[string]any{})
	repo := &adminDockerRepo{}
	app := &models.DockerApp{ID: "a1", Slug: "tdemo", UserID: uname("u1"), Status: models.DockerAppStatusStopped}
	repo.app = app
	r := adminRouter(DockerAppHandlerConfig{Repo: repo, Agent: mock, Containments: containedDocker()})
	for _, path := range []string{"/a1/start", "/a1/restart", "/a1/update", "/a1/backups/b1/restore"} {
		requireContained409(t, path, postEmpty(r, path))
	}
	if len(mock.Calls()) != 0 {
		t.Fatalf("no agent call may happen for a contained owner, got %v", mock.Calls())
	}
	// An admin-owned app (no owner) and stop are untouched.
	repo.app = &models.DockerApp{ID: "a1", Slug: "tdemo", Status: models.DockerAppStatusStopped}
	if rec := postEmpty(r, "/a1/start"); rec.Code == http.StatusConflict {
		t.Fatalf("an admin app must not be refused: %s", rec.Body.String())
	}
	repo.app = app
	if rec := postEmpty(r, "/a1/stop"); rec.Code != http.StatusOK {
		t.Fatalf("stop must never be refused, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestApplyEnv_ContainedOwnerRefused(t *testing.T) {
	h := &dockerAppHandler{cfg: DockerAppHandlerConfig{Containments: containedDocker()}}
	err := h.applyEnv(context.Background(), &models.DockerApp{ID: "a1", UserID: uname("u1")}, map[string]string{})
	if !isAccountContained(err) {
		t.Fatalf("want the containment refusal, got %v", err)
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	respondApplyEnvErr(c, err)
	requireContained409(t, "env", rec)
}

func TestEditDomainPorts_ContainedOwnerRefused(t *testing.T) {
	h := &dockerAppHandler{cfg: DockerAppHandlerConfig{Containments: containedDocker()}}
	err := h.editDomainPorts(context.Background(), &models.DockerApp{ID: "a1", UserID: uname("u1"), Status: models.DockerAppStatusStopped}, nil, nil, "u1", true)
	var de *dockerEditError
	if !errors.As(err, &de) || de.Status != http.StatusConflict || de.Code != "account_contained" {
		t.Fatalf("want a 409 account_contained edit error, got %v", err)
	}
}
