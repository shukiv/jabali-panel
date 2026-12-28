package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type adoptUsers struct{ byName map[string]*models.User }

func (a adoptUsers) FindByUsername(_ context.Context, n string) (*models.User, error) {
	if u, ok := a.byName[n]; ok {
		return u, nil
	}
	return nil, repository.ErrNotFound
}

type recAgent struct {
	mu     sync.Mutex
	params []map[string]any
}

func (r *recAgent) Call(_ context.Context, _ string, p any) (json.RawMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m, ok := p.(map[string]any); ok {
		r.params = append(r.params, m)
	}
	return json.RawMessage("{}"), nil
}

func adoptRouter(t *testing.T, ag *recAgent, job *models.MigrationJob, isAdmin bool) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	jobs := newFakeIMAPJobs()
	jobs.byID[job.ID] = job
	e := gin.New()
	g := e.Group("/api/v1")
	g.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{IsAdmin: isAdmin})
	})
	RegisterAdminMigrationRoutes(g, AdminMigrationsHandlerConfig{
		Jobs: jobs, Settings: fakeIMAPSettings{}, Agent: ag,
		Users: adoptUsers{byName: map[string]*models.User{"acct": {ID: "U-OTHER"}}},
	})
	return e
}

func postImport(e *gin.Engine, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/admin/migrations/J1/import", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	e.ServeHTTP(w, r)
	return w
}

func TestRunImport_ExistingAccountWithoutFlagIsRefused(t *testing.T) {
	ag := &recAgent{}
	e := adoptRouter(t, ag, &models.MigrationJob{ID: "J1", State: "pending"}, true)
	w := postImport(e, `{"target_user":"acct"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "target_user_exists") {
		t.Fatalf("code=%d body=%s, want 409 target_user_exists", w.Code, w.Body.String())
	}
	if len(ag.params) != 0 {
		t.Fatal("a refused import must not reach the agent")
	}
}

func TestRunImport_AdminAdoptFlagIsForwarded(t *testing.T) {
	ag := &recAgent{}
	e := adoptRouter(t, ag, &models.MigrationJob{ID: "J1", State: "pending"}, true)
	w := postImport(e, `{"target_user":"acct","adopt_existing_user":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	if len(ag.params) != 1 || ag.params[0]["adopt_existing_user"] != true {
		t.Fatalf("agent params = %v, want adopt_existing_user=true", ag.params)
	}
}

func TestRunImport_NonAdminCannotSetAdopt(t *testing.T) {
	ag := &recAgent{}
	e := adoptRouter(t, ag, &models.MigrationJob{ID: "J1", State: "pending"}, false)
	w := postImport(e, `{"target_user":"acct","adopt_existing_user":true}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("code=%d, want 403", w.Code)
	}
	if len(ag.params) != 0 {
		t.Fatal("a non-admin request must not reach the agent")
	}
}

// Defense in depth: even if the route were mounted without RequireAdmin, the
// handler itself refuses the flag from a non-admin.
func TestRunImport_HandlerRefusesAdoptFromNonAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ag := &recAgent{}
	jobs := newFakeIMAPJobs()
	jobs.byID["J1"] = &models.MigrationJob{ID: "J1", State: "pending"}
	h := &adminMigrationsHandler{cfg: AdminMigrationsHandlerConfig{Jobs: jobs, Agent: ag}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: "J1"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"target_user":"acct","adopt_existing_user":true}`))
	c.Request.Header.Set("Content-Type", "application/json")
	ginctx.SetClaims(c, &auth.AccessClaims{IsAdmin: false})
	h.runImport(c)
	if w.Code != http.StatusForbidden || len(ag.params) != 0 {
		t.Fatalf("code=%d agent calls=%d", w.Code, len(ag.params))
	}
}

func TestRunImport_ResumeOfJobCreatedAccountNeedsNoFlag(t *testing.T) {
	ag := &recAgent{}
	uid := "U-OTHER"
	e := adoptRouter(t, ag, &models.MigrationJob{ID: "J1", State: "pending", TargetUserID: &uid, TargetUserCreated: true}, true)
	w := postImport(e, `{"target_user":"acct"}`)
	if w.Code != http.StatusOK || len(ag.params) != 1 {
		t.Fatalf("code=%d agent calls=%d, want 200 and one call", w.Code, len(ag.params))
	}
}

func TestRunImport_NewAccountNeedsNoFlag(t *testing.T) {
	ag := &recAgent{}
	e := adoptRouter(t, ag, &models.MigrationJob{ID: "J1", State: "pending"}, true)
	if w := postImport(e, `{"target_user":"fresh"}`); w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}
