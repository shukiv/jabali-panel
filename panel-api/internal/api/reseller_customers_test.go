package api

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

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type resellerCreateRouteUsers struct {
	resellerUsersTestFake
	created *models.User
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

type resellerCreateRouteAgent struct {
	mu    sync.Mutex
	calls []string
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
