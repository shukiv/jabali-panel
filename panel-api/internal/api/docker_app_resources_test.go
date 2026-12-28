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
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// resourceInstallRepo records the row an install would create and then fails
// the write, so a request that gets past validation ends in a 500 the test
// can assert on rather than a nil dereference further in.
type resourceInstallRepo struct {
	*trackRepo
	created *models.DockerApp
}

func (r *resourceInstallRepo) FindBySlugName(context.Context, string, string) (*models.DockerApp, error) {
	return nil, nil
}
func (r *resourceInstallRepo) Create(_ context.Context, a *models.DockerApp) error {
	r.created = a
	return errors.New("stop")
}

// resourceUpdateRepo records the row an update would save, then fails the write.
type resourceUpdateRepo struct {
	*trackRepo
	updated bool
}

func (r *resourceUpdateRepo) Update(context.Context, *models.DockerApp) error {
	r.updated = true
	return errors.New("stop")
}

func TestAdminDockerInstall_RejectsInvalidResources400(t *testing.T) {
	for _, extra := range []string{
		`"memory_limit":"512m\nx: y"`,
		`"cpu_limit":"0"`,
	} {
		repo := &resourceInstallRepo{trackRepo: &trackRepo{}}
		mock := agent.NewMockClient()
		h := &dockerAppHandler{cfg: DockerAppHandlerConfig{Catalog: requiresDomainCatalog(t), Repo: repo, Agent: mock}}
		body := `{"slug":"notes","name":"blog","domain":"blog.example.com",` + extra + `}`

		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/docker-apps", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin1", IsAdmin: true})
		h.install(c)

		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_resources") {
			t.Fatalf("%s: want 400 invalid_resources, got %d: %s", body, w.Code, w.Body.String())
		}
		if repo.created != nil || len(mock.Calls()) != 0 {
			t.Fatalf("%s: nothing may be created: row %+v, agent calls %d", body, repo.created, len(mock.Calls()))
		}
	}
}

func TestAdminDockerUpdate_RejectsInvalidResources400(t *testing.T) {
	for _, body := range []string{
		`{"memory_limit":"512m\nx: y"}`,
		`{"cpu_limit":"1e3"}`,
	} {
		repo := &resourceUpdateRepo{trackRepo: &trackRepo{app: &models.DockerApp{ID: "a1", Slug: "notes", Name: "notes", CatalogVersion: "1.0", Status: models.DockerAppStatusStopped}}}
		mock := agent.NewMockClient()
		h := &dockerAppHandler{cfg: DockerAppHandlerConfig{Catalog: requiresDomainCatalog(t), Repo: repo, Agent: mock}}

		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPatch, "/api/v1/admin/docker-apps/a1", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "id", Value: "a1"}}
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin1", IsAdmin: true})
		h.update(c)

		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_resources") {
			t.Fatalf("%s: want 400 invalid_resources, got %d: %s", body, w.Code, w.Body.String())
		}
		if repo.updated || len(mock.Calls()) != 0 {
			t.Fatalf("%s: nothing may be saved: updated %v, agent calls %d", body, repo.updated, len(mock.Calls()))
		}
	}
}
