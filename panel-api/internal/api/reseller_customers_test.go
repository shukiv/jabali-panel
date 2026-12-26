package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type resellerCreateRouteUsers struct {
	resellerUsersTestFake
	created       *models.User
	findByIDCalls int
	updates       int
}

func (f *resellerCreateRouteUsers) FindAllByEmail(_ context.Context, email string, limit int) ([]models.User, error) {
	var out []models.User
	for _, u := range f.users {
		if u.Email == email {
			out = append(out, *u)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *resellerCreateRouteUsers) FindByID(ctx context.Context, id string) (*models.User, error) {
	f.findByIDCalls++
	return f.resellerUsersTestFake.FindByID(ctx, id)
}

func (f *resellerCreateRouteUsers) Create(_ context.Context, u *models.User) error {
	f.created = u
	f.users[u.ID] = u
	return nil
}
func (f *resellerCreateRouteUsers) Delete(_ context.Context, id string) error {
	delete(f.users, id)
	return nil
}
func (f *resellerCreateRouteUsers) Update(_ context.Context, u *models.User) error {
	f.updates++
	f.users[u.ID] = u
	return nil
}
func (f *resellerCreateRouteUsers) SetPasswordHash(_ context.Context, id, hash string) error {
	f.users[id].PasswordHash = hash
	return nil
}
func (f *resellerCreateRouteUsers) SetLinuxUID(_ context.Context, id string, uid *uint32) error {
	f.users[id].LinuxUID = uid
	return nil
}
func (f *resellerCreateRouteUsers) SetPackageID(_ context.Context, id string, packageID *string) error {
	f.users[id].PackageID = packageID
	return nil
}
func (f *resellerCreateRouteUsers) SetSuspended(_ context.Context, id string, suspended bool, _ string) error {
	u := f.users[id]
	u.Suspended = suspended
	if suspended {
		u.SuspendedByReseller = false
	} else {
		u.SuspendedByReseller = false
		u.SuspendedWithReseller = false
	}
	return nil
}

type resellerCreateRouteCore struct {
	*resellerCoreTestFake
	createErr error
	created   *models.User
}

func (f *resellerCreateRouteCore) CreateCustomer(_ context.Context, resellerID string, u *models.User) error {
	if f.createErr != nil {
		return f.createErr
	}
	u.ParentUserID = &resellerID
	f.created = u
	f.users[u.ID] = u
	return nil
}
func (f *resellerCreateRouteCore) IsCustomerOf(_ context.Context, resellerID, customerID string) (bool, error) {
	u := f.users[customerID]
	return u != nil && u.ParentUserID != nil && *u.ParentUserID == resellerID && !u.IsAdmin && !u.IsReseller, nil
}
func (f *resellerCreateRouteCore) SetCustomerSuspendedByReseller(_ context.Context, userID string, suspended bool) error {
	u := f.users[userID]
	if u == nil {
		return repository.ErrNotFound
	}
	u.SuspendedByReseller = suspended
	return nil
}
func (f *resellerCreateRouteCore) AttachCustomer(_ context.Context, resellerID, userID string) error {
	u := f.users[userID]
	if u == nil {
		return repository.ErrNotFound
	}
	u.ParentUserID = &resellerID
	return nil
}
func (f *resellerCreateRouteCore) SetCustomerPackage(_ context.Context, userID string, packageID *string) error {
	u := f.users[userID]
	if u == nil || u.ParentUserID == nil {
		return repository.ErrNotFound
	}
	u.PackageID = packageID
	return nil
}

type resellerAttachedReadsFake struct{ users map[string]*models.User }

func (f resellerAttachedReadsFake) Allocated(context.Context, string) (models.ResellerAllocation, error) {
	return models.ResellerAllocation{}, nil
}
func (f resellerAttachedReadsFake) ListCustomers(context.Context, string) ([]models.ResellerCustomer, error) {
	return nil, nil
}
func (f resellerAttachedReadsFake) ListCustomersPage(_ context.Context, resellerID, _ string, offset, limit int) ([]models.User, int64, error) {
	rows := make([]models.User, 0)
	for _, user := range f.users {
		if user.ParentUserID != nil && *user.ParentUserID == resellerID && !user.IsAdmin && !user.IsReseller {
			rows = append(rows, *user)
		}
	}
	total := int64(len(rows))
	if offset >= len(rows) {
		return []models.User{}, total, nil
	}
	rows = rows[offset:]
	if limit < len(rows) {
		rows = rows[:limit]
	}
	return rows, total, nil
}

type resellerCreateRouteAgent struct {
	mu    sync.Mutex
	calls []string
}

type resellerGrantFake struct {
	created *models.ImpersonationGrant
	active  map[string]*models.ImpersonationGrant
	ended   []string
	finds   int
}

type resellerAuditFake struct {
	repository.AuditEventRepository
	rows []*models.AuditEvent
}

func (f *resellerAuditFake) Create(_ context.Context, e *models.AuditEvent) error {
	f.rows = append(f.rows, e)
	return nil
}

func (f *resellerGrantFake) Create(_ context.Context, g *models.ImpersonationGrant) error {
	f.created = g
	if f.active == nil {
		f.active = map[string]*models.ImpersonationGrant{}
	}
	f.active[g.ID] = g
	return nil
}
func (f *resellerGrantFake) FindActive(_ context.Context, id string, now time.Time) (*models.ImpersonationGrant, error) {
	f.finds++
	if g := f.active[id]; g != nil && g.EndedAt == nil && (g.ExpiresAt.IsZero() || g.ExpiresAt.After(now)) {
		return g, nil
	}
	return nil, repository.ErrNotFound
}
func (f *resellerGrantFake) End(_ context.Context, id string, ended time.Time) error {
	f.ended = append(f.ended, id)
	if g := f.active[id]; g != nil {
		g.EndedAt = &ended
	}
	return nil
}
func (*resellerGrantFake) ListActiveByAdmin(context.Context, string, time.Time) ([]models.ImpersonationGrant, error) {
	return nil, nil
}
func (*resellerGrantFake) ReapExpired(context.Context, time.Time) (int64, error) { return 0, nil }
func (*resellerGrantFake) ListAllActive(context.Context, time.Time) ([]models.ImpersonationGrant, error) {
	return nil, nil
}

func resellerImpersonationRoute(t *testing.T, customer *models.User, claims auth.AccessClaims, grants *resellerGrantFake, auditEvents ...repository.AuditEventRepository) *gin.Engine {
	return resellerImpersonationRouteWithSuspension(t, customer, claims, grants, false, auditEvents...)
}

func resellerImpersonationRouteWithSuspension(t *testing.T, customer *models.User, claims auth.AccessClaims, grants *resellerGrantFake, resellerSuspended bool, auditEvents ...repository.AuditEventRepository) *gin.Engine {
	r, _ := resellerImpersonationRouteWithSuspensionAndUsers(t, customer, claims, grants, resellerSuspended, auditEvents...)
	return r
}

func resellerImpersonationRouteWithSuspensionAndUsers(t *testing.T, customer *models.User, claims auth.AccessClaims, grants *resellerGrantFake, resellerSuspended bool, auditEvents ...repository.AuditEventRepository) (*gin.Engine, *resellerCreateRouteUsers) {
	t.Helper()
	const resellerID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	resellerName := "reseller"
	if claims.UserID == "" {
		claims.UserID = resellerID
	}
	claims.IsReseller = true
	users := &resellerCreateRouteUsers{resellerUsersTestFake: resellerUsersTestFake{users: map[string]*models.User{
		resellerID:  {ID: resellerID, Username: &resellerName, IsReseller: true, Suspended: resellerSuspended},
		customer.ID: customer,
	}}}
	parent := resellerID
	customer.ParentUserID = &parent
	core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{users: users.users}}
	r := gin.New()
	r.Use(func(c *gin.Context) { ginctx.SetClaims(c, &claims); c.Next() })
	userCfg := UserHandlerConfig{Repo: users, Resellers: core, Packages: resellerPackagesTestFake{}}
	if len(auditEvents) > 0 {
		userCfg.AuditEvents = auditEvents[0]
	}
	RegisterResellerCustomerRoutes(r.Group("/api/v1"), ResellerCustomerHandlerConfig{
		Users: userCfg,
		Reads: resellerReadsTestFake{}, Grants: grants,
	})
	return r, users
}

func (a *resellerCreateRouteAgent) Call(_ context.Context, method string, _ any) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, method)
	return json.RawMessage(`{}`), nil
}

func (a *resellerCreateRouteAgent) called(want string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, method := range a.calls {
		if method == want {
			return true
		}
	}
	return false
}

func resellerCreateRoute(t *testing.T, core *resellerCreateRouteCore, agent *resellerCreateRouteAgent) (*gin.Engine, *resellerCreateRouteUsers, string) {
	t.Helper()
	const resellerID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	const packageID = "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	resellerName := "reseller"
	users := &resellerCreateRouteUsers{resellerUsersTestFake: resellerUsersTestFake{users: map[string]*models.User{resellerID: {ID: resellerID, Username: &resellerName, IsReseller: true}}}}
	core.users = users.users
	packages := resellerPackagesTestFake{packages: map[string]*models.HostingPackage{packageID: {ID: packageID, Name: "Small"}}}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: resellerID, IsReseller: true})
		c.Next()
	})
	RegisterResellerCustomerRoutes(r.Group("/api/v1"), ResellerCustomerHandlerConfig{
		Users: UserHandlerConfig{Repo: users, Resellers: core, Packages: packages, BcryptCost: 4, Agent: agent},
		Reads: resellerReadsTestFake{},
	})
	return r, users, packageID
}

func TestResellerCustomerCreateWritesParentAndProvisions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{}}
	agent := &resellerCreateRouteAgent{}
	r, users, packageID := resellerCreateRoute(t, core, agent)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers", strings.NewReader(`{"email":"alice@example.test","username":"alice","password":"valid-password","package_id":"`+packageID+`","is_admin":true,"parent_user_id":"01ARZ3NDEKTSV4RRFFQ69G5FAW"}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if core.created == nil || core.created.IsAdmin || core.created.ParentUserID == nil || *core.created.ParentUserID != "01ARZ3NDEKTSV4RRFFQ69G5FAV" {
		t.Fatalf("created row must be a non-admin child of the caller: %+v", core.created)
	}
	if users.created != nil {
		t.Fatal("reseller create must use CreateCustomer instead of Users.Create")
	}
	if !agent.called("user.create") {
		t.Fatal("normal OS provisioning was not called")
	}
}

func TestResellerLoginAsOwnActiveCustomerCreatesGrant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	username := "alice"
	customer := &models.User{ID: customerID, Username: &username, Email: "alice@example.test"}
	grants := &resellerGrantFake{}
	r := resellerImpersonationRoute(t, customer, auth.AccessClaims{}, grants)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/login-as", nil))
	if rec.Code != http.StatusCreated || grants.created == nil || grants.created.AdminUserID != "01ARZ3NDEKTSV4RRFFQ69G5FAV" || grants.created.TargetUserID != customerID {
		t.Fatalf("status=%d body=%s grant=%+v", rec.Code, rec.Body.String(), grants.created)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "target_user_id", "target_email", "target_username", "expires_at"} {
		if _, ok := body[key]; !ok {
			t.Errorf("response missing %q: %s", key, rec.Body.String())
		}
	}
}

func TestResellerLoginAsAndEndWriteResellerAuditEvents(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	username := "alice"
	grants := &resellerGrantFake{}
	auditEvents := &resellerAuditFake{}
	r := resellerImpersonationRoute(t, &models.User{ID: customerID, Username: &username}, auth.AccessClaims{}, grants, auditEvents)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/login-as", nil))
	if rec.Code != http.StatusCreated || len(auditEvents.rows) != 1 {
		t.Fatalf("login-as status=%d audit=%+v", rec.Code, auditEvents.rows)
	}
	started := auditEvents.rows[0]
	if started.Action != "reseller.customer.login_as" || started.ActorKind != models.AuditActorReseller || started.ActorUserID == nil || *started.ActorUserID != "01ARZ3NDEKTSV4RRFFQ69G5FAV" || started.SubjectUserID == nil || *started.SubjectUserID != customerID {
		t.Fatalf("unexpected start audit row: %+v", started)
	}
	const otherGrantID = "01ARZ3NDEKTSV4RRFFQ69G5FAY"
	grants.active[otherGrantID] = &models.ImpersonationGrant{ID: otherGrantID, AdminUserID: "reseller2", TargetUserID: customerID}
	for _, id := range []string{otherGrantID, "01ARZ3NDEKTSV4RRFFQ69G5FAZ"} {
		rec = httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/reseller/impersonation/"+id, nil))
		if rec.Code != http.StatusNoContent || len(auditEvents.rows) != 1 {
			t.Fatalf("non-owned/absent grant %q: status=%d audit=%d", id, rec.Code, len(auditEvents.rows))
		}
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/reseller/impersonation/"+grants.created.ID, nil))
	if rec.Code != http.StatusNoContent || len(auditEvents.rows) != 2 {
		t.Fatalf("end status=%d audit=%+v", rec.Code, auditEvents.rows)
	}
	ended := auditEvents.rows[1]
	if ended.Action != "reseller.customer.login_as_end" || ended.ActorKind != models.AuditActorReseller || ended.ActorUserID == nil || *ended.ActorUserID != "01ARZ3NDEKTSV4RRFFQ69G5FAV" || ended.SubjectUserID == nil || *ended.SubjectUserID != customerID {
		t.Fatalf("unexpected end audit row: %+v", ended)
	}
	var meta map[string]string
	if err := json.Unmarshal(ended.Meta, &meta); err != nil {
		t.Fatal(err)
	}
	if meta["reseller_username"] != "reseller" || meta["customer_username"] != username {
		t.Fatalf("end audit usernames are missing: %v", meta)
	}
	const missingGrantID = "01ARZ3NDEKTSV4RRFFQ69G5FBB"
	const missingTargetID = "01ARZ3NDEKTSV4RRFFQ69G5FBC"
	grants.active[missingGrantID] = &models.ImpersonationGrant{ID: missingGrantID, AdminUserID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", TargetUserID: missingTargetID}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/reseller/impersonation/"+missingGrantID, nil))
	if rec.Code != http.StatusNoContent || len(grants.ended) != 2 || grants.ended[1] != missingGrantID || len(auditEvents.rows) != 3 {
		t.Fatalf("missing target end status=%d ended=%v audits=%d", rec.Code, grants.ended, len(auditEvents.rows))
	}
	if got := auditEvents.rows[2].SubjectUserID; got == nil || *got != missingTargetID {
		t.Fatalf("missing target audit subject=%v, want %s", got, missingTargetID)
	}
}

func TestResellerLoginAsHidesForeignAndMissingCustomers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	customer := &models.User{ID: customerID}
	r := resellerImpersonationRoute(t, customer, auth.AccessClaims{}, &resellerGrantFake{})
	call := func(id string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+id+"/login-as", nil))
		return rec
	}
	foreign := call("01ARZ3NDEKTSV4RRFFQ69G5FAX")
	missing := call("01ARZ3NDEKTSV4RRFFQ69G5FAY")
	if foreign.Code != http.StatusNotFound || missing.Code != foreign.Code || foreign.Body.String() != missing.Body.String() || !strings.Contains(foreign.Body.String(), `"error":"not_found"`) {
		t.Fatalf("foreign=%d %q missing=%d %q", foreign.Code, foreign.Body.String(), missing.Code, missing.Body.String())
	}
}

func TestResellerLoginAsHidesAdminAndResellerTargets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, target := range []*models.User{
		{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAW", IsAdmin: true},
		{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", IsReseller: true},
	} {
		grants := &resellerGrantFake{}
		r := resellerImpersonationRoute(t, target, auth.AccessClaims{}, grants)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+target.ID+"/login-as", nil))
		if rec.Code != http.StatusNotFound || grants.created != nil {
			t.Errorf("target admin=%v reseller=%v: status=%d body=%s", target.IsAdmin, target.IsReseller, rec.Code, rec.Body.String())
		}
	}
}

func TestResellerLoginAsRejectsSuspendedCustomerAndActAsClaims(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	grants := &resellerGrantFake{}
	r := resellerImpersonationRoute(t, &models.User{ID: customerID, Suspended: true}, auth.AccessClaims{}, grants)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/login-as", nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"error":"customer_suspended"`) || grants.created != nil {
		t.Fatalf("status=%d body=%s grant=%+v", rec.Code, rec.Body.String(), grants.created)
	}
	acting := auth.AccessClaims{UserID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", ImpersonatedBy: "admin1"}
	r = resellerImpersonationRoute(t, &models.User{ID: customerID}, acting, grants)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/login-as", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("acting session status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestResellerLoginAsRejectsSuspendedReseller(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	r := resellerImpersonationRouteWithSuspension(t, &models.User{ID: customerID}, auth.AccessClaims{}, &resellerGrantFake{}, true)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/login-as", nil))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"error":"reseller_suspended"`) {
		t.Fatalf("owned customer status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestResellerEndImpersonationIsPrivateAndIdempotent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	const ownGrantID = "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	const otherGrantID = "01ARZ3NDEKTSV4RRFFQ69G5FAY"
	const expiredGrantID = "01ARZ3NDEKTSV4RRFFQ69G5FAZ"
	grants := &resellerGrantFake{active: map[string]*models.ImpersonationGrant{
		ownGrantID:     {ID: ownGrantID, AdminUserID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", TargetUserID: customerID},
		otherGrantID:   {ID: otherGrantID, AdminUserID: "reseller2", TargetUserID: customerID},
		expiredGrantID: {ID: expiredGrantID, AdminUserID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", TargetUserID: customerID, ExpiresAt: time.Now().Add(-time.Minute)},
	}}
	r, users := resellerImpersonationRouteWithSuspensionAndUsers(t, &models.User{ID: customerID}, auth.AccessClaims{}, grants, false)
	call := func(id string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/reseller/impersonation/"+id, nil))
		return rec
	}
	findsBeforeMalformed := grants.finds
	lookupsBeforeMalformed := users.findByIDCalls
	if got := call("bad-id"); got.Code != http.StatusNoContent || grants.finds != findsBeforeMalformed || users.findByIDCalls != lookupsBeforeMalformed {
		t.Fatalf("malformed grant id status=%d grant lookups=%d user lookups=%d", got.Code, grants.finds-findsBeforeMalformed, users.findByIDCalls-lookupsBeforeMalformed)
	}
	if got := call(ownGrantID); got.Code != http.StatusNoContent || len(grants.ended) != 1 || grants.ended[0] != ownGrantID {
		t.Fatalf("own end status=%d ended=%v", got.Code, grants.ended)
	}
	if got := call(otherGrantID); got.Code != http.StatusNoContent || len(grants.ended) != 1 {
		t.Fatalf("other end status=%d ended=%v", got.Code, grants.ended)
	}
	if got := call(expiredGrantID); got.Code != http.StatusNoContent || len(grants.ended) != 1 {
		t.Fatalf("expired end status=%d ended=%v", got.Code, grants.ended)
	}
	if got := call("01ARZ3NDEKTSV4RRFFQ69G5FBA"); got.Code != http.StatusNoContent || len(grants.ended) != 1 {
		t.Fatalf("unknown end status=%d ended=%v", got.Code, grants.ended)
	}
}

func TestResellerCustomerCreateValidatesPasswordAndNameRunes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, password, first, last, want string
	}{
		{name: "short password", password: "short", want: "invalid_password"},
		{name: "password with LF", password: "Passw0rd-long-12\nsecond", want: "invalid_password"}, // gitleaks:allow (test data, not a secret)
		{name: "password with CR", password: "Passw0rd-long-12\rsecond", want: "invalid_password"}, // gitleaks:allow (test data, not a secret)
		{name: "password with NUL", password: "Passw0rd-long-12\x00second", want: "invalid_password"},
		{name: "long first name", password: "valid-password", first: strings.Repeat("é", 101), want: "invalid_name"},
		{name: "long last name", password: "valid-password", last: strings.Repeat("é", 101), want: "invalid_name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{}}
			r, _, packageID := resellerCreateRoute(t, core, &resellerCreateRouteAgent{})
			body, err := json.Marshal(map[string]string{"email": "alice@example.test", "username": "alice", "password": tc.password, "name_first": tc.first, "name_last": tc.last, "package_id": packageID})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers", strings.NewReader(string(body))))
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"error":"`+tc.want+`"`) {
				t.Fatalf("status=%d body=%s, want %s", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

func TestResellerCustomerPatchValidatesNameRunes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	name := "alice"
	for _, tc := range []struct {
		field string
	}{
		{field: "name_first"},
		{field: "name_last"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			customer := &models.User{ID: customerID, Username: &name}
			r, _, _ := resellerCustomerActionRoute(t, customer, auth.AccessClaims{})
			body, err := json.Marshal(map[string]string{tc.field: strings.Repeat("é", 101)})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/v1/reseller/customers/"+customerID, strings.NewReader(string(body))))
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"error":"invalid_name"`) {
				t.Fatalf("status=%d body=%s, want invalid_name", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestResellerCustomerCreateMapsPackageAndQuotaErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, code string
		err        error
	}{
		{name: "not allowed", code: "package_not_allowed", err: repository.ErrPackageNotAllowed},
		{name: "quota", code: "reseller_quota_exceeded", err: repository.ErrQuotaDisk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{}, createErr: tc.err}
			r, _, packageID := resellerCreateRoute(t, core, &resellerCreateRouteAgent{})
			req := httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers", strings.NewReader(`{"email":"alice@example.test","username":"alice","password":"valid-password","package_id":"`+packageID+`"}`))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"error":"`+tc.code+`"`) {
				t.Fatalf("status=%d body=%s, want error %s", rec.Code, rec.Body.String(), tc.code)
			}
		})
	}
}

func resellerCustomerActionRoute(t *testing.T, customer *models.User, actor auth.AccessClaims) (*gin.Engine, *resellerCreateRouteUsers, *resellerCreateRouteCore) {
	t.Helper()
	const resellerID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	const packageID = "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	resellerName := "reseller"
	users := &resellerCreateRouteUsers{resellerUsersTestFake: resellerUsersTestFake{users: map[string]*models.User{
		resellerID:  {ID: resellerID, Username: &resellerName, IsReseller: true},
		customer.ID: customer,
	}}}
	parentID := resellerID
	customer.ParentUserID = &parentID
	core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{users: users.users}}
	packages := resellerPackagesTestFake{packages: map[string]*models.HostingPackage{packageID: {ID: packageID, Name: "Small"}}}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		claims := actor
		claims.UserID = resellerID
		claims.IsReseller = true
		ginctx.SetClaims(c, &claims)
		c.Next()
	})
	RegisterResellerCustomerRoutes(r.Group("/api/v1"), ResellerCustomerHandlerConfig{
		Users: UserHandlerConfig{Repo: users, Resellers: core, Packages: packages, BcryptCost: 4},
		Reads: resellerReadsTestFake{},
	})
	return r, users, core
}

func TestResellerSuspendOwnsOnlyItsActiveTransition(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	name := "alice"
	active := &models.User{ID: customerID, Username: &name}
	r, users, _ := resellerCustomerActionRoute(t, active, auth.AccessClaims{})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/suspend", strings.NewReader(`{"reason":"abuse"}`)))
	if rec.Code != http.StatusOK || !active.Suspended || !active.SuspendedByReseller {
		t.Fatalf("suspend status=%d body=%s customer=%+v", rec.Code, rec.Body.String(), active)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/unsuspend", nil))
	if rec.Code != http.StatusOK || active.Suspended || active.SuspendedByReseller {
		t.Fatalf("unsuspend status=%d body=%s customer=%+v", rec.Code, rec.Body.String(), active)
	}
	if users.users[customerID] != active {
		t.Fatal("customer was replaced in the fake user repository")
	}
}

func TestResellerCannotClaimOrClearAnAdminSuspension(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	name := "alice"
	adminSuspended := &models.User{ID: customerID, Username: &name, Suspended: true}
	r, _, _ := resellerCustomerActionRoute(t, adminSuspended, auth.AccessClaims{})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/suspend", nil))
	if rec.Code != http.StatusOK || adminSuspended.SuspendedByReseller {
		t.Fatalf("repeat suspend status=%d body=%s customer=%+v", rec.Code, rec.Body.String(), adminSuspended)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/unsuspend", nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"error":"suspended_by_admin"`) {
		t.Fatalf("unsuspend status=%d body=%s, want suspended_by_admin", rec.Code, rec.Body.String())
	}
}

func TestResellerDeleteRequiresRecentInteractiveAuthAndRejectsAdminSuspension(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	name := "alice"
	adminSuspended := &models.User{ID: customerID, Username: &name, Suspended: true}
	apiToken := auth.AccessClaims{Source: auth.SourceUserAPIToken}
	r, _, _ := resellerCustomerActionRoute(t, adminSuspended, apiToken)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/reseller/customers/"+customerID, nil))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"error":"stepup_unavailable"`) {
		t.Fatalf("delete without interactive step-up status=%d body=%s", rec.Code, rec.Body.String())
	}
	adminSession := auth.AccessClaims{Source: auth.SourceKratos, AuthenticatedAt: time.Now()}
	r, _, _ = resellerCustomerActionRoute(t, adminSuspended, adminSession)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/reseller/customers/"+customerID, nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"error":"suspended_by_admin"`) {
		t.Fatalf("admin-suspended delete status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func resellerCustomerDetailRoute(t *testing.T, customer *models.User) (*gin.Engine, string) {
	t.Helper()
	const resellerID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	resellerName := "reseller"
	users := &resellerCreateRouteUsers{resellerUsersTestFake: resellerUsersTestFake{users: map[string]*models.User{
		resellerID:  {ID: resellerID, Username: &resellerName, IsReseller: true},
		customer.ID: customer,
	}}}
	parentID := resellerID
	customer.ParentUserID = &parentID
	core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{users: users.users}}
	packages := resellerPackagesTestFake{}
	usageCfg := UserLimitsHandlerConfig{
		Users:          users,
		Packages:       packages,
		LimitOverrides: &ulOverrideRepo{},
		Agent:          ulFakeAgent{raw: `{"username":"detail-route-user","disk":{"used_kb":19}}`},
	}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		claims := &auth.AccessClaims{UserID: resellerID}
		if strings.HasPrefix(c.Request.URL.Path, "/api/v1/users/") {
			claims.IsAdmin = true
		} else {
			claims.IsReseller = true
		}
		ginctx.SetClaims(c, claims)
		c.Next()
	})
	v1 := r.Group("/api/v1")
	RegisterResellerCustomerRoutes(v1, ResellerCustomerHandlerConfig{
		Users: UserHandlerConfig{Repo: users, Resellers: core, Packages: packages, BcryptCost: 4},
		Reads: resellerReadsTestFake{}, Usage: &usageCfg,
	})
	RegisterUserLimitsRoutes(v1, usageCfg)
	return r, customer.ID
}

func TestResellerCustomerDetailIncludesSameUsageAsUserRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	name := "detail-route-user"
	r, id := resellerCustomerDetailRoute(t, &models.User{ID: customerID, Username: &name})
	detailRec := httptest.NewRecorder()
	r.ServeHTTP(detailRec, httptest.NewRequest(http.MethodGet, "/api/v1/reseller/customers/"+id, nil))
	if detailRec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", detailRec.Code, detailRec.Body.String())
	}
	var detail struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Usage) == 0 {
		t.Fatalf("owned customer detail has no usage object: %s", detailRec.Body.String())
	}
	usageRec := httptest.NewRecorder()
	r.ServeHTTP(usageRec, httptest.NewRequest(http.MethodGet, "/api/v1/users/"+id+"/usage", nil))
	if usageRec.Code != http.StatusOK {
		t.Fatalf("user usage status=%d body=%s", usageRec.Code, usageRec.Body.String())
	}
	if !bytes.Equal(bytes.TrimSpace(detail.Usage), bytes.TrimSpace(usageRec.Body.Bytes())) {
		t.Fatalf("nested usage differs from user usage route: nested=%s direct=%s", detail.Usage, usageRec.Body.Bytes())
	}
}

func TestResellerCustomerDetailOmitsUsageForNoLinuxAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	r, id := resellerCustomerDetailRoute(t, &models.User{ID: customerID})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/reseller/customers/"+id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	var detail map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if _, ok := detail["usage"]; ok || bytes.Contains(rec.Body.Bytes(), []byte("no_linux_account")) {
		t.Fatalf("no-linux account detail must omit usage and its error object: %s", rec.Body.String())
	}
}

func TestResellerRoutesManageImportedThenAttachedCustomer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const resellerID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	const oldPackageID = "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	const newPackageID = "01ARZ3NDEKTSV4RRFFQ69G5FAY"
	resellerName, customerName := "reseller", "imported-user"
	oldPackage := oldPackageID
	users := &resellerCreateRouteUsers{resellerUsersTestFake: resellerUsersTestFake{users: map[string]*models.User{
		resellerID: {ID: resellerID, Username: &resellerName, IsReseller: true},
		customerID: {ID: customerID, Username: &customerName, PackageID: &oldPackage}, // restore-style row: existing account/package, no parent
	}}}
	core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{users: users.users, packages: []string{oldPackageID, newPackageID}}}
	packages := resellerPackagesTestFake{packages: map[string]*models.HostingPackage{
		oldPackageID: {ID: oldPackageID, Name: "Imported"},
		newPackageID: {ID: newPackageID, Name: "Allowed"},
	}}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: resellerID, IsReseller: true})
		c.Next()
	})
	RegisterResellerCustomerRoutes(r.Group("/api/v1"), ResellerCustomerHandlerConfig{
		Users: UserHandlerConfig{Repo: users, Resellers: core, Packages: packages, BcryptCost: 4},
		Reads: resellerAttachedReadsFake{users: users.users},
	})
	// This is the admin attach operation applied to a pre-existing imported row.
	if users.users[customerID].ParentUserID != nil {
		t.Fatal("restore-style account unexpectedly has a parent before attach")
	}
	if err := core.AttachCustomer(context.Background(), resellerID, customerID); err != nil {
		t.Fatal(err)
	}

	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		var requestBody interface{ Read([]byte) (int, error) }
		if body != "" {
			requestBody = strings.NewReader(body)
		}
		r.ServeHTTP(rec, httptest.NewRequest(method, path, requestBody))
		return rec
	}
	list := call(http.MethodGet, "/api/v1/reseller/customers", "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), customerID) {
		t.Fatalf("list status=%d body=%s", list.Code, list.Body.String())
	}
	detail := call(http.MethodGet, "/api/v1/reseller/customers/"+customerID, "")
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), `"package_id":"`+oldPackageID+`"`) {
		t.Fatalf("detail status=%d body=%s", detail.Code, detail.Body.String())
	}
	changed := call(http.MethodPut, "/api/v1/reseller/customers/"+customerID+"/package", `{"package_id":"`+newPackageID+`"}`)
	if changed.Code != http.StatusOK || users.users[customerID].PackageID == nil || *users.users[customerID].PackageID != newPackageID {
		t.Fatalf("package status=%d body=%s package=%v", changed.Code, changed.Body.String(), users.users[customerID].PackageID)
	}
	suspended := call(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/suspend", "{}")
	if suspended.Code != http.StatusOK || !users.users[customerID].Suspended || !users.users[customerID].SuspendedByReseller {
		t.Fatalf("suspend status=%d body=%s user=%+v", suspended.Code, suspended.Body.String(), users.users[customerID])
	}
	unsuspended := call(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/unsuspend", "")
	if unsuspended.Code != http.StatusOK || users.users[customerID].Suspended || users.users[customerID].SuspendedByReseller {
		t.Fatalf("unsuspend status=%d body=%s user=%+v", unsuspended.Code, unsuspended.Body.String(), users.users[customerID])
	}
}

func TestResellerCustomerCreateDTOIgnoresPrivilegeFields(t *testing.T) {
	var req resellerCreateCustomerRequest
	err := json.Unmarshal([]byte(`{"email":"a@example.test","username":"alice","password":"pw","package_id":"01ARZ3NDEKTSV4RRFFQ69G5FAX","is_admin":true,"parent_user_id":"01ARZ3NDEKTSV4RRFFQ69G5FAV"}`), &req)
	if err != nil {
		t.Fatal(err)
	}
	if req.Email != "a@example.test" || req.Username == nil || *req.Username != "alice" || req.PackageID != "01ARZ3NDEKTSV4RRFFQ69G5FAX" {
		t.Fatalf("decoded create request: %+v", req)
	}
}

func TestResellerCustomerRoutesRejectSuspendedReseller(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const resellerID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	name := "reseller"
	users := resellerUsersTestFake{users: map[string]*models.User{resellerID: {ID: resellerID, Username: &name, IsReseller: true, Suspended: true}}}
	core := &resellerCoreTestFake{users: users.users}
	packages := resellerPackagesTestFake{}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: resellerID, IsReseller: true})
		c.Next()
	})
	RegisterResellerCustomerRoutes(r.Group("/api/v1"), ResellerCustomerHandlerConfig{Users: UserHandlerConfig{Repo: users, Resellers: core, Packages: packages}, Reads: resellerReadsTestFake{}})
	paths := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/reseller/overview", ""},
		{http.MethodGet, "/api/v1/reseller/customers", ""},
		{http.MethodPost, "/api/v1/reseller/customers", `{"email":"a@example.test","password":"valid-password","package_id":"01ARZ3NDEKTSV4RRFFQ69G5FAX"}`},
		{http.MethodGet, "/api/v1/reseller/customers/01ARZ3NDEKTSV4RRFFQ69G5FAX", ""},
		{http.MethodPatch, "/api/v1/reseller/customers/01ARZ3NDEKTSV4RRFFQ69G5FAX", `{"name_first":"A"}`},
		{http.MethodPut, "/api/v1/reseller/customers/01ARZ3NDEKTSV4RRFFQ69G5FAX/package", `{"package_id":"01ARZ3NDEKTSV4RRFFQ69G5FAX"}`},
		{http.MethodPost, "/api/v1/reseller/customers/01ARZ3NDEKTSV4RRFFQ69G5FAX/password/reset", ""},
		{http.MethodPost, "/api/v1/reseller/customers/01ARZ3NDEKTSV4RRFFQ69G5FAX/2fa/reset", ""},
		{http.MethodPost, "/api/v1/reseller/customers/01ARZ3NDEKTSV4RRFFQ69G5FAX/suspend", ""},
		{http.MethodPost, "/api/v1/reseller/customers/01ARZ3NDEKTSV4RRFFQ69G5FAX/unsuspend", ""},
		{http.MethodDelete, "/api/v1/reseller/customers/01ARZ3NDEKTSV4RRFFQ69G5FAX", ""},
	}
	for _, tc := range paths {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != `{"error":"reseller_suspended"}` {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
		})
	}
}

// GH #2942: a reseller cannot create a customer under an unqualified address.
func TestResellerCustomerCreateRejectsUnqualifiedEmail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{}}
	r, _, packageID := resellerCreateRoute(t, core, &resellerCreateRouteAgent{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers", strings.NewReader(`{"email":"alice@host","username":"alice","password":"valid-password","package_id":"`+packageID+`"}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"error":"invalid_email"`) {
		t.Fatalf("status=%d body=%s, want 422 invalid_email", rec.Code, rec.Body.String())
	}
	if core.created != nil {
		t.Fatal("a customer was created under an unqualified address")
	}
}

func resellerPasswordResetRoute(t *testing.T, customer *models.User, mock *agent.MockClient) *gin.Engine {
	t.Helper()
	const resellerID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	resellerName := "reseller"
	users := &resellerCreateRouteUsers{resellerUsersTestFake: resellerUsersTestFake{users: map[string]*models.User{
		resellerID:  {ID: resellerID, Username: &resellerName, IsReseller: true},
		customer.ID: customer,
	}}}
	parentID := resellerID
	customer.ParentUserID = &parentID
	core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{users: users.users}}
	kratos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(kratos.Close)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: resellerID, IsReseller: true})
		c.Next()
	})
	RegisterResellerCustomerRoutes(r.Group("/api/v1"), ResellerCustomerHandlerConfig{
		Users: UserHandlerConfig{Repo: users, Resellers: core, Packages: resellerPackagesTestFake{}, BcryptCost: 4, Agent: mock, KratosClient: kratosclient.NewClient(kratos.URL, kratos.URL)},
		Reads: resellerReadsTestFake{},
	})
	return r
}

func TestResellerPasswordResetOnSuspendedAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const customerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	cases := []struct {
		name          string
		suspended     bool
		byReseller    bool
		wantStatus    int
		wantAgentCmds []string
	}{
		{"suspended by admin", true, false, http.StatusConflict, nil},
		{"suspended by the reseller", true, true, http.StatusOK, []string{"user.password", "user.suspend"}},
		{"active", false, false, http.StatusOK, []string{"user.password"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name, kid, uid := "alice", "kratos-id", uint32(1010)
			customer := &models.User{ID: customerID, Username: &name, KratosIdentityID: &kid, LinuxUID: &uid, Suspended: tc.suspended, SuspendedByReseller: tc.byReseller}
			mock := agent.NewMockClient().On("user.password", map[string]any{}).On("user.suspend", map[string]any{})
			r := resellerPasswordResetRoute(t, customer, mock)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/reseller/customers/"+customerID+"/password/reset", nil))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d body=%s, want %d", rec.Code, rec.Body.String(), tc.wantStatus)
			}
			if tc.wantStatus == http.StatusConflict && !strings.Contains(rec.Body.String(), `"error":"suspended_by_admin"`) {
				t.Fatalf("body=%s, want suspended_by_admin", rec.Body.String())
			}
			var got []string
			for _, call := range mock.Calls() {
				got = append(got, call.Command)
			}
			if strings.Join(got, ",") != strings.Join(tc.wantAgentCmds, ",") {
				t.Fatalf("agent calls=%v, want %v", got, tc.wantAgentCmds)
			}
		})
	}
}
