package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

func TestAdminResellerMakeAndAttachRequireRecentAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ name, path, method string }{
		{"make", "/users/01ARZ3NDEKTSV4RRFFQ69G5FAV/reseller", "POST"},
		{"attach", "/users/01ARZ3NDEKTSV4RRFFQ69G5FAV/reseller/customers", "POST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(tc.method, tc.path, nil)
			ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin", IsAdmin: true, Source: auth.SourceKratos, AuthenticatedAt: time.Time{}})
			if tc.name == "make" {
				(&adminResellerHandler{}).make(c)
			} else {
				(&adminResellerHandler{}).attach(c)
			}
			if w.Code != 403 || !containsString(w.Body.String(), `"error":"stepup_required"`) {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestAdminResellerErrorMappings(t *testing.T) {
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{userops.ErrResellerIsAdmin, 422, "reseller_is_admin"},
		{userops.ErrResellerIsCustomer, 422, "reseller_is_customer"},
		{userops.ErrResellerNoUsername, 422, "reseller_no_username"},
		{userops.ErrNotReseller, 422, "not_reseller"},
		{userops.ErrResellerHasCustomers, 409, "reseller_has_customers"},
		{userops.ErrResellerPackageUnlimited, 422, "reseller_package_unlimited"},
		{repository.ErrPackageNotAllowed, 422, "package_not_allowed"},
		{repository.ErrCustomerNeedsPackage, 422, "customer_needs_package"},
		{userops.ErrResellerQuotaExceeded, 422, "reseller_quota_exceeded"},
		{repository.ErrCustomerAdmin, 422, "customer_is_admin"},
		{repository.ErrCustomerReseller, 422, "customer_is_reseller"},
		{repository.ErrCustomerSelf, 422, "customer_is_self"},
		{repository.ErrCustomerOtherParent, 422, "customer_has_other_reseller"},
		{repository.ErrResellerNotEligible, 422, "not_reseller"},
		{repository.ErrNotFound, 404, "not_found"},
		{errors.New("unexpected"), 500, "internal"},
	}
	for _, tc := range tests {
		t.Run(tc.code, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			(&adminResellerHandler{}).fail(c, tc.err)
			if w.Code != tc.status || !containsString(w.Body.String(), `"error":"`+tc.code+`"`) {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if tc.status == 500 && containsString(w.Body.String(), "detail") {
				t.Fatalf("500 leaked detail: %s", w.Body.String())
			}
		})
	}
}

func containsString(s, part string) bool { return strings.Contains(s, part) }

type resellerUsersTestFake struct {
	repository.UserRepository
	users map[string]*models.User
}

func (f resellerUsersTestFake) FindByID(_ context.Context, id string) (*models.User, error) {
	u := f.users[id]
	if u == nil {
		return nil, repository.ErrNotFound
	}
	return u, nil
}

type resellerCoreTestFake struct {
	repository.ResellerRepository
	quota    models.ResellerQuota
	packages []string
	users    map[string]*models.User
}

func (f *resellerCoreTestFake) GetQuota(context.Context, string) (models.ResellerQuota, error) {
	return f.quota, nil
}
func (f *resellerCoreTestFake) AllowedPackages(context.Context, string) ([]string, error) {
	return f.packages, nil
}
func (f *resellerCoreTestFake) SetIsReseller(_ context.Context, id string, enabled bool) error {
	f.users[id].IsReseller = enabled
	return nil
}

// UnmakeReseller clears the flag; the fake holds no packages to delete.
func (f *resellerCoreTestFake) UnmakeReseller(_ context.Context, id string) error {
	f.users[id].IsReseller = false
	return nil
}
func (f *resellerCoreTestFake) DeleteOwnedPackages(context.Context, string) error { return nil }
func (f *resellerCoreTestFake) SetQuota(_ context.Context, q models.ResellerQuota) error {
	f.quota = q
	return nil
}
func (f *resellerCoreTestFake) SetAllowedPackages(_ context.Context, _ string, ids []string) error {
	f.packages = ids
	return nil
}
func (f *resellerCoreTestFake) SetParent(_ context.Context, id string, parent *string) error {
	f.users[id].ParentUserID = parent
	return nil
}
func (f *resellerCoreTestFake) AttachCustomer(_ context.Context, resellerID, userID string) error {
	f.users[userID].ParentUserID = &resellerID
	return nil
}
func (f *resellerCoreTestFake) CountCustomers(_ context.Context, id string) (int64, error) {
	var n int64
	for _, u := range f.users {
		if u.ParentUserID != nil && *u.ParentUserID == id {
			n++
		}
	}
	return n, nil
}

type resellerPackagesTestFake struct {
	repository.PackageRepository
	packages map[string]*models.HostingPackage
}

func (f resellerPackagesTestFake) FindByID(_ context.Context, id string) (*models.HostingPackage, error) {
	p := f.packages[id]
	if p == nil {
		return nil, repository.ErrNotFound
	}
	return p, nil
}

type resellerReadsTestFake struct {
	repository.ResellerReadRepository
	allocation models.ResellerAllocation
	customers  []models.ResellerCustomer
}

type resellerAuditTestFake struct {
	repository.AuditEventRepository
	events []*models.AuditEvent
}

func (f *resellerAuditTestFake) Create(_ context.Context, e *models.AuditEvent) error {
	f.events = append(f.events, e)
	return nil
}

func (f resellerReadsTestFake) Allocated(context.Context, string) (models.ResellerAllocation, error) {
	return f.allocation, nil
}
func (f resellerReadsTestFake) ListCustomers(context.Context, string) ([]models.ResellerCustomer, error) {
	return f.customers, nil
}
func (f resellerReadsTestFake) ListCustomersPage(context.Context, string, string, int, int) ([]models.User, int64, error) {
	return nil, 0, nil
}

func TestAdminResellerStateShapes(t *testing.T) {
	username := "reseller"
	customerName := "customer"
	parentID := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	users := resellerUsersTestFake{users: map[string]*models.User{parentID: {ID: parentID, Username: &username}, "01ARZ3NDEKTSV4RRFFQ69G5FAW": {ID: "01ARZ3NDEKTSV4RRFFQ69G5FAW", Username: &customerName, ParentUserID: &parentID}, "01ARZ3NDEKTSV4RRFFQ69G5FAX": {ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", Username: &username, IsReseller: true}}}
	core := &resellerCoreTestFake{quota: models.ResellerQuota{ResellerID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", MaxAccounts: 5, MaxDiskMB: 100, MaxBandwidthMB: 200}, packages: []string{"01ARZ3NDEKTSV4RRFFQ69G5FAY"}, users: users.users}
	pkgs := resellerPackagesTestFake{packages: map[string]*models.HostingPackage{"01ARZ3NDEKTSV4RRFFQ69G5FAY": {ID: "01ARZ3NDEKTSV4RRFFQ69G5FAY", Name: "Small", DiskQuotaMB: 10, BandwidthQuotaMB: 20}}}
	reads := resellerReadsTestFake{allocation: models.ResellerAllocation{Accounts: 2, DiskMB: 20, BandwidthMB: 40}, customers: []models.ResellerCustomer{{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAW", Username: &customerName}}}
	h := &adminResellerHandler{cfg: AdminResellerHandlerConfig{Users: users, Resellers: core, Reads: reads, Packages: pkgs}}
	tests := []struct {
		name, id string
		want     string
	}{
		{"plain", "01ARZ3NDEKTSV4RRFFQ69G5FAV", `"is_reseller":false`},
		{"reseller", "01ARZ3NDEKTSV4RRFFQ69G5FAX", `"max_accounts":5`},
		{"customer", "01ARZ3NDEKTSV4RRFFQ69G5FAW", `"parent":{"id":"01ARZ3NDEKTSV4RRFFQ69G5FAV","username":"reseller"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := users.users[tc.id]
			state, err := h.state(context.Background(), u)
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			body := string(data)
			if !strings.Contains(body, tc.want) {
				t.Fatalf("state %s missing %q", body, tc.want)
			}
			if strings.Contains(body, "reseller_id") {
				t.Fatalf("response leaked internal quota key: %s", body)
			}
		})
	}
}

func TestAdminResellerRoutesAndAudit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	resellerID := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	plainID := "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	customerID := "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	packageID := "01ARZ3NDEKTSV4RRFFQ69G5FAY"
	resellerName, plainName, customerName := "reseller", "plain", "customer"
	users := resellerUsersTestFake{users: map[string]*models.User{resellerID: {ID: resellerID, Username: &resellerName, IsReseller: true}, plainID: {ID: plainID, Username: &plainName}, customerID: {ID: customerID, Username: &customerName, PackageID: &packageID}}}
	core := &resellerCoreTestFake{users: users.users}
	reads := resellerReadsTestFake{}
	packages := resellerPackagesTestFake{packages: map[string]*models.HostingPackage{packageID: {ID: packageID, Name: "Small", DiskQuotaMB: 10, BandwidthQuotaMB: 20}}}
	audit := &resellerAuditTestFake{}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin", IsAdmin: true, Source: auth.SourceKratos, AuthenticatedAt: time.Now()})
		c.Next()
	})
	RegisterAdminResellerRoutes(r.Group("/api/v1"), AdminResellerHandlerConfig{Users: users, Resellers: core, Reads: reads, Packages: packages, AuditEvents: audit})
	do := func(method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	cases := []struct {
		name, method, path, body string
		status                   int
	}{
		{"get", "GET", "/api/v1/admin/users/" + resellerID + "/reseller", "", 200},
		{"make", "POST", "/api/v1/admin/users/" + plainID + "/reseller", "", 200},
		{"unmake", "DELETE", "/api/v1/admin/users/" + plainID + "/reseller", "", 200},
		{"quota", "PUT", "/api/v1/admin/users/" + resellerID + "/reseller/quota", `{"max_accounts":5,"max_disk_mb":100,"max_bandwidth_mb":200}`, 200},
		{"packages", "PUT", "/api/v1/admin/users/" + resellerID + "/reseller/packages", `{"package_ids":["` + packageID + `"]}`, 200},
		{"attach", "POST", "/api/v1/admin/users/" + resellerID + "/reseller/customers", `{"user_id":"` + customerID + `"}`, 200},
		{"detach", "DELETE", "/api/v1/admin/users/" + resellerID + "/reseller/customers/" + customerID, "", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := do(tc.method, tc.path, tc.body); got != tc.status {
				t.Fatalf("status=%d want=%d", got, tc.status)
			}
		})
	}
	if len(audit.events) != 6 {
		t.Fatalf("audit events=%d want=6", len(audit.events))
	}
	wantActions := map[string]bool{"admin.reseller.make": true, "admin.reseller.unmake": true, "admin.reseller.quota": true, "admin.reseller.packages": true, "admin.reseller.attach": true, "admin.reseller.detach": true}
	for _, ev := range audit.events {
		if !wantActions[ev.Action] || ev.TargetType != "user" {
			t.Errorf("unexpected audit event: %+v", ev)
		}
		delete(wantActions, ev.Action)
	}
	if len(wantActions) > 0 {
		t.Fatalf("missing audit actions: %v", wantActions)
	}
	if got := do("PUT", "/api/v1/admin/users/"+resellerID+"/reseller/quota", `{"max_accounts":-1,"max_disk_mb":0,"max_bandwidth_mb":0}`); got != 422 {
		t.Fatalf("quota validation status=%d", got)
	}
	if got := do("PUT", "/api/v1/admin/users/"+resellerID+"/reseller/quota", "{"); got != 400 {
		t.Fatalf("malformed JSON status=%d", got)
	}
	if got := do("DELETE", "/api/v1/admin/users/"+resellerID+"/reseller/customers/"+customerID, " "); got != 404 {
		t.Fatalf("detached account status=%d want=404", got)
	}
}
