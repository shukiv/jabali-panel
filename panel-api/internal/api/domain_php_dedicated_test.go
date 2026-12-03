package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/limits"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2680 phase 2: GET/PUT /admin/domains/:id/php-dedicated.

// dedRepo keeps SetPHPDedicated in the map and lists the owner's domains.
type dedRepo struct {
	*mockDomainRepo
	mu    sync.Mutex
	sets  []string
	owned map[string][]string // user ID -> domain IDs
}

func (r *dedRepo) SetPHPDedicated(_ context.Context, id string, dedicated bool, cpu *uint32) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.domains[id]
	if !ok {
		return repository.ErrNotFound
	}
	d.PHPDedicated = dedicated
	d.PHPCPUQuotaPercent = cpu
	r.sets = append(r.sets, id)
	return nil
}

func (r *dedRepo) ListByUserID(_ context.Context, userID string, _ repository.ListOptions) ([]models.Domain, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []models.Domain
	for _, id := range r.owned[userID] {
		out = append(out, *r.domains[id])
	}
	return out, int64(len(out)), nil
}

// dedSched records the domains the handler schedules.
type dedSched struct{ ch chan string }

func (s *dedSched) Schedule(id string) {
	select {
	case s.ch <- id:
	default:
	}
}

// dedLimits has no override rows.
type dedLimits struct {
	repository.UserLimitOverrideRepository
}

func (dedLimits) FindByUserID(context.Context, string) (*models.UserLimitOverride, error) {
	return nil, repository.ErrNotFound
}

// dedLimitsDown fails every override read, as a broken database would.
type dedLimitsDown struct {
	repository.UserLimitOverrideRepository
}

func (dedLimitsDown) FindByUserID(context.Context, string) (*models.UserLimitOverride, error) {
	return nil, errors.New("db down")
}

type dedFixture struct {
	router  *gin.Engine
	domains *dedRepo
	agent   *applyAgent
	sched   *dedSched
	pools   *orderedPoolRepo
	isAdmin bool
}

// newDedFixture: alice (u1, package pkg1) owns d1 and d2 on pool p1 (PHP 8.4,
// pm_max_children poolCap). d1 is the site under test.
func newDedFixture(t *testing.T, isAdmin bool, poolCap uint32) *dedFixture {
	t.Helper()
	return newDedFixtureWith(t, isAdmin, poolCap, dedLimits{})
}

func newDedFixtureWith(t *testing.T, isAdmin bool, poolCap uint32, limits repository.UserLimitOverrideRepository) *dedFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	f := &dedFixture{agent: &applyAgent{}, sched: &dedSched{ch: make(chan string, 8)}, isAdmin: isAdmin}
	base := newMockDomainRepo()
	base.domains["d1"] = &models.Domain{ID: "d1", UserID: "u1", Name: "ex.test", PHPPoolID: dedStr("p1"), IsEnabled: true}
	base.domains["d2"] = &models.Domain{ID: "d2", UserID: "u1", Name: "two.test", PHPPoolID: dedStr("p1"), IsEnabled: true}
	f.domains = &dedRepo{mockDomainRepo: base, owned: map[string][]string{"u1": {"d1", "d2"}}}
	f.pools = &orderedPoolRepo{mockPHPPoolRepo: newMockPHPPoolRepo()}
	require.NoError(t, f.pools.Create(context.Background(), &models.PHPPool{ID: "p1", UserID: "u1", PHPVersion: "8.4", Status: "active", PmMaxChildren: poolCap}))
	alice := "alice"
	pkgID := "pkg1"
	users := &mockUserRepo{users: map[string]*models.User{"u1": {ID: "u1", Username: &alice, PackageID: &pkgID}}}
	packages := &mockPackageRepo{packages: map[string]*models.HostingPackage{"pkg1": {ID: "pkg1"}}}

	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "caller", IsAdmin: isAdmin})
		c.Next()
	})
	RegisterDomainPHPDedicatedRoutes(r.Group("/api/v1"), DomainPHPDedicatedHandlerConfig{
		Domains:             f.domains,
		PHPPools:            f.pools,
		PHPPoolIniOverrides: &mockPHPPoolIniOverrideRepo{},
		LimitOverrides:      limits,
		Users:               users,
		Packages:            packages,
		Agent:               f.agent,
		Reconciler:          f.sched,
		SocketReady:         func(string) bool { return true },
	})
	f.router = r
	return f
}

func dedStr(s string) *string { return &s }

func (f *dedFixture) do(t *testing.T, method, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/admin/domains/"+id+"/php-dedicated", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func (f *dedFixture) dom(id string) models.Domain { return *f.domains.domains[id] }

func calledCommands(ag *applyAgent) []string {
	var out []string
	for _, c := range ag.recorded() {
		out = append(out, c.cmd)
	}
	return out
}

func TestDomainPHPDedicatedTenantForbidden(t *testing.T) {
	f := newDedFixture(t, false, 20)
	w := f.do(t, http.MethodGet, "d1", "")
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = f.do(t, http.MethodPut, "d1", `{"enabled":true}`)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Empty(t, f.domains.sets)
	assert.Empty(t, f.agent.recorded())
}

// A failed quota lookup is a 500, never "no quota": nothing is written or sent.
func TestDomainPHPDedicatedQuotaLookupFailureIs500(t *testing.T) {
	f := newDedFixtureWith(t, true, 20, dedLimitsDown{})
	w := f.do(t, http.MethodGet, "d1", "")
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	w = f.do(t, http.MethodPut, "d1", `{"enabled":true}`)
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	assert.Empty(t, f.domains.sets)
	assert.Empty(t, f.agent.recorded())
	assert.False(t, f.dom("d1").PHPDedicated)
}

// A tenant PATCH carrying the admin-only keys changes nothing and never reaches the setter.
func TestDomainPHPDedicatedTenantPatchChangesNothing(t *testing.T) {
	gin.SetMode(gin.TestMode)
	base := newMockDomainRepo()
	base.domains["d1"] = &models.Domain{ID: "d1", UserID: "u1", Name: "ex.test", IsEnabled: true}
	repo := &dedRepo{mockDomainRepo: base, owned: map[string][]string{"u1": {"d1"}}}
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) { ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"}); c.Next() })
	RegisterDomainRoutes(v1, DomainHandlerConfig{Domains: repo, ServerSettings: &mockServerSettingsRepo{getResult: &models.ServerSettings{}}})

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/domains/d1", bytes.NewBufferString(`{"php_dedicated":true,"php_cpu_quota_percent":7}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Less(t, w.Code, 500, w.Body.String())
	assert.Empty(t, repo.sets, "the setter is never reached from a tenant PATCH")
	assert.False(t, repo.domains["d1"].PHPDedicated)
	assert.Nil(t, repo.domains["d1"].PHPCPUQuotaPercent)
}

// The automation and tenant structs carry neither key: their json tags are checked directly.
func TestDomainPHPDedicatedNoFieldInAutomationStructs(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(updateDomainRequest{}), reflect.TypeOf(automationDomainResult{})} {
		for i := 0; i < typ.NumField(); i++ {
			tag := typ.Field(i).Tag.Get("json")
			assert.NotContains(t, []string{"php_dedicated", "php_cpu_quota_percent"}, tag, typ.Name())
		}
	}
}

func TestDomainPHPDedicatedGet(t *testing.T) {
	f := newDedFixture(t, true, 20)
	w := f.do(t, http.MethodGet, "d1", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var got map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, false, got["enabled"])
	assert.Nil(t, got["cpu_quota_percent"])
	assert.EqualValues(t, 100, got["cpu_default"], "no package quota: the default is 100")
	assert.EqualValues(t, limits.MaxCPUQuotaPercent, got["cpu_max"], "no quota: the admin bound")
	assert.Equal(t, false, got["accepted"])
	assert.EqualValues(t, 20, got["workers_left"], "nothing dedicated: the account keeps the whole budget")
}

// Every 422 names its rule, and a refused request writes nothing.
func TestDomainPHPDedicated422(t *testing.T) {
	cases := []struct {
		name, id, body, code string
		setup                func(f *dedFixture)
	}{
		{"no php", "d1", `{"enabled":true}`, "no_php", func(f *dedFixture) { f.domains.domains["d1"].PHPPoolID = nil }},
		{"web off", "d1", `{"enabled":true}`, "web_off", func(f *dedFixture) { f.domains.domains["d1"].WebDisabled = true }},
		{"proxy", "d1", `{"enabled":true}`, "proxy_domain", func(f *dedFixture) { f.domains.domains["d1"].ReverseProxyPort = 8080 }},
		{"docker app", "d1", `{"enabled":true}`, "docker_app", func(f *dedFixture) {
			f.domains.domains["d1"].ManagedBy = models.DomainManagedByDockerApp
		}},
		{"cpu zero", "d1", `{"enabled":true,"cpu_quota_percent":0}`, "cpu_out_of_range", nil},
		{"cpu above max", "d1", `{"enabled":true,"cpu_quota_percent":10001}`, "cpu_out_of_range", nil},
		{"cpu negative", "d1", `{"enabled":true,"cpu_quota_percent":-1}`, "cpu_out_of_range", nil},
		{"cpu fraction", "d1", `{"enabled":true,"cpu_quota_percent":1.5}`, "cpu_out_of_range", nil},
		{"cpu above max when disabled", "d1", `{"enabled":false,"cpu_quota_percent":0}`, "cpu_out_of_range", nil},
		{"no room under the account floor", "d2", `{"enabled":true}`, "no_room", func(f *dedFixture) {
			// Pool 8: d1 holds cap 4 (half of 8), leaving 4 for the account; d2 would leave 0.
			f.pools.mockPHPPoolRepo.pools["p1"].PmMaxChildren = 8
			f.domains.domains["d1"].PHPDedicated = true
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDedFixture(t, true, 20)
			if tc.setup != nil {
				tc.setup(f)
			}
			before := f.dom(tc.id)
			w := f.do(t, http.MethodPut, tc.id, tc.body)
			require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
			var got map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			assert.Equal(t, tc.code, got["error"])
			assert.NotEmpty(t, got["detail"])
			assert.Empty(t, f.domains.sets, "a refused request writes nothing")
			assert.Equal(t, before.PHPDedicated, f.dom(tc.id).PHPDedicated)
			assert.Empty(t, f.agent.recorded())
		})
	}
}

func TestDomainPHPDedicatedEnabledKeyRequired(t *testing.T) {
	f := newDedFixture(t, true, 20)
	w := f.do(t, http.MethodPut, "d1", `{"cpu_quota_percent":10}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Empty(t, f.domains.sets)
}

func TestDomainPHPDedicatedEnableAppliesCPUThenPool(t *testing.T) {
	f := newDedFixture(t, true, 20)
	w := f.do(t, http.MethodPut, "d1", `{"enabled":true,"cpu_quota_percent":30}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, f.dom("d1").PHPDedicated)
	require.NotNil(t, f.dom("d1").PHPCPUQuotaPercent)
	assert.EqualValues(t, 30, *f.dom("d1").PHPCPUQuotaPercent)
	assert.Equal(t, []string{"php.pool.cpu", "php.pool.apply"}, calledCommands(f.agent), "the cap comes first")
	select {
	case id := <-f.sched.ch:
		assert.Equal(t, "d1", id, "the vhost re-render is scheduled after the master is up")
	case <-time.After(time.Second):
		t.Fatal("no vhost re-render scheduled")
	}
}

// Cap-only change: exactly one php.pool.cpu, no pool apply.
func TestDomainPHPDedicatedCapOnlySendsCPUOnly(t *testing.T) {
	f := newDedFixture(t, true, 20)
	f.domains.domains["d1"].PHPDedicated = true
	f.domains.domains["d1"].PHPCPUQuotaPercent = u32ptr(10)
	w := f.do(t, http.MethodPut, "d1", `{"enabled":true,"cpu_quota_percent":25}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"php.pool.cpu"}, calledCommands(f.agent))
	assert.EqualValues(t, 25, *f.dom("d1").PHPCPUQuotaPercent)
}

// A sync apply failure puts the old DB values back and answers 500.
func TestDomainPHPDedicatedApplyFailureRestoresOldValues(t *testing.T) {
	f := newDedFixture(t, true, 20)
	f.agent.fail = errors.New("agent down")
	w := f.do(t, http.MethodPut, "d1", `{"enabled":true,"cpu_quota_percent":30}`)
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	assert.False(t, f.dom("d1").PHPDedicated)
	assert.Nil(t, f.dom("d1").PHPCPUQuotaPercent)
	assert.Equal(t, []string{"d1", "d1"}, f.domains.sets, "written once on enable, once restored")
}

func TestDomainPHPDedicatedDisableReturnsSection(t *testing.T) {
	f := newDedFixture(t, true, 20)
	f.domains.domains["d1"].PHPDedicated = true
	w := f.do(t, http.MethodPut, "d1", `{"enabled":false}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, f.dom("d1").PHPDedicated)
	select {
	case id := <-f.sched.ch:
		assert.Equal(t, "d1", id)
	case <-time.After(3 * time.Second):
		t.Fatal("no vhost re-render scheduled after the account re-apply")
	}
	assert.Contains(t, calledCommands(f.agent), "php.pool.apply", "the account pool re-applies so the section returns")
}
