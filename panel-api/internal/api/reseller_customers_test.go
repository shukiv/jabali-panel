package api

import (
	"bytes"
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
func (f *resellerCreateRouteUsers) Update(_ context.Context, u *models.User) error {
	f.users[u.ID] = u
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

func TestResellerCustomerCreateValidatesPasswordAndNameRunes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, password, first, last, want string
	}{
		{name: "short password", password: "short", want: "invalid_password"},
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
