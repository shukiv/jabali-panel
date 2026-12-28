package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

const wkSecret = "s3cr3t-VALUE-do-not-leak"

type wkAgentCall struct {
	Method string
	Params json.RawMessage
}

type wkAgent struct {
	mu    sync.Mutex
	calls []wkAgentCall
	fail  map[string]error
}

func (a *wkAgent) Call(_ context.Context, m string, p any) (json.RawMessage, error) {
	raw, _ := json.Marshal(p)
	a.mu.Lock()
	a.calls = append(a.calls, wkAgentCall{m, raw})
	a.mu.Unlock()
	if err := a.fail[m]; err != nil {
		return nil, err
	}
	switch m {
	case "worker.logs":
		return json.RawMessage(`{"log":"hello"}`), nil
	case "worker.status":
		return json.RawMessage(`{"workers":[]}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (a *wkAgent) count(method string) int {
	n := 0
	for _, c := range a.calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

type wkRepo struct {
	rows map[string]*models.BackgroundWorker
}

func (m *wkRepo) dup(w *models.BackgroundWorker) bool {
	for _, r := range m.rows {
		if r.ID != w.ID && r.UserID == w.UserID && r.Name == w.Name {
			return true
		}
	}
	return false
}
func (m *wkRepo) Create(_ context.Context, w *models.BackgroundWorker) error {
	if m.dup(w) {
		return repository.ErrConflict
	}
	c := *w
	m.rows[w.ID] = &c
	return nil
}
func (m *wkRepo) FindByID(_ context.Context, id string) (*models.BackgroundWorker, error) {
	r, ok := m.rows[id]
	if !ok {
		return nil, repository.ErrNotFound
	}
	c := *r
	return &c, nil
}
func (m *wkRepo) list(u string) []*models.BackgroundWorker {
	var out []*models.BackgroundWorker
	for _, r := range m.rows {
		if u == "" || r.UserID == u {
			c := *r
			out = append(out, &c)
		}
	}
	return out
}
func (m *wkRepo) ListByUserID(_ context.Context, u string) ([]*models.BackgroundWorker, error) {
	return m.list(u), nil
}
func (m *wkRepo) ListAll(context.Context) ([]*models.BackgroundWorker, error) { return m.list(""), nil }
func (m *wkRepo) CountByUserID(_ context.Context, u string) (int64, error) {
	return int64(len(m.list(u))), nil
}
func (m *wkRepo) Update(_ context.Context, w *models.BackgroundWorker) error {
	if _, ok := m.rows[w.ID]; !ok {
		return repository.ErrNotFound
	}
	if m.dup(w) {
		return repository.ErrConflict
	}
	c := *w
	m.rows[w.ID] = &c
	return nil
}
func (m *wkRepo) SetLastError(_ context.Context, id string, msg *string) error {
	m.rows[id].LastError = msg
	return nil
}
func (m *wkRepo) Delete(_ context.Context, id string) error { delete(m.rows, id); return nil }
func (m *wkRepo) Transaction(_ context.Context, fn func(repository.BackgroundWorkerRepository) error) error {
	return fn(m)
}
func (m *wkRepo) LockOwner(context.Context, string) error { return nil }

type wkEnv struct {
	r       *gin.Engine
	repo    *wkRepo
	agent   *wkAgent
	users   map[string]*models.User
	pkg     *models.HostingPackage
	holdRow *models.AccountContainment
	holdErr error
	userErr error
}

type wkUsersLive struct {
	repository.UserRepository
	e *wkEnv
}

func (u wkUsersLive) FindByID(_ context.Context, id string) (*models.User, error) {
	if u.e.userErr != nil {
		return nil, u.e.userErr
	}
	if x, ok := u.e.users[id]; ok {
		return x, nil
	}
	return nil, repository.ErrNotFound
}

func (u wkUsersLive) FindByIDs(_ context.Context, ids []string) ([]models.User, error) {
	var out []models.User
	for _, id := range ids {
		if x, ok := u.e.users[id]; ok {
			out = append(out, *x)
		}
	}
	return out, nil
}

type wkContainLive struct {
	repository.AccountContainmentRepository
	e *wkEnv
}

func (c wkContainLive) Get(context.Context, string) (*models.AccountContainment, error) {
	if c.e.holdErr != nil {
		return nil, c.e.holdErr
	}
	if c.e.holdRow == nil {
		return nil, repository.ErrNotFound
	}
	return c.e.holdRow, nil
}

type wkPkgLive struct {
	repository.PackageRepository
	e *wkEnv
}

func (p wkPkgLive) FindByID(context.Context, string) (*models.HostingPackage, error) {
	if p.e.pkg == nil {
		return nil, repository.ErrNotFound
	}
	return p.e.pkg, nil
}

func newWkEnv(t *testing.T) *wkEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	e := &wkEnv{
		repo: &wkRepo{rows: map[string]*models.BackgroundWorker{}}, agent: &wkAgent{},
		pkg: &models.HostingPackage{ID: "p1", SSHEnabled: true, MaxBackgroundWorkers: 10},
	}
	alice, bob, root, pk := "alice", "bob", "root", "p1"
	e.users = map[string]*models.User{
		"ua": {ID: "ua", Username: &alice, PackageID: &pk},
		"ub": {ID: "ub", Username: &bob, PackageID: &pk},
		"ad": {ID: "ad", Username: &root, IsAdmin: true},
	}
	var key ssokey.Key
	for i := range key {
		key[i] = byte(i + 1)
	}
	r := gin.New()
	v1 := r.Group("/api/v1", func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: c.GetHeader("X-U"), IsAdmin: c.GetHeader("X-Admin") == "1", ImpersonatedBy: c.GetHeader("X-Imp")})
		if s := c.GetHeader("X-Scopes"); s != "" {
			c.Set(userTokenCtxKey, &models.UserAPIToken{Scopes: models.UserAPIScopes{s}})
		} else if c.GetHeader("X-Full") == "1" {
			c.Set(userTokenCtxKey, &models.UserAPIToken{})
		}
		c.Next()
	}, EnforceUserTokenScopes())
	RegisterWorkerRoutes(v1, WorkerHandlerConfig{
		Workers: e.repo, Users: wkUsersLive{e: e}, Agent: e.agent,
		AccountContainments: wkContainLive{e: e}, Packages: wkPkgLive{e: e}, SSOKey: &key,
	})
	e.r = r
	return e
}

type wkResp struct {
	Code int
	Body string
}

func (e *wkEnv) do(user, method, path string, body any, hdr ...string) wkResp {
	var rd *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, "/api/v1"+path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-U", user)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, req)
	return wkResp{w.Code, w.Body.String()}
}

func (r wkResp) errCode() string {
	var b struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(r.Body), &b)
	return b.Error
}

func goodWorker() map[string]any {
	return map[string]any{"name": "queue", "command": "php artisan queue:work", "env": map[string]string{"TOKEN": wkSecret}}
}

func (e *wkEnv) create(t *testing.T, user string) string {
	t.Helper()
	r := e.do(user, "POST", "/workers", goodWorker())
	require.Equal(t, 201, r.Code, r.Body)
	var w struct{ ID string }
	require.NoError(t, json.Unmarshal([]byte(r.Body), &w))
	return w.ID
}

func TestWorkers_CreateSealsEnvAndApplies(t *testing.T) {
	e := newWkEnv(t)
	id := e.create(t, "ua")
	row := e.repo.rows[id]
	require.NotEmpty(t, row.EnvEnc)
	require.NotContains(t, string(row.EnvEnc), wkSecret)
	require.Equal(t, 1, e.agent.count("worker.apply"))
	var p map[string]any
	require.NoError(t, json.Unmarshal(e.agent.calls[0].Params, &p))
	require.Equal(t, "alice", p["username"])
	require.Equal(t, true, p["enabled"])
	require.Equal(t, true, p["allow_shell_scripts"])
	require.Equal(t, map[string]any{"TOKEN": wkSecret}, p["env"])
}

func TestWorkers_OtherTenantRefusedNoAgentCall(t *testing.T) {
	e := newWkEnv(t)
	id := e.create(t, "ua")
	n := len(e.agent.calls)
	for _, c := range [][2]string{{"GET", ""}, {"PATCH", ""}, {"DELETE", ""}, {"POST", "/restart"}, {"GET", "/logs"}} {
		r := e.do("ub", c[0], "/workers/"+id+c[1], map[string]any{"restart_sec": 9})
		require.Equal(t, 404, r.Code, c)
		require.Equal(t, "not_found", r.errCode())
	}
	require.Len(t, e.agent.calls, n)
	require.Contains(t, e.repo.rows, id)
}

func TestWorkers_GateAndCap(t *testing.T) {
	e := newWkEnv(t)
	e.pkg = &models.HostingPackage{ID: "p1", SSHEnabled: false}
	r := e.do("ua", "POST", "/workers", goodWorker())
	require.Equal(t, 403, r.Code)
	require.Equal(t, "shell_not_allowed", r.errCode())
	e.users["ua"].PackageID = nil // NULL package denies
	e.pkg = &models.HostingPackage{ID: "p1", SSHEnabled: true, MaxBackgroundWorkers: 10}
	require.Equal(t, 403, e.do("ua", "POST", "/workers", goodWorker()).Code)
	require.Empty(t, e.repo.rows)

	pk := "p1"
	e.users["ua"].PackageID = &pk
	for i := 0; i < 10; i++ {
		w := goodWorker()
		w["name"] = "w" + string(rune('a'+i))
		require.Equal(t, 201, e.do("ua", "POST", "/workers", w).Code)
	}
	r = e.do("ua", "POST", "/workers", goodWorker())
	require.Equal(t, 409, r.Code)
	require.Equal(t, "too_many_workers", r.errCode())
}

func TestWorkers_HeldCreateAndRestart(t *testing.T) {
	for name, hold := range map[string]func(*wkEnv){
		"suspended": func(e *wkEnv) { e.users["ua"].Suspended = true },
		"contained": func(e *wkEnv) { e.holdRow = &models.AccountContainment{Cron: true} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newWkEnv(t)
			hold(e)
			id := e.create(t, "ua")
			require.True(t, e.repo.rows[id].Enabled)
			var p map[string]any
			require.NoError(t, json.Unmarshal(e.agent.calls[0].Params, &p))
			require.Equal(t, false, p["enabled"])
			n := len(e.agent.calls)
			r := e.do("ua", "POST", "/workers/"+id+"/restart", nil)
			require.Equal(t, 409, r.Code)
			require.Equal(t, "account_"+name, r.errCode())
			require.Len(t, e.agent.calls, n)
		})
	}
}

func TestWorkers_HoldReadErrorCreateStoresNothingRestart500(t *testing.T) {
	e := newWkEnv(t)
	e.holdErr = errors.New("db down")
	r := e.do("ua", "POST", "/workers", goodWorker())
	require.Equal(t, 500, r.Code)
	require.Equal(t, "internal_error", r.errCode())
	require.Empty(t, e.repo.rows)
	require.Empty(t, e.agent.calls)

	e.holdErr = nil
	id := e.create(t, "ua")
	n := len(e.agent.calls)
	e.holdErr = errors.New("db down")
	r = e.do("ua", "POST", "/workers/"+id+"/restart", nil)
	require.Equal(t, 500, r.Code)
	require.Len(t, e.agent.calls, n)
}

func TestWorkers_PackageAndUserReadErrorsAre500(t *testing.T) {
	e := newWkEnv(t)
	e.userErr = errors.New("db down")
	r := e.do("ua", "POST", "/workers", goodWorker())
	require.Equal(t, 500, r.Code)
	require.Empty(t, e.repo.rows)
}

func TestWorkers_DeleteKeepsRowOnAgentError(t *testing.T) {
	e := newWkEnv(t)
	id := e.create(t, "ua")
	e.agent.fail = map[string]error{"worker.remove": errors.New("busy")}
	r := e.do("ua", "DELETE", "/workers/"+id, nil)
	require.Equal(t, 502, r.Code)
	require.Contains(t, e.repo.rows, id)
	e.agent.fail = nil
	require.Equal(t, 204, e.do("ua", "DELETE", "/workers/"+id, nil).Code)
	require.NotContains(t, e.repo.rows, id)
}

func TestWorkers_EnvVisibility(t *testing.T) {
	e := newWkEnv(t)
	id := e.create(t, "ua")

	owner := e.do("ua", "GET", "/workers/"+id, nil)
	require.Contains(t, owner.Body, wkSecret)
	require.Contains(t, owner.Body, `"env_names":["TOKEN"]`)

	for name, r := range map[string]wkResp{
		"list":       e.do("ua", "GET", "/workers", nil),
		"admin list": e.do("ad", "GET", "/admin/workers", nil, "X-Admin", "1"),
		"admin get":  e.do("ad", "GET", "/workers/"+id, nil, "X-Admin", "1"),
		"act-as get": e.do("ua", "GET", "/workers/"+id, nil, "X-Imp", "ad"),
	} {
		require.Equal(t, 200, r.Code, name)
		require.NotContains(t, r.Body, wkSecret, name)
		require.Contains(t, r.Body, `"TOKEN"`, name)
	}
	list := e.do("ua", "GET", "/workers", nil)
	var env struct {
		Data  []any `json:"data"`
		Total int   `json:"total"`
		Page  int   `json:"page"`
	}
	require.NoError(t, json.Unmarshal([]byte(list.Body), &env))
	require.Len(t, env.Data, 1)
	require.Equal(t, 1, env.Total)
	require.Equal(t, 1, env.Page)

	// Non-admin on the admin route.
	require.Equal(t, 403, e.do("ua", "GET", "/admin/workers", nil).Code)
}

func TestWorkers_TokenScopes(t *testing.T) {
	e := newWkEnv(t)
	r := e.do("ua", "GET", "/workers", nil, "X-Scopes", "write:*")
	require.Equal(t, 403, r.Code)
	require.Equal(t, "scope_not_permitted", r.errCode())
	require.Equal(t, 403, e.do("ua", "POST", "/workers", goodWorker(), "X-Scopes", "write:*").Code)
	require.Empty(t, e.repo.rows)
	require.Equal(t, 201, e.do("ua", "POST", "/workers", goodWorker(), "X-Full", "1").Code)
}

func TestWorkers_LogsAndStatus(t *testing.T) {
	e := newWkEnv(t)
	id := e.create(t, "ua")
	r := e.do("ua", "GET", "/workers/"+id+"/logs?lines=9999", nil)
	require.Equal(t, 200, r.Code, r.Body)
	require.Contains(t, r.Body, "hello")
	last := e.agent.calls[len(e.agent.calls)-1]
	require.Equal(t, "worker.logs", last.Method)
	require.Contains(t, string(last.Params), `"lines":500`)
	e.do("ua", "GET", "/workers/"+id+"/logs", nil)
	require.Contains(t, string(e.agent.calls[len(e.agent.calls)-1].Params), `"lines":100`)

	r = e.do("ua", "GET", "/workers/status", nil)
	require.Equal(t, 200, r.Code, r.Body)
	require.JSONEq(t, `{"workers":[]}`, r.Body)
}

func TestWorkers_ValidationAndConflictCodes(t *testing.T) {
	e := newWkEnv(t)
	bad := goodWorker()
	bad["command"] = "php a #b"
	r := e.do("ua", "POST", "/workers", bad)
	require.Equal(t, 422, r.Code)
	require.Equal(t, "command_invalid", r.errCode())
	require.NotContains(t, r.Body, wkSecret)
	e.create(t, "ua")
	r = e.do("ua", "POST", "/workers", goodWorker())
	require.Equal(t, 409, r.Code)
	require.Equal(t, "name_taken", r.errCode())
}

// No env value reaches a log line, even when the agent fails and echoes it.
func TestWorkers_NoEnvValueInLogs(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)

	e := newWkEnv(t)
	e.create(t, "ua")
	e.agent.fail = map[string]error{"worker.apply": errors.New("unit failed TOKEN=" + wkSecret)}
	w := goodWorker()
	w["name"] = "second"
	argvSecret := "ARGV-" + wkSecret
	w["command"] = "php run --token=" + argvSecret
	r := e.do("ua", "POST", "/workers", w)
	require.Equal(t, 502, r.Code)
	require.NotContains(t, r.Body, wkSecret)
	require.NotEmpty(t, buf.String(), "the agent failure was logged")
	require.NotContains(t, buf.String(), wkSecret)
	require.NotContains(t, buf.String(), argvSecret)
	for _, row := range e.repo.rows {
		if row.LastError != nil {
			require.NotContains(t, *row.LastError, wkSecret)
		}
	}
	require.False(t, strings.Contains(buf.String(), "queue:work"))
}
