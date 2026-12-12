package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// defaultMoveUsers answers FindByID from a map; the other UserRepository
// methods are never reached by the default-version route.
type defaultMoveUsers struct {
	repository.UserRepository
	users map[string]*models.User
}

func (u *defaultMoveUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if x, ok := u.users[id]; ok {
		return x, nil
	}
	return nil, repository.ErrNotFound
}

func dmUser(id, name string) *models.User {
	n := name
	return &models.User{ID: id, Username: &n}
}

// defaultMoveFixture: PHP 8.4 is the default; 8.4 and 8.6 are installed and
// running, 8.5 is installed but its FPM is down.
type defaultMoveFixture struct {
	agent    *agent.MockClient
	settings *fakeSettingsRepo
	pools    *mockPHPPoolRepo
	users    *defaultMoveUsers
}

func newDefaultMoveFixture(t *testing.T) *defaultMoveFixture {
	t.Helper()
	ag := agent.NewMockClient().On("php.version.status", map[string]any{
		"system_cli_version": "8.4",
		"versions": []map[string]any{
			{"version": "8.4", "installed": true, "fpm_running": true},
			{"version": "8.5", "installed": true, "fpm_running": false},
			{"version": "8.6", "installed": true, "fpm_running": true},
		},
	})
	return &defaultMoveFixture{
		agent:    ag,
		settings: &fakeSettingsRepo{s: &models.ServerSettings{ID: 1, DefaultPHPVersion: "8.4"}},
		pools:    newMockPHPPoolRepo(),
		users:    &defaultMoveUsers{users: map[string]*models.User{}},
	}
}

func (f *defaultMoveFixture) addPool(id, userID, version string, created time.Time, status string) {
	f.pools.pools[id] = &models.PHPPool{ID: id, UserID: userID, PHPVersion: version, Status: status, CreatedAt: created}
}

func (f *defaultMoveFixture) post(t *testing.T, body string, withPools bool) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	admin := r.Group("/api/v1/admin")
	if withPools {
		RegisterPHPVersionAdminRoutes(admin, f.agent, f.settings, f.pools, f.users)
	} else {
		RegisterPHPVersionAdminRoutes(admin, f.agent, f.settings, nil, nil)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/php/versions/8.6/default", strings.NewReader(body))
	if body == "" {
		req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/php/versions/8.6/default", nil)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestSetDefaultPHP_NoBodyOrFalseKeepsOldBehaviour(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", `{}`, `{"move_existing": false}`} {
		f := newDefaultMoveFixture(t)
		f.addPool("p1", "u1", "8.4", time.Unix(1, 0), "active")
		f.users.users["u1"] = dmUser("u1", "one")

		rec := f.post(t, body, true)
		require.Equal(t, http.StatusOK, rec.Code, "body %q: %s", body, rec.Body.String())
		assert.JSONEq(t, `{"default_version":"8.6"}`, rec.Body.String(), "body %q must give the old response", body)
		assert.Equal(t, "8.6", f.settings.s.DefaultPHPVersion)
		assert.Equal(t, "8.4", f.pools.pools["p1"].PHPVersion, "body %q must not move existing accounts", body)
		assert.Equal(t, "active", f.pools.pools["p1"].Status)
	}
}

func TestSetDefaultPHP_MoveExistingMovesAndReports(t *testing.T) {
	t.Parallel()
	f := newDefaultMoveFixture(t)
	base := time.Unix(100, 0)
	f.users.users = map[string]*models.User{
		"u1": dmUser("u1", "one"),
		"u2": dmUser("u2", "two"),
		"u3": dmUser("u3", "three"),
		"u4": dmUser("u4", "four"),
	}
	f.users.users["u2"].Suspended = true
	f.addPool("p1", "u1", "8.4", base, "active") // moved
	f.addPool("p2", "u2", "8.4", base, "active") // suspended: skipped
	f.addPool("p3", "u3", "8.4", base, "active") // collides with p3x
	f.addPool("p3x", "u3", "8.6", base.Add(time.Second), "active")
	f.addPool("p4", "u4", "8.5", base, "active") // default not on 8.4
	f.pools.mergeCarried = []string{"memory_limit", "opcache.memory_consumption"}
	f.pools.mergeReplaced = []string{"opcache.memory_consumption"}

	rec := f.post(t, `{"move_existing": true}`, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp struct {
		DefaultVersion string `json:"default_version"`
		Note           string `json:"note"`
		Moved          []struct {
			UserID               string   `json:"user_id"`
			Username             string   `json:"username"`
			PoolID               string   `json:"pool_id"`
			MergedPoolID         string   `json:"merged_pool_id"`
			CarriedIniOverrides  []string `json:"carried_ini_overrides"`
			ReplacedIniOverrides []string `json:"replaced_ini_overrides"`
		} `json:"moved"`
		Skipped []struct {
			UserID      string `json:"user_id"`
			Reason      string `json:"reason"`
			OtherPoolID string `json:"other_pool_id"`
		} `json:"skipped"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "8.6", resp.DefaultVersion)
	require.Len(t, resp.Moved, 2)
	assert.Equal(t, "u1", resp.Moved[0].UserID)
	assert.Equal(t, "one", resp.Moved[0].Username)
	assert.Equal(t, "p1", resp.Moved[0].PoolID)
	assert.Equal(t, "u3", resp.Moved[1].UserID)
	assert.Equal(t, "p3x", resp.Moved[1].MergedPoolID)
	assert.Equal(t, []string{"memory_limit", "opcache.memory_consumption"}, resp.Moved[1].CarriedIniOverrides)
	assert.Equal(t, []string{"opcache.memory_consumption"}, resp.Moved[1].ReplacedIniOverrides)
	assert.Empty(t, resp.Moved[0].CarriedIniOverrides, "an account with no merge reports no INI overrides")
	assert.Empty(t, resp.Note, "a move from an old default needs no note")
	assert.NotContains(t, f.pools.pools, "p3x")
	require.Len(t, resp.Skipped, 1)
	reasons := map[string]string{}
	for _, s := range resp.Skipped {
		reasons[s.UserID] = s.Reason
		if s.UserID == "u3" {
			assert.Equal(t, "p3x", s.OtherPoolID)
		}
	}
	assert.Equal(t, "suspended", reasons["u2"])
	assert.NotContains(t, reasons, "u3")

	assert.Equal(t, "8.6", f.pools.pools["p1"].PHPVersion)
	assert.Equal(t, "pending", f.pools.pools["p1"].Status)
	assert.Equal(t, "8.4", f.pools.pools["p2"].PHPVersion)
	assert.Equal(t, "active", f.pools.pools["p2"].Status)
	assert.Equal(t, "8.6", f.pools.pools["p3"].PHPVersion)
	assert.Equal(t, "pending", f.pools.pools["p3"].Status)
	assert.Equal(t, "8.5", f.pools.pools["p4"].PHPVersion)
	assert.Equal(t, "8.6", f.settings.s.DefaultPHPVersion)
}

// Moving to the version that already is the default finds no account on an
// old default; the response says so and names where the accounts are.
func TestSetDefaultPHP_MoveToCurrentDefaultExplains(t *testing.T) {
	t.Parallel()
	f := newDefaultMoveFixture(t)
	f.settings.s.DefaultPHPVersion = "8.6"
	f.addPool("p1", "u1", "8.4", time.Unix(1, 0), "active")
	f.users.users["u1"] = dmUser("u1", "one")

	rec := f.post(t, `{"move_existing": true}`, true)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Moved []json.RawMessage `json:"moved"`
		Note  string            `json:"note"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Empty(t, resp.Moved)
	assert.Equal(t, "8.6 was already the default, so no account was on an old default. "+
		"To move the accounts on 8.4: run `jabali php version default 8.4`, then `jabali php version default 8.6 --move-existing`.", resp.Note)
	assert.Equal(t, "8.4", f.pools.pools["p1"].PHPVersion)
}

func TestSetDefaultPHP_RejectsBadBodyBeforeChanging(t *testing.T) {
	t.Parallel()
	bodies := []string{
		`{"move_existing":"yes"}`,
		`{"move_exisitng": true}`,
		`{"move_existing": true} trailing`,
		`[true]`,
		`{"move_existing": true, "x": "` + strings.Repeat("a", 2048) + `"}`,
	}
	for _, body := range bodies {
		f := newDefaultMoveFixture(t)
		f.addPool("p1", "u1", "8.4", time.Unix(1, 0), "active")
		f.users.users["u1"] = dmUser("u1", "one")

		rec := f.post(t, body, true)
		assert.Equal(t, http.StatusBadRequest, rec.Code, "body %q", body)
		assert.Equal(t, "8.4", f.settings.s.DefaultPHPVersion, "body %q must not save the default", body)
		assert.Equal(t, "8.4", f.pools.pools["p1"].PHPVersion, "body %q must not move pools", body)
	}
}

func TestSetDefaultPHP_MoveNeedsPoolRepository(t *testing.T) {
	t.Parallel()
	f := newDefaultMoveFixture(t)
	rec := f.post(t, `{"move_existing": true}`, false)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "8.4", f.settings.s.DefaultPHPVersion)
}

func TestPHPVersionStatus_ReportsDefaultAccountsPerVersion(t *testing.T) {
	t.Parallel()
	f := newDefaultMoveFixture(t)
	f.addPool("a", "u1", "8.4", time.Unix(1, 0), "active")
	f.addPool("a2", "u1", "8.6", time.Unix(2, 0), "active") // not a default
	f.addPool("b", "u2", "8.4", time.Unix(1, 0), "active")
	f.addPool("c", "u3", "8.5", time.Unix(1, 0), "active")

	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterPHPVersionAdminRoutes(r.Group("/api/v1/admin"), f.agent, f.settings, f.pools, f.users)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/php/versions/status", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp struct {
		DefaultVersion   string         `json:"default_version"`
		DefaultAccounts  map[string]int `json:"default_accounts"`
		SystemCLIVersion string         `json:"system_cli_version"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "8.4", resp.DefaultVersion)
	assert.Equal(t, map[string]int{"8.4": 2, "8.5": 1}, resp.DefaultAccounts)
	assert.Equal(t, "8.4", resp.SystemCLIVersion)
}
