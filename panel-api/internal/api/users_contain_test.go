package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// memContainments keeps one containment row per user.
type memContainments struct {
	repository.AccountContainmentRepository
	mu   sync.Mutex
	rows map[string]*models.AccountContainment
}

func (m *memContainments) Get(_ context.Context, id string) (*models.AccountContainment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.rows[id]; ok {
		c := *r
		return &c, nil
	}
	return nil, repository.ErrNotFound
}

func (m *memContainments) MergeEffects(_ context.Context, row *models.AccountContainment) (*models.AccountContainment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[row.UserID]
	if r == nil {
		c := *row
		r = &c
		m.rows[row.UserID] = r
	}
	r.Egress = r.Egress || row.Egress
	r.Cron = r.Cron || row.Cron
	r.Mail = r.Mail || row.Mail
	r.SiteOffline = r.SiteOffline || row.SiteOffline
	r.Docker = r.Docker || row.Docker
	c := *r
	return &c, nil
}

func (m *memContainments) ClearEffects(_ context.Context, id string, e *repository.ClearableEffects) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[id]
	if r == nil {
		return false, nil
	}
	if e != nil {
		if e.Egress {
			r.Egress = false
		}
		if e.Cron {
			r.Cron = false
		}
		if e.Mail {
			r.Mail = false
		}
		if e.SiteOffline {
			r.SiteOffline = false
		}
		if e.Docker {
			r.Docker = false
		}
		if r.Egress || r.Cron || r.Mail || r.SiteOffline || r.Docker {
			return false, nil
		}
	}
	delete(m.rows, id)
	return true, nil
}

type auditSink struct{ ch chan *models.AuditEvent }

func (a auditSink) Record(e *models.AuditEvent) { a.ch <- e }

type containEnv struct {
	r      *gin.Engine
	rows   *memContainments
	events chan *models.AuditEvent
	applys chan struct{}
	tenant *models.User
	admin  *models.User
}

func newContainEnv(t *testing.T, claimsAdmin bool) *containEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	repo := newMemUserRepo()
	admin := makeUser(t, "admin@example.com", true, "adminpassword")
	repo.seed(admin)
	tenant := makeUser(t, "tenant@example.com", false, "tenantpassword")
	name, uid := "tenant1", uint32(20001)
	tenant.Username, tenant.LinuxUID = &name, &uid
	repo.seed(tenant)

	env := &containEnv{
		rows:   &memContainments{rows: map[string]*models.AccountContainment{}},
		events: make(chan *models.AuditEvent, 4),
		applys: make(chan struct{}, 4),
		tenant: tenant, admin: admin,
	}
	d := containops.Deps{
		Containments: env.rows,
		Users:        repo,
		Apply: func(context.Context) []string {
			env.applys <- struct{}{}
			return []string{"ran"}
		},
		SiteOffline:     func(context.Context, string) []string { return nil },
		SiteOnline:      func(context.Context, string) []string { return nil },
		HoldCron:        func(context.Context, string, string) []string { return nil },
		ReleaseRootCron: func(context.Context, string) []string { return nil },
		DockerStop:      func(context.Context, string) []string { return nil },
		DockerStart:     func(context.Context, string) []string { return nil },
	}
	claims := &auth.AccessClaims{UserID: admin.ID, IsAdmin: claimsAdmin}
	if !claimsAdmin {
		claims.UserID = tenant.ID
	}
	r := gin.New()
	g := r.Group("/api/v1", func(c *gin.Context) { ginctx.SetClaims(c, claims); c.Next() })
	api.RegisterUserRoutes(g, api.UserHandlerConfig{Repo: repo, Containment: d, Recorder: auditSink{env.events}})
	env.r = r
	return env
}

func (e *containEnv) do(t *testing.T, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.r.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func (e *containEnv) waitApplied(t *testing.T, action string) *models.AuditEvent {
	t.Helper()
	select {
	case ev := <-e.events:
		assert.Equal(t, action, ev.Action)
		assert.Equal(t, "user", ev.TargetType)
		return ev
	case <-time.After(5 * time.Second):
		t.Fatalf("no %s audit event", action)
		return nil
	}
}

const goodContain = `{"reason":" malware found ","effects":{"egress":true,"cron":true,"mail":true}}`

func TestContain_HappyPathDetachesApply(t *testing.T) {
	e := newContainEnv(t, true)
	rec, out := e.do(t, http.MethodPost, "/api/v1/admin/users/"+e.tenant.ID+"/contain", goodContain)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	row := e.rows.rows[e.tenant.ID]
	require.NotNil(t, row)
	assert.Equal(t, "malware found", row.Reason)
	assert.True(t, row.Egress && row.Cron && row.Mail)
	assert.False(t, row.SiteOffline || row.Docker)
	assert.Equal(t, "manual", row.Source)
	require.NotNil(t, row.ContainedBy)
	assert.Equal(t, e.admin.ID, *row.ContainedBy)

	warns, _ := out["warnings"].([]any)
	require.NotEmpty(t, warns)
	assert.True(t, strings.HasPrefix(warns[0].(string), "apply_pending:"), warns)

	<-e.applys
	ev := e.waitApplied(t, "security.account.contain.applied")
	assert.Equal(t, e.tenant.ID, ev.TargetID)
	assert.Contains(t, string(ev.Meta), "ran")
}

func TestContain_GetShowsRowOrNull(t *testing.T) {
	e := newContainEnv(t, true)
	rec, out := e.do(t, http.MethodGet, "/api/v1/admin/users/"+e.tenant.ID+"/containment", "")
	require.Equal(t, http.StatusOK, rec.Code)
	v, present := out["containment"]
	assert.True(t, present)
	assert.Nil(t, v)

	e.do(t, http.MethodPost, "/api/v1/admin/users/"+e.tenant.ID+"/contain", goodContain)
	<-e.applys
	e.waitApplied(t, "security.account.contain.applied")
	_, out = e.do(t, http.MethodGet, "/api/v1/admin/users/"+e.tenant.ID+"/containment", "")
	assert.NotNil(t, out["containment"])
}

func TestRelease_AllAndPartial(t *testing.T) {
	e := newContainEnv(t, true)
	path := "/api/v1/admin/users/" + e.tenant.ID
	e.do(t, http.MethodPost, path+"/contain", goodContain)
	<-e.applys
	e.waitApplied(t, "security.account.contain.applied")

	// Partial: the mail effect goes, the row stays.
	rec, out := e.do(t, http.MethodPost, path+"/release", `{"effects":{"mail":true}}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, false, out["released"])
	require.NotNil(t, out["containment"])
	assert.Equal(t, false, out["containment"].(map[string]any)["mail"])
	assert.Equal(t, true, out["containment"].(map[string]any)["egress"])
	<-e.applys
	e.waitApplied(t, "security.account.release.applied")

	// No body: everything goes.
	rec, out = e.do(t, http.MethodPost, path+"/release", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, true, out["released"])
	assert.Nil(t, out["containment"])
	assert.NotNil(t, out["warnings"])
	<-e.applys
	e.waitApplied(t, "security.account.release.applied")
	assert.Empty(t, e.rows.rows)

	// Releasing an account that is not contained applies nothing.
	rec, out = e.do(t, http.MethodPost, path+"/release", `{}`)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, false, out["released"])
	assert.Equal(t, []any{}, out["warnings"])
}

func TestContain_BadInputIs400(t *testing.T) {
	e := newContainEnv(t, true)
	path := "/api/v1/admin/users/" + e.tenant.ID
	long := strings.Repeat("é", 501)
	cases := map[string]string{
		"not json":        `{`,
		"unknown field":   `{"reason":"x","effects":{"egress":true},"extra":1}`,
		"unknown effect":  `{"reason":"x","effects":{"egress":true,"nope":true}}`,
		"no reason":       `{"effects":{"egress":true}}`,
		"blank reason":    `{"reason":"   ","effects":{"egress":true}}`,
		"long reason":     `{"reason":"` + long + `","effects":{"egress":true}}`,
		"no effects":      `{"reason":"x"}`,
		"all effects off": `{"reason":"x","effects":{"egress":false}}`,
		"bad event id":    `{"reason":"x","effects":{"egress":true},"malware_event_id":"nope"}`,
		"bad quarantine":  `{"reason":"x","effects":{"egress":true},"malware_quarantine_id":"01JM000000000000000000000!"}`,
		"trailing data":   `{"reason":"x","effects":{"egress":true}} {}`,
	}
	for name, body := range cases {
		rec, out := e.do(t, http.MethodPost, path+"/contain", body)
		assert.Equal(t, http.StatusBadRequest, rec.Code, name+": "+rec.Body.String())
		assert.Equal(t, "invalid_request", out["error"], name)
		assert.NotEmpty(t, out["detail"], name)
	}
	assert.Empty(t, e.rows.rows)

	for name, body := range map[string]string{
		"unknown field": `{"effects":{"mail":true},"x":1}`,
		"empty effects": `{"effects":{}}`,
	} {
		rec, _ := e.do(t, http.MethodPost, path+"/release", body)
		assert.Equal(t, http.StatusBadRequest, rec.Code, "release "+name)
	}
}

func TestContain_UnknownUserIs404(t *testing.T) {
	e := newContainEnv(t, true)
	for _, p := range []string{"contain", "release", "containment"} {
		method, body := http.MethodPost, goodContain
		switch p {
		case "containment":
			method, body = http.MethodGet, ""
		case "release":
			body = ""
		}
		rec, _ := e.do(t, method, "/api/v1/admin/users/nope/"+p, body)
		assert.Equal(t, http.StatusNotFound, rec.Code, p)
	}
}

func TestContain_NotContainableIs409(t *testing.T) {
	e := newContainEnv(t, true)
	rec, out := e.do(t, http.MethodPost, "/api/v1/admin/users/"+e.admin.ID+"/contain", goodContain)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, "not_containable", out["error"])
	assert.Contains(t, out["detail"], "admin")

	// A reserved Linux name.
	reserved := "root"
	e.tenant.Username = &reserved
	repo := newMemUserRepo()
	repo.seed(e.admin)
	repo.seed(e.tenant)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api/v1", func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: e.admin.ID, IsAdmin: true})
		c.Next()
	})
	api.RegisterUserRoutes(g, api.UserHandlerConfig{Repo: repo, Containment: containops.Deps{Containments: e.rows, Users: repo}})
	e.r = r
	rec, out = e.do(t, http.MethodPost, "/api/v1/admin/users/"+e.tenant.ID+"/contain", goodContain)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, "not_containable", out["error"])
	assert.Empty(t, e.rows.rows)
}

func TestContain_TenantTokenIs403(t *testing.T) {
	e := newContainEnv(t, false)
	path := "/api/v1/admin/users/" + e.tenant.ID
	for method, p := range map[string]string{http.MethodGet: "/containment", http.MethodPost: "/contain"} {
		rec, _ := e.do(t, method, path+p, goodContain)
		assert.Equal(t, http.StatusForbidden, rec.Code, p)
	}
	rec, _ := e.do(t, http.MethodPost, path+"/release", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, e.rows.rows)
}

func TestContain_UnwiredRoutesAnswer503(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newMemUserRepo()
	admin := makeUser(t, "admin@example.com", true, "adminpassword")
	repo.seed(admin)
	r := buildRouterWithKratos(repo, "", &auth.AccessClaims{UserID: admin.ID, IsAdmin: true})
	rec := doJSON(t, r, http.MethodPost, "/api/v1/admin/users/"+admin.ID+"/contain", nil)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}
