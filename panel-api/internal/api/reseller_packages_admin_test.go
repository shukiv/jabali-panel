package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// Reseller packages P1b, the admin side: the admin never lists, changes or
// deletes a reseller's own package, and a change to a base package reaches
// the users of the packages derived from it.

const (
	p1bBaseID    = "01P1BBASE00000000000000000"
	p1bDerivedID = "01P1BDERIVED00000000000000"
	p1bReseller  = "01P1BRESELLER0000000000000"
)

func p1bStr(s string) *string { return &s }

// p1bPackages seeds one admin base with SSH and webmail on, and one reseller
// package derived from it.
func p1bPackages() *memPackageRepo {
	repo := newMemPackageRepo()
	base := models.HostingPackage{ID: p1bBaseID, Name: "Base", DiskQuotaMB: 1000, BandwidthQuotaMB: 1000,
		SSHEnabled: true, WebmailEnabled: true, RedisKeysPerCall: models.RedisKeysPerCallDefault,
		FpmMaxChildrenCap: 20, FpmWorkerMemMb: 64}
	derived := base
	derived.ID, derived.Name = p1bDerivedID, "Zipora Small"
	derived.OwnerResellerID, derived.BasePackageID = p1bStr(p1bReseller), p1bStr(p1bBaseID)
	derived.DiskQuotaMB = 500
	repo.seed(&base)
	repo.seed(&derived)
	return repo
}

// p1bFanOut records the per-user reconciles and the webmail sweeps.
type p1bFanOut struct {
	mu      sync.Mutex
	ssh     []string
	pools   []string
	webmail int
}

func (f *p1bFanOut) ReconcileSSHKeysForUser(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ssh = append(f.ssh, id)
	return nil
}
func (f *p1bFanOut) ReapplyPHPPoolForUser(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pools = append(f.pools, id)
	return nil
}
func (f *p1bFanOut) ReconcileWebmailVhosts(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.webmail++
}
func (f *p1bFanOut) snapshot() (ssh, pools []string, webmail int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ssh, pools = append([]string{}, f.ssh...), append([]string{}, f.pools...)
	sort.Strings(ssh)
	sort.Strings(pools)
	return ssh, pools, f.webmail
}

// p1bRouter mounts the admin package routes; meta receives the audit metadata
// the handler attached to the request.
func p1bRouter(pkgs *memPackageRepo, users *memUserRepo, rec api.PackageReconciler, meta *map[string]any) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api/v1", func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin", IsAdmin: true})
		c.Next()
		if meta != nil {
			*meta = ginctx.AuditMeta(c)
		}
	})
	cfg := api.PackageHandlerConfig{Repo: pkgs}
	if users != nil {
		cfg.Users = users
	}
	if rec != nil {
		cfg.Reconciler = rec
	}
	api.RegisterPackageRoutes(g, cfg)
	return r
}

func TestAdminPackages_ListOmitsResellerPackages(t *testing.T) {
	r := p1bRouter(p1bPackages(), nil, nil, nil)
	w := doJSON(t, r, http.MethodGet, "/api/v1/packages", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Data  []models.HostingPackage `json:"data"`
		Total int                     `json:"total"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, 1, body.Total)
	require.Len(t, body.Data, 1)
	require.Equal(t, p1bBaseID, body.Data[0].ID)
}

func TestAdminPackages_PatchAndDeleteOfAResellerPackageAre409(t *testing.T) {
	pkgs := p1bPackages()
	r := p1bRouter(pkgs, nil, nil, nil)
	for _, c := range []struct {
		method string
		body   any
	}{
		{http.MethodPatch, map[string]any{"disk_quota_mb": 99999}},
		{http.MethodDelete, nil},
	} {
		w := doJSON(t, r, c.method, "/api/v1/packages/"+p1bDerivedID, c.body)
		require.Equal(t, http.StatusConflict, w.Code, "%s: %s", c.method, w.Body.String())
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, "reseller_package", body["error"], c.method)
	}
	got, err := pkgs.FindByID(context.Background(), p1bDerivedID)
	require.NoError(t, err, "the reseller package is still there")
	require.EqualValues(t, 500, got.DiskQuotaMB, "and unchanged")

	// GET still works: the admin reads a reseller package, it only cannot write it.
	w := doJSON(t, r, http.MethodGet, "/api/v1/packages/"+p1bDerivedID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// p1bFanOutFixture: one user on the base, one on the derived package, one on
// neither.
func p1bFanOutFixture() (*memPackageRepo, *memUserRepo, *p1bFanOut) {
	users := newMemUserRepo()
	users.seed(&models.User{ID: "on-base", Email: "a@example.com", PackageID: p1bStr(p1bBaseID)})
	users.seed(&models.User{ID: "on-derived", Email: "b@example.com", PackageID: p1bStr(p1bDerivedID), ParentUserID: p1bStr(p1bReseller)})
	users.seed(&models.User{ID: "elsewhere", Email: "c@example.com"})
	return p1bPackages(), users, &p1bFanOut{}
}

func TestAdminPackages_BasePHPChangeReRendersTheDerivedPackagesPools(t *testing.T) {
	pkgs, users, rec := p1bFanOutFixture()
	var meta map[string]any
	r := p1bRouter(pkgs, users, rec, &meta)

	w := doJSON(t, r, http.MethodPatch, "/api/v1/packages/"+p1bBaseID, map[string]any{"php_disabled_functions": "exec,system"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	require.Eventually(t, func() bool {
		_, pools, _ := rec.snapshot()
		return len(pools) == 2
	}, 2*time.Second, 10*time.Millisecond, "the base's and the derived package's users both re-render")
	ssh, pools, webmail := rec.snapshot()
	require.Equal(t, []string{"on-base", "on-derived"}, pools)
	require.Empty(t, ssh, "SSH did not change")
	require.Zero(t, webmail, "webmail did not change")

	derived, err := pkgs.FindByID(context.Background(), p1bDerivedID)
	require.NoError(t, err)
	require.NotNil(t, derived.PHPDisabledFunctions)
	require.Equal(t, "exec,system", *derived.PHPDisabledFunctions, "the copied policy followed the base")
	require.EqualValues(t, 500, derived.DiskQuotaMB, "the reseller's own lower limit stays")

	// The audit row names the re-synced package and its changed columns, never an id.
	raw, err := json.Marshal(meta)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"name":"Zipora Small"`)
	require.Contains(t, string(raw), "php_disabled_functions")
	require.NotContains(t, string(raw), p1bDerivedID)
	require.NotContains(t, string(raw), p1bReseller)
}

func TestAdminPackages_BaseSSHOffReconcilesTheDerivedPackagesUsers(t *testing.T) {
	pkgs, users, rec := p1bFanOutFixture()
	r := p1bRouter(pkgs, users, rec, nil)

	w := doJSON(t, r, http.MethodPatch, "/api/v1/packages/"+p1bBaseID, map[string]any{"ssh_enabled": false})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	require.Eventually(t, func() bool {
		ssh, _, _ := rec.snapshot()
		return len(ssh) == 2
	}, 2*time.Second, 10*time.Millisecond)
	ssh, pools, _ := rec.snapshot()
	require.Equal(t, []string{"on-base", "on-derived"}, ssh)
	require.Empty(t, pools, "PHP did not change")

	derived, err := pkgs.FindByID(context.Background(), p1bDerivedID)
	require.NoError(t, err)
	require.False(t, derived.SSHEnabled, "off on the base forces off on the derived package")
}

func TestAdminPackages_BaseWebmailFlipSweepsOnceForBaseAndDerived(t *testing.T) {
	pkgs, users, rec := p1bFanOutFixture()
	r := p1bRouter(pkgs, users, rec, nil)

	w := doJSON(t, r, http.MethodPatch, "/api/v1/packages/"+p1bBaseID, map[string]any{"webmail_enabled": false})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	require.Eventually(t, func() bool {
		_, _, webmail := rec.snapshot()
		return webmail >= 1
	}, 2*time.Second, 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	_, _, webmail := rec.snapshot()
	require.Equal(t, 1, webmail, "one sweep covers the base and its derived packages")
}

// The admin user create and update answer 409 with the package and the
// reseller's username when given a reseller's own package for an account that
// is not that reseller's customer.
func TestAdminUsers_ResellerPackageForAnotherAccountIs409(t *testing.T) {
	users := newMemUserRepo()
	admin := makeUser(t, "admin@example.com", true, "adminpassword")
	target := makeUser(t, "u@example.com", false, "password01")
	reseller := makeUser(t, "r@example.com", false, "password01")
	reseller.ID, reseller.Username, reseller.IsReseller = p1bReseller, p1bStr("zipora"), true
	users.seed(admin)
	users.seed(target)
	users.seed(reseller)
	r := buildRouterWithPackages(users, p1bPackages(), &auth.AccessClaims{UserID: admin.ID, IsAdmin: true})

	for name, w := range map[string]interface{ Result() *http.Response }{
		"update": doJSON(t, r, http.MethodPatch, "/api/v1/users/"+target.ID, map[string]any{"package_id": p1bDerivedID}),
		"create": doJSON(t, r, http.MethodPost, "/api/v1/users", map[string]any{
			"email": "new@example.com", "username": "newacct", "password": "long-enough-password",
			"package_id": p1bDerivedID, "skip_provision": true,
		}),
	} {
		res := w.Result()
		var body map[string]any
		require.NoError(t, json.NewDecoder(res.Body).Decode(&body), name)
		require.Equal(t, http.StatusConflict, res.StatusCode, "%s: %v", name, body)
		require.Equal(t, "package_owner_mismatch", body["error"], name)
		detail, _ := body["detail"].(string)
		require.Contains(t, detail, `"Zipora Small"`, name)
		require.Contains(t, detail, `"zipora"`, name)
		require.NotContains(t, detail, p1bReseller, name)
	}
	got, err := users.FindByID(context.Background(), target.ID)
	require.NoError(t, err)
	require.Nil(t, got.PackageID, "the account's package is untouched")
	_, err = users.FindByEmail(context.Background(), "new@example.com")
	require.Error(t, err, "no account was created")
}
