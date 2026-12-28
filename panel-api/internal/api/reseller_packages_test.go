package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/packageops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Reseller packages P2: the reseller's own package routes against a fake
// store that keeps the real store's rules (lookups by id and owner, the
// allowed list, the 20-package limit) and runs the real derive and edit.

const (
	rpResellerA = "01ARZ3NDEKTSV4RRFFQ69G5RSA"
	rpResellerB = "01ARZ3NDEKTSV4RRFFQ69G5RSB"
	rpTenant    = "01ARZ3NDEKTSV4RRFFQ69G5TEN"
	rpCustomer  = "01ARZ3NDEKTSV4RRFFQ69G5CVS"
	rpBase      = "01ARZ3NDEKTSV4RRFFQ69G5BA1" // admin package, allowed for A
	rpBaseOther = "01ARZ3NDEKTSV4RRFFQ69G5BA2" // admin package, not allowed for A
	rpPkgA      = "01ARZ3NDEKTSV4RRFFQ69G5PKA" // A's package
	rpPkgB      = "01ARZ3NDEKTSV4RRFFQ69G5PKB" // B's package
	rpMissing   = "01ARZ3NDEKTSV4RRFFQ69G5ZZZ"
)

type rpStore struct {
	mu        sync.Mutex
	admin     map[string]*models.HostingPackage
	allowed   map[string][]string
	owned     map[string]*models.HostingPackage
	customers map[string]int64
	calls     int
	fail      error // returned by every write when set
}

func rpStrPtr(s string) *string { return &s }

func newRPStore() *rpStore {
	base := func(id, name string) *models.HostingPackage {
		return &models.HostingPackage{ID: id, Name: name, DiskQuotaMB: 1000, BandwidthQuotaMB: 2000, MaxDomains: 10,
			MaxEmailAccounts: 10, MaxDatabases: 10, MaxDatabaseUsers: 10, MaxFTPAccounts: 5, SSHEnabled: true,
			GitDeployEnabled: true, ComposerEnabled: true, CPUQuotaPercent: 50, MemoryLimitMB: 512,
			PHPDisabledFunctions: rpStrPtr("exec"), EgressSSHOutCIDRs: `["203.0.113.0/24"]`}
	}
	own := func(id, owner, name string) *models.HostingPackage {
		p := base(id, name)
		p.OwnerResellerID, p.BasePackageID = rpStrPtr(owner), rpStrPtr(rpBase)
		p.DiskQuotaMB, p.BandwidthQuotaMB = 100, 200
		p.CreatedAt, p.UpdatedAt = time.Unix(1700000000, 0).UTC(), time.Unix(1700000000, 0).UTC()
		return p
	}
	return &rpStore{
		admin:     map[string]*models.HostingPackage{rpBase: base(rpBase, "Tier 1"), rpBaseOther: base(rpBaseOther, "Tier 2")},
		allowed:   map[string][]string{rpResellerA: {rpBase}, rpResellerB: {rpBase}},
		owned:     map[string]*models.HostingPackage{rpPkgA: own(rpPkgA, rpResellerA, "A Small"), rpPkgB: own(rpPkgB, rpResellerB, "B Small")},
		customers: map[string]int64{},
	}
}

func (s *rpStore) mine(resellerID, id string) *models.HostingPackage {
	p := s.owned[id]
	if p == nil || p.OwnerResellerID == nil || *p.OwnerResellerID != resellerID {
		return nil
	}
	return p
}

func (s *rpStore) ownedDTO(p *models.HostingPackage) repository.OwnedPackage {
	return repository.OwnedPackage{Package: *p, BaseName: s.admin[*p.BasePackageID].Name, Customers: s.customers[p.ID]}
}

func (s *rpStore) ListOwned(_ context.Context, resellerID string) ([]repository.OwnedPackage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	out := []repository.OwnedPackage{}
	for id := range s.owned {
		if p := s.mine(resellerID, id); p != nil {
			out = append(out, s.ownedDTO(p))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Package.Name < out[j].Package.Name })
	return out, nil
}

func (s *rpStore) GetOwned(_ context.Context, resellerID, id string) (*repository.OwnedPackage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	p := s.mine(resellerID, id)
	if p == nil {
		return nil, repository.ErrNotFound
	}
	out := s.ownedDTO(p)
	return &out, nil
}

func (s *rpStore) nameTaken(resellerID, id, name string) bool {
	for _, p := range s.owned {
		if p.ID != id && *p.OwnerResellerID == resellerID && p.Name == name {
			return true
		}
	}
	return false
}

func (s *rpStore) CreateResellerPackage(_ context.Context, resellerID, baseID string, derive func(*models.HostingPackage, string) (*models.HostingPackage, error)) (*models.HostingPackage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	p, err := func() (*models.HostingPackage, error) {
		if s.fail != nil {
			return nil, s.fail
		}
		base := s.admin[baseID]
		if base == nil {
			if s.owned[baseID] != nil {
				return nil, repository.ErrBaseNotAdminPackage
			}
			return nil, repository.ErrNotFound
		}
		ok := false
		for _, id := range s.allowed[resellerID] {
			ok = ok || id == baseID
		}
		if !ok {
			return nil, repository.ErrBaseNotAllowed
		}
		n := 0
		for id := range s.owned {
			if s.mine(resellerID, id) != nil {
				n++
			}
		}
		if n >= 20 {
			return nil, repository.ErrResellerPackageLimit
		}
		p, err := derive(base, resellerID)
		if err != nil {
			return nil, err
		}
		if s.nameTaken(resellerID, p.ID, p.Name) {
			return nil, repository.ErrConflict
		}
		p.CreatedAt, p.UpdatedAt = time.Unix(1700000100, 0).UTC(), time.Unix(1700000100, 0).UTC()
		s.owned[p.ID] = p
		return p, nil
	}()
	if err != nil {
		return nil, fmt.Errorf("create reseller package: %w", err)
	}
	return p, nil
}

func (s *rpStore) UpdateOwned(_ context.Context, resellerID, id string, edit repository.ResellerEditFunc, columns []string) (*models.HostingPackage, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	out, cols, err := func() (*models.HostingPackage, []string, error) {
		if s.fail != nil {
			return nil, nil, s.fail
		}
		cur := s.mine(resellerID, id)
		if cur == nil {
			return nil, nil, repository.ErrNotFound
		}
		if len(columns) == 0 {
			return nil, nil, errors.New("no columns")
		}
		out, cols, err := edit(s.admin[*cur.BasePackageID], cur)
		if err != nil {
			return nil, nil, err
		}
		if len(cols) == 0 {
			return cur, nil, nil
		}
		if s.nameTaken(resellerID, id, out.Name) {
			return nil, nil, repository.ErrConflict
		}
		s.owned[id] = out
		return out, cols, nil
	}()
	if err != nil {
		return nil, nil, fmt.Errorf("update reseller package: %w", err)
	}
	return out, cols, nil
}

func (s *rpStore) DeleteOwned(_ context.Context, resellerID, id string) (*models.HostingPackage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	p := s.mine(resellerID, id)
	switch {
	case s.fail != nil:
		return nil, fmt.Errorf("delete reseller package: %w", s.fail)
	case p == nil:
		return nil, fmt.Errorf("delete reseller package: %w", repository.ErrNotFound)
	case s.customers[id] > 0:
		return nil, fmt.Errorf("delete reseller package: %w", &repository.PackageInUseError{Users: s.customers[id]})
	}
	delete(s.owned, id)
	return p, nil
}

// rpUsers answers FindByID and the List the SSH fan-out reads.
type rpUsers struct {
	resellerUsersTestFake
	mu    sync.Mutex
	lists int
}

func (f *rpUsers) List(context.Context, repository.ListOptions) ([]models.User, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	out := []models.User{}
	for _, u := range f.users {
		out = append(out, *u)
	}
	return out, int64(len(out)), nil
}

type rpReconciler struct {
	mu  sync.Mutex
	ssh []string
}

func (r *rpReconciler) ReconcileSSHKeysForUser(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ssh = append(r.ssh, id)
	return nil
}
func (r *rpReconciler) ReapplyPHPPoolForUser(context.Context, string) error { return nil }
func (r *rpReconciler) ReconcileWebmailVhosts(context.Context)              {}

type rpEnv struct {
	router *gin.Engine
	store  *rpStore
	users  *rpUsers
	audit  *resellerAuditFake
	rec    *rpReconciler
	strict *int
	claims *auth.AccessClaims
}

func rpUser(id, name string, reseller bool, parent, pkg *string) *models.User {
	return &models.User{ID: id, Username: &name, IsReseller: reseller, ParentUserID: parent, PackageID: pkg}
}

func newRPEnv(t *testing.T) *rpEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	env := &rpEnv{store: newRPStore(), audit: &resellerAuditFake{}, rec: &rpReconciler{}, strict: new(int),
		claims: &auth.AccessClaims{UserID: rpResellerA, IsReseller: true}}
	env.users = &rpUsers{resellerUsersTestFake: resellerUsersTestFake{users: map[string]*models.User{
		rpResellerA: rpUser(rpResellerA, "zipora", true, nil, nil),
		rpResellerB: rpUser(rpResellerB, "other", true, nil, nil),
		rpTenant:    rpUser(rpTenant, "solo", false, nil, rpStrPtr(rpBase)),
		rpCustomer:  rpUser(rpCustomer, "web1", false, rpStrPtr(rpResellerA), rpStrPtr(rpPkgA)),
	}}}
	env.router = gin.New()
	env.router.Use(func(c *gin.Context) { ginctx.SetClaims(c, env.claims); c.Next() })
	RegisterResellerPackageRoutes(env.router.Group("/api/v1"), ResellerPackageHandlerConfig{
		Users: env.users, Store: env.store, AuditEvents: env.audit, Reconciler: env.rec,
		StrictRateLimit: func(c *gin.Context) { *env.strict++; c.Next() },
		Log:             slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return env
}

func (e *rpEnv) do(method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "/api/v1/reseller/packages"+path, rd)
	req.Header.Set("Content-Type", "application/json")
	e.router.ServeHTTP(w, req)
	return w
}

func rpJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	return out
}

func rpKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var rpDTOKeys = []string{"bandwidth_quota_mb", "base_package_id", "base_package_name", "composer_enabled", "created_at",
	"customers", "disk_quota_mb", "git_deploy_enabled", "id", "max_background_workers", "max_database_users", "max_databases", "max_domains",
	"max_email_accounts", "max_ftp_accounts", "name", "ssh_enabled", "updated_at"}

func TestResellerPackageRoutesPanicWithoutRequiredDeps(t *testing.T) {
	for _, cfg := range []ResellerPackageHandlerConfig{{Store: newRPStore()}, {Users: &rpUsers{}}} {
		require.Panics(t, func() { RegisterResellerPackageRoutes(gin.New().Group("/api/v1"), cfg) })
	}
}

// 11. Every route answers the one DTO: the key set is asserted, so a new
// model field can never leak.
func TestResellerPackageCreateAnswersExactlyTheDTO(t *testing.T) {
	env := newRPEnv(t)
	w := env.do("POST", "", `{"base_package_id":"`+rpBase+`","name":"  Mini  ","disk_quota_mb":500,"ssh_enabled":false}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	got := rpJSON(t, w)
	require.Equal(t, rpDTOKeys, rpKeys(got))
	require.Equal(t, "Mini", got["name"])
	require.Equal(t, rpBase, got["base_package_id"])
	require.Equal(t, "Tier 1", got["base_package_name"])
	require.EqualValues(t, 500, got["disk_quota_mb"])
	require.EqualValues(t, 2000, got["bandwidth_quota_mb"], "a field left out takes the base's value")
	require.Equal(t, false, got["ssh_enabled"])
	require.Equal(t, true, got["composer_enabled"])
	require.EqualValues(t, 0, got["customers"])
	id := got["id"].(string)
	require.True(t, ids.IsValidULID(id))

	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/" + id, ""},
		{"PATCH", "/" + id, `{"max_domains":3}`},
	} {
		w := env.do(tc.method, tc.path, tc.body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, rpDTOKeys, rpKeys(rpJSON(t, w)), tc.method)
	}
	w = env.do("GET", "", "")
	require.Equal(t, http.StatusOK, w.Code)
	list := rpJSON(t, w)
	require.Equal(t, []string{"data", "page", "page_size", "total"}, rpKeys(list))
	require.EqualValues(t, 2, list["total"])
	require.EqualValues(t, 1, list["page"])
	require.EqualValues(t, 20, list["page_size"])
	rows := list["data"].([]any)
	require.Len(t, rows, 2)
	require.Equal(t, "A Small", rows[0].(map[string]any)["name"], "ordered by name; B's package is not listed")
	require.Equal(t, rpDTOKeys, rpKeys(rows[1].(map[string]any)))
}

func TestResellerPackageListIsAnEmptyArrayWhenTheResellerOwnsNone(t *testing.T) {
	env := newRPEnv(t)
	delete(env.store.owned, rpPkgA)
	w := env.do("GET", "", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"data":[]`)
}

// 12. Fields a reseller may not set change nothing.
func TestResellerPackagePrivilegeFieldsInTheBodyChangeNothing(t *testing.T) {
	env := newRPEnv(t)
	// GH #2907: the tenant backup destination kinds follow the base package; a
	// reseller asking for sftp on top of the base's s3 gets s3.
	env.store.admin[rpBase].TenantBackupDestinationKinds = "s3"
	extra := `"cpu_quota_percent":999,"memory_limit_mb":99999,"php_disabled_functions":"","egress_ssh_out_cidrs":["0.0.0.0/0"],"tenant_backup_destination_kinds":"sftp,s3","owner_reseller_id":"` + rpResellerB + `","id":"` + rpMissing + `"`
	w := env.do("POST", "", `{"base_package_id":"`+rpBase+`","name":"Sneaky",`+extra+`}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := env.store.owned[rpJSON(t, w)["id"].(string)]
	require.NotNil(t, created)
	base := env.store.admin[rpBase]
	require.Equal(t, rpResellerA, *created.OwnerResellerID)
	require.EqualValues(t, base.CPUQuotaPercent, created.CPUQuotaPercent)
	require.EqualValues(t, base.MemoryLimitMB, created.MemoryLimitMB)
	require.Equal(t, "exec", *created.PHPDisabledFunctions)
	require.JSONEq(t, `["203.0.113.0/24"]`, created.EgressSSHOutCIDRs)
	require.Equal(t, "s3", created.TenantBackupDestinationKinds, "a reseller cannot widen the base's tenant destination kinds")

	before := *env.store.owned[rpPkgA]
	w = env.do("PATCH", "/"+rpPkgA, `{"base_package_id":"`+rpBaseOther+`",`+extra+`}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, before, *env.store.owned[rpPkgA], "nothing a reseller may not set is written")
	require.Equal(t, rpBase, rpJSON(t, w)["base_package_id"])
	require.Len(t, env.audit.rows, 1, "the PATCH changed nothing, so it is not audited")
}

// 13. Every row of the error table, wrapped the way the store wraps.
func TestWriteResellerPackageErrorTable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name     string
		err      error
		creating bool
		status   int
		body     string
	}{
		{"not found on get/update/delete", repository.ErrNotFound, false, 404, `{"error":"not_found"}`},
		{"create: base missing", repository.ErrNotFound, true, 422, `{"error":"base_not_allowed"}`},
		{"create: base not allowed", repository.ErrBaseNotAllowed, true, 422, `{"error":"base_not_allowed"}`},
		{"create: base is a reseller package (repository)", repository.ErrBaseNotAdminPackage, true, 422, `{"error":"base_not_allowed"}`},
		{"create: base is a reseller package (packageops)", packageops.ErrBaseNotAdminPackage, true, 422, `{"error":"base_not_allowed"}`},
		{"invalid name", packageops.ErrInvalidPackageName, true, 422, `{"error":"invalid_name"}`},
		{"above base", packageops.ErrAboveBase{Field: "DiskQuotaMB"}, false, 422, `{"error":"above_base","field":"disk_quota_mb"}`},
		{"above base (switch)", packageops.ErrAboveBase{Field: "SSHEnabled"}, true, 422, `{"error":"above_base","field":"ssh_enabled"}`},
		{"not finite", packageops.ErrNotFinite{Field: "BandwidthQuotaMB"}, true, 422, `{"error":"not_finite","field":"bandwidth_quota_mb"}`},
		{"unlimited not allowed", packageops.ErrUnlimitedNotAllowed{Field: "MaxEmailAccounts"}, false, 422, `{"error":"unlimited_not_allowed","field":"max_email_accounts"}`},
		{"package in use", &repository.PackageInUseError{Users: 3}, false, 409, `{"error":"package_in_use","users":3}`},
		{"name taken", repository.ErrConflict, false, 409, `{"error":"name_taken"}`},
		{"name taken on create", repository.ErrConflict, true, 409, `{"error":"name_taken"}`},
		{"package limit", repository.ErrResellerPackageLimit, true, 409, `{"error":"package_limit"}`},
		{"quota disk", repository.ErrQuotaDisk, false, 422, `{"error":"quota_disk"}`},
		{"quota bandwidth", repository.ErrQuotaBandwidth, false, 422, `{"error":"quota_bandwidth"}`},
		{"reseller suspended", repository.ErrResellerSuspended, true, 403, `{"error":"reseller_suspended"}`},
		{"reseller not eligible", repository.ErrResellerNotEligible, false, 403, `{"error":"forbidden"}`},
		{"anything else", errors.New("dial tcp: database of reseller other is down"), false, 500, `{"error":"internal"}`},
		{"a base error outside create is internal", repository.ErrBaseNotAllowed, false, 500, `{"error":"internal"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logged bytes.Buffer
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/api/v1/reseller/packages", nil)
			writeResellerPackageError(c, slog.New(slog.NewTextHandler(&logged, nil)), fmt.Errorf("update reseller package: %w", tc.err), tc.creating)
			require.Equal(t, tc.status, w.Code)
			require.JSONEq(t, tc.body, w.Body.String())
			require.Equal(t, tc.status == 500, logged.Len() > 0, "only an internal error is logged")
		})
	}
}

// Every packageops field name has its JSON name.
func TestResellerPackageJSONFieldCoversEveryEditableField(t *testing.T) {
	for name, class := range packageops.ResellerFieldClasses {
		if class == packageops.Identity || class == packageops.Copied {
			continue
		}
		if resellerPackageJSONField[name] == "" {
			t.Errorf("no JSON name for %s", name)
		}
	}
}

// 13, through the routes: the refusals of the real derive and edit.
func TestResellerPackageRouteRefusals(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		prep                     func(env *rpEnv)
		status                   int
		want                     string
	}{
		{"create above base", "POST", "", `{"base_package_id":"` + rpBase + `","name":"x","disk_quota_mb":1001}`, nil, 422, `{"error":"above_base","field":"disk_quota_mb"}`},
		{"create not finite", "POST", "", `{"base_package_id":"` + rpBase + `","name":"x","bandwidth_quota_mb":0}`, nil, 422, `{"error":"not_finite","field":"bandwidth_quota_mb"}`},
		{"create unlimited", "POST", "", `{"base_package_id":"` + rpBase + `","name":"x","max_domains":0}`, nil, 422, `{"error":"unlimited_not_allowed","field":"max_domains"}`},
		{"create without a name", "POST", "", `{"base_package_id":"` + rpBase + `"}`, nil, 422, `{"error":"invalid_name"}`},
		{"create duplicate name", "POST", "", `{"base_package_id":"` + rpBase + `","name":"A Small"}`, nil, 409, `{"error":"name_taken"}`},
		{"create bad JSON", "POST", "", `{"base_package_id":`, nil, 400, `{"error":"invalid_request"}`},
		{"create negative number", "POST", "", `{"base_package_id":"` + rpBase + `","name":"x","disk_quota_mb":-1}`, nil, 400, `{"error":"invalid_request"}`},
		{"update switch above base", "PATCH", "/" + rpPkgA, `{"ssh_enabled":true}`, func(env *rpEnv) {
			env.store.admin[rpBase].SSHEnabled = false
			env.store.owned[rpPkgA].SSHEnabled = false
		}, 422, `{"error":"above_base","field":"ssh_enabled"}`},
		{"update empty name", "PATCH", "/" + rpPkgA, `{"name":"   "}`, nil, 422, `{"error":"invalid_name"}`},
		{"update over the disk quota", "PATCH", "/" + rpPkgA, `{"disk_quota_mb":900}`, func(env *rpEnv) { env.store.fail = repository.ErrQuotaDisk }, 422, `{"error":"quota_disk"}`},
		{"update over the bandwidth quota", "PATCH", "/" + rpPkgA, `{"bandwidth_quota_mb":900}`, func(env *rpEnv) { env.store.fail = repository.ErrQuotaBandwidth }, 422, `{"error":"quota_bandwidth"}`},
		{"update suspended meanwhile", "PATCH", "/" + rpPkgA, `{"name":"y"}`, func(env *rpEnv) { env.store.fail = repository.ErrResellerSuspended }, 403, `{"error":"reseller_suspended"}`},
		{"update bad JSON", "PATCH", "/" + rpPkgA, `[]`, nil, 400, `{"error":"invalid_request"}`},
		{"delete in use", "DELETE", "/" + rpPkgA, "", func(env *rpEnv) { env.store.customers[rpPkgA] = 2 }, 409, `{"error":"package_in_use","users":2}`},
		{"delete: store failure", "DELETE", "/" + rpPkgA, "", func(env *rpEnv) { env.store.fail = errors.New("boom") }, 500, `{"error":"internal"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newRPEnv(t)
			if tc.prep != nil {
				tc.prep(env)
			}
			before := len(env.store.owned)
			w := env.do(tc.method, tc.path, tc.body)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.JSONEq(t, tc.want, w.Body.String())
			require.Len(t, env.store.owned, before)
			require.Empty(t, env.audit.rows, "a refused write is not audited")
		})
	}
}

// 14. Another reseller's package answers exactly as a missing id does, and
// every wrong base answers the same base_not_allowed.
func TestResellerPackageCrossResellerAnswersAreIndistinguishable(t *testing.T) {
	env := newRPEnv(t)
	for _, tc := range []struct{ method, body string }{{"GET", ""}, {"PATCH", `{"name":"mine now"}`}, {"DELETE", ""}} {
		foreign := env.do(tc.method, "/"+rpPkgB, tc.body)
		missing := env.do(tc.method, "/"+rpMissing, tc.body)
		admin := env.do(tc.method, "/"+rpBase, tc.body)
		require.Equal(t, http.StatusNotFound, foreign.Code, tc.method)
		require.JSONEq(t, `{"error":"not_found"}`, foreign.Body.String())
		require.Equal(t, missing.Body.String(), foreign.Body.String(), tc.method)
		require.Equal(t, missing.Code, admin.Code, tc.method)
		require.Equal(t, missing.Body.String(), admin.Body.String(), tc.method)
	}
	require.Equal(t, "B Small", env.store.owned[rpPkgB].Name, "B's package is untouched")
	require.Contains(t, env.store.admin, rpBase)

	var bodies []string
	for _, base := range []string{rpPkgB, rpBaseOther, rpMissing, "not-a-ulid", ""} {
		w := env.do("POST", "", `{"base_package_id":"`+base+`","name":"x"}`)
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, base)
		bodies = append(bodies, w.Body.String())
	}
	for _, b := range bodies {
		require.Equal(t, `{"error":"base_not_allowed"}`, b)
	}
	require.Empty(t, env.audit.rows)
}

// 15. An id that is not a ULID never reaches the store.
func TestResellerPackageNonULIDIDIsNotFoundWithoutAStoreCall(t *testing.T) {
	env := newRPEnv(t)
	for _, method := range []string{"GET", "PATCH", "DELETE"} {
		w := env.do(method, "/not-a-ulid", `{"name":"x"}`)
		require.Equal(t, http.StatusNotFound, w.Code, method)
		require.JSONEq(t, `{"error":"not_found"}`, w.Body.String())
	}
	require.Zero(t, env.store.calls)
}

// 16. Only an active reseller gets in.
func TestResellerPackageRoutesRefuseEveryoneButAnActiveReseller(t *testing.T) {
	routes := []struct{ method, path, body string }{
		{"GET", "", ""}, {"POST", "", `{"base_package_id":"` + rpBase + `","name":"x"}`},
		{"GET", "/" + rpPkgA, ""}, {"PATCH", "/" + rpPkgA, `{"name":"x"}`}, {"DELETE", "/" + rpPkgA, ""},
	}
	for _, tc := range []struct {
		name   string
		claims auth.AccessClaims
		prep   func(env *rpEnv)
		code   string
	}{
		{"plain tenant", auth.AccessClaims{UserID: rpTenant}, nil, "forbidden"},
		{"customer", auth.AccessClaims{UserID: rpCustomer}, nil, "forbidden"},
		{"admin", auth.AccessClaims{UserID: rpTenant, IsAdmin: true}, nil, "forbidden"},
		{"reseller claim, flag since removed", auth.AccessClaims{UserID: rpResellerA, IsReseller: true}, func(env *rpEnv) { env.users.users[rpResellerA].IsReseller = false }, "forbidden"},
		{"suspended reseller", auth.AccessClaims{UserID: rpResellerA, IsReseller: true}, func(env *rpEnv) { env.users.users[rpResellerA].Suspended = true }, "reseller_suspended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newRPEnv(t)
			*env.claims = tc.claims
			if tc.prep != nil {
				tc.prep(env)
			}
			for _, rt := range routes {
				w := env.do(rt.method, rt.path, rt.body)
				require.Equal(t, http.StatusForbidden, w.Code, rt.method+" "+rt.path)
				require.JSONEq(t, `{"error":"`+tc.code+`"}`, w.Body.String())
			}
			require.Zero(t, env.store.calls)
			require.Empty(t, env.audit.rows)
		})
	}
}

// 17. The strict rate limit runs on the writes only.
func TestResellerPackageStrictRateLimitRunsOnWritesOnly(t *testing.T) {
	env := newRPEnv(t)
	env.do("GET", "", "")
	env.do("GET", "/"+rpPkgA, "")
	require.Zero(t, *env.strict)
	env.do("POST", "", `{"base_package_id":"`+rpBase+`","name":"x"}`)
	require.Equal(t, 1, *env.strict)
	env.do("PATCH", "/"+rpPkgA, `{"name":"y"}`)
	require.Equal(t, 2, *env.strict)
	env.do("DELETE", "/"+rpPkgA, "")
	require.Equal(t, 3, *env.strict)
}

// 18. One audit event per successful write, with names and no ids in Meta.
func TestResellerPackageWritesAreAudited(t *testing.T) {
	env := newRPEnv(t)
	w := env.do("POST", "", `{"base_package_id":"`+rpBase+`","name":"Mini"}`)
	require.Equal(t, http.StatusCreated, w.Code)
	id := rpJSON(t, w)["id"].(string)
	require.Equal(t, http.StatusOK, env.do("PATCH", "/"+id, `{"name":"Mini 2","ssh_enabled":false}`).Code)
	require.Equal(t, http.StatusNoContent, env.do("DELETE", "/"+id, "").Code)
	require.Empty(t, env.store.owned[id])

	require.Len(t, env.audit.rows, 3)
	want := []struct{ action, meta string }{
		{"reseller.package.create", `{"reseller_username":"zipora","package":"Mini","base_package":"Tier 1"}`},
		{"reseller.package.update", `{"reseller_username":"zipora","package":"Mini 2","changed":["name","ssh_enabled"]}`},
		{"reseller.package.delete", `{"reseller_username":"zipora","package":"Mini 2"}`},
	}
	for i, ev := range env.audit.rows {
		require.Equal(t, want[i].action, ev.Action)
		require.Equal(t, models.AuditActorReseller, ev.ActorKind)
		require.Equal(t, rpResellerA, *ev.ActorUserID)
		require.Equal(t, "package", ev.TargetType)
		require.Equal(t, id, ev.TargetID)
		require.Equal(t, models.AuditResultOK, ev.Result)
		require.JSONEq(t, want[i].meta, string(ev.Meta))
		require.NotContains(t, string(ev.Meta), "01ARZ", "Meta holds names, never ids")
		require.NotNil(t, ev.SourceIP)
	}
}

// 19. Turning SSH off reconciles exactly the accounts on that package; an
// update without an SSH change reconciles nobody.
func TestResellerPackageSSHChangeReconcilesTheAccountsOnThePackage(t *testing.T) {
	env := newRPEnv(t)
	onOther := rpUser("01ARZ3NDEKTSV4RRFFQ69G5CV2", "web2", false, rpStrPtr(rpResellerB), rpStrPtr(rpPkgB))
	env.users.users[onOther.ID] = onOther

	require.Equal(t, http.StatusOK, env.do("PATCH", "/"+rpPkgA, `{"name":"Renamed","composer_enabled":false,"git_deploy_enabled":false}`).Code)
	require.Equal(t, http.StatusOK, env.do("PATCH", "/"+rpPkgA, `{"ssh_enabled":true}`).Code, "no change: SSH is already on")
	require.Equal(t, http.StatusOK, env.do("PATCH", "/"+rpPkgA, `{"ssh_enabled":false}`).Code)

	require.Eventually(t, func() bool {
		env.rec.mu.Lock()
		defer env.rec.mu.Unlock()
		return len(env.rec.ssh) >= 1
	}, 5*time.Second, 5*time.Millisecond)
	time.Sleep(50 * time.Millisecond) // a fan-out the first two updates must not have started would show here
	env.rec.mu.Lock()
	defer env.rec.mu.Unlock()
	env.users.mu.Lock()
	defer env.users.mu.Unlock()
	require.Equal(t, []string{rpCustomer}, env.rec.ssh)
	require.Equal(t, 1, env.users.lists, "one fan-out: the updates without an SSH change started none")
}

// 21. The 21st package is refused.
func TestResellerPackageTwentyFirstCreateIsRefused(t *testing.T) {
	env := newRPEnv(t)
	for i := 2; i <= 20; i++ { // A already owns one
		w := env.do("POST", "", fmt.Sprintf(`{"base_package_id":"%s","name":"p%d"}`, rpBase, i))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	w := env.do("POST", "", `{"base_package_id":"`+rpBase+`","name":"p21"}`)
	require.Equal(t, http.StatusConflict, w.Code)
	require.JSONEq(t, `{"error":"package_limit"}`, w.Body.String())
	require.Len(t, env.audit.rows, 19)
}

// 20. The overview's allowed packages carry every ceiling the create form needs.
func TestResellerOverviewAllowedPackagesCarryTheEditableFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	name := "zipora"
	users := resellerUsersTestFake{users: map[string]*models.User{rpResellerA: {ID: rpResellerA, Username: &name, IsReseller: true}}}
	core := &resellerCoreTestFake{packages: []string{rpBase}, users: users.users}
	pkgs := resellerPackagesTestFake{packages: map[string]*models.HostingPackage{rpBase: newRPStore().admin[rpBase]}}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: rpResellerA, IsReseller: true})
		c.Next()
	})
	RegisterResellerCustomerRoutes(r.Group("/api/v1"), ResellerCustomerHandlerConfig{
		Users: UserHandlerConfig{Repo: users, Resellers: core, Packages: pkgs}, Reads: resellerOverviewReads{},
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/reseller/overview", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	allowed := rpJSON(t, w)["allowed_packages"].([]any)
	require.Len(t, allowed, 1)
	got := allowed[0].(map[string]any)
	require.Equal(t, []string{"bandwidth_quota_mb", "composer_enabled", "disk_quota_mb", "git_deploy_enabled", "id",
		"max_background_workers", "max_database_users", "max_databases", "max_domains", "max_email_accounts", "max_ftp_accounts", "name", "ssh_enabled"}, rpKeys(got))
	require.EqualValues(t, 10, got["max_domains"])
	require.EqualValues(t, 10, got["max_email_accounts"])
	require.EqualValues(t, 10, got["max_databases"])
	require.EqualValues(t, 10, got["max_database_users"])
	require.EqualValues(t, 5, got["max_ftp_accounts"])
	require.Equal(t, true, got["ssh_enabled"])
	require.Equal(t, true, got["git_deploy_enabled"])
	require.Equal(t, true, got["composer_enabled"])
}

type resellerOverviewReads struct {
	repository.ResellerReadRepository
}

func (resellerOverviewReads) Allocated(context.Context, string) (models.ResellerAllocation, error) {
	return models.ResellerAllocation{}, nil
}

// 3b. The admin's reseller state lists that reseller's own packages and no
// other reseller's; without the store, and for a plain account, it is [].
func TestAdminResellerStateListsTheResellersOwnPackagesOnly(t *testing.T) {
	nameA, nameB, plain := "zipora", "other", "solo"
	users := resellerUsersTestFake{users: map[string]*models.User{
		rpResellerA: {ID: rpResellerA, Username: &nameA, IsReseller: true},
		rpResellerB: {ID: rpResellerB, Username: &nameB, IsReseller: true},
		rpTenant:    {ID: rpTenant, Username: &plain},
	}}
	store := newRPStore()
	store.customers[rpPkgA] = 2
	cfg := AdminResellerHandlerConfig{Users: users, Resellers: &resellerCoreTestFake{users: users.users},
		Reads: resellerOverviewReadsWithCustomers{}, Packages: resellerPackagesTestFake{}, ResellerPackages: store}
	state := func(cfg AdminResellerHandlerConfig, id string) map[string]any {
		s, err := (&adminResellerHandler{cfg: cfg}).state(context.Background(), users.users[id])
		require.NoError(t, err)
		raw, err := json.Marshal(s)
		require.NoError(t, err)
		var out map[string]any
		require.NoError(t, json.Unmarshal(raw, &out))
		return out
	}
	own := state(cfg, rpResellerA)["own_packages"].([]any)
	require.Len(t, own, 1)
	row := own[0].(map[string]any)
	require.Equal(t, rpDTOKeys, rpKeys(row), "the same DTO the reseller routes return")
	require.Equal(t, rpPkgA, row["id"])
	require.Equal(t, "Tier 1", row["base_package_name"])
	require.EqualValues(t, 2, row["customers"])

	require.Equal(t, rpPkgB, state(cfg, rpResellerB)["own_packages"].([]any)[0].(map[string]any)["id"])
	require.Equal(t, []any{}, state(cfg, rpTenant)["own_packages"], "an empty list, never null")
	cfg.ResellerPackages = nil
	require.Equal(t, []any{}, state(cfg, rpResellerA)["own_packages"])
}

type resellerOverviewReadsWithCustomers struct{ resellerOverviewReads }

func (resellerOverviewReadsWithCustomers) ListCustomers(context.Context, string) ([]models.ResellerCustomer, error) {
	return []models.ResellerCustomer{}, nil
}
