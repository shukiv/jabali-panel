package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

const (
	rowWritesResellerID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	rowWritesCustomerID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	rowWritesPackageID  = "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	rowWritesOtherPkgID = "01ARZ3NDEKTSV4RRFFQ69G5FAY"
)

type rowWritesFixture struct {
	users    *resellerCreateRouteUsers
	core     *resellerCreateRouteCore
	customer *models.User
	mock     *agent.MockClient
	kratos   *atomic.Int32
}

func newRowWritesFixture(t *testing.T, customer *models.User) *rowWritesFixture {
	t.Helper()
	name := "reseller"
	parent := rowWritesResellerID
	customer.ID, customer.ParentUserID = rowWritesCustomerID, &parent
	users := &resellerCreateRouteUsers{resellerUsersTestFake: resellerUsersTestFake{users: map[string]*models.User{
		rowWritesResellerID: {ID: rowWritesResellerID, Username: &name, IsReseller: true},
		customer.ID:         customer,
	}}}
	core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{users: users.users, packages: []string{rowWritesPackageID, rowWritesOtherPkgID}}}
	var hits atomic.Int32
	kratos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(kratos.Close)
	return &rowWritesFixture{users: users, core: core, customer: customer, kratos: &hits,
		mock: agent.NewMockClient().On("user.password", map[string]any{}).On("user.suspend", map[string]any{})}
}

func (f *rowWritesFixture) cfg(t *testing.T, kratosURL string) UserHandlerConfig {
	pkgs := resellerPackagesTestFake{packages: map[string]*models.HostingPackage{
		rowWritesPackageID:  {ID: rowWritesPackageID, Name: "Small"},
		rowWritesOtherPkgID: {ID: rowWritesOtherPkgID, Name: "Large"},
	}}
	return UserHandlerConfig{Repo: f.users, Resellers: f.core, Packages: pkgs, BcryptCost: 4, Agent: f.mock,
		KratosClient: kratosclient.NewClient(kratosURL, kratosURL)}
}

func (f *rowWritesFixture) route(t *testing.T, claims auth.AccessClaims, withReseller bool) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	kratos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.kratos.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(kratos.Close)
	r := gin.New()
	r.Use(func(c *gin.Context) { ginctx.SetClaims(c, &claims); c.Next() })
	cfg := f.cfg(t, kratos.URL)
	if withReseller {
		RegisterResellerCustomerRoutes(r.Group("/api/v1"), ResellerCustomerHandlerConfig{Users: cfg, Reads: resellerReadsTestFake{}})
	} else {
		RegisterUserRoutes(r.Group("/api/v1"), cfg)
	}
	return r
}

func rowWritesDo(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// A reseller cannot change, reset or re-plan an account the server
// administrator suspended; an account the reseller suspended stays editable.
func TestResellerRoutesOnAdminSuspendedCustomer(t *testing.T) {
	name, kid, uid := "alice", "kratos-id", uint32(1010)
	reqs := []struct {
		name, method, path, body string
	}{
		{"update", http.MethodPatch, "", `{"name_first":"New"}`},
		{"package", http.MethodPut, "/package", `{"package_id":"` + rowWritesOtherPkgID + `"}`},
		{"2fa reset", http.MethodPost, "/2fa/reset", ``},
	}
	for _, rq := range reqs {
		t.Run(rq.name+"/admin suspended", func(t *testing.T) {
			pkg := rowWritesPackageID
			f := newRowWritesFixture(t, &models.User{Username: &name, KratosIdentityID: &kid, LinuxUID: &uid, PackageID: &pkg, Suspended: true})
			r := f.route(t, auth.AccessClaims{UserID: rowWritesResellerID, IsReseller: true}, true)
			rec := rowWritesDo(r, rq.method, "/api/v1/reseller/customers/"+rowWritesCustomerID+rq.path, rq.body)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"error":"suspended_by_admin"`) {
				t.Fatalf("status=%d body=%s, want 409 suspended_by_admin", rec.Code, rec.Body.String())
			}
			if f.users.updates != 0 || f.customer.NameFirst != "" || *f.customer.PackageID != rowWritesPackageID {
				t.Fatalf("a refused request wrote: updates=%d name=%q package=%v", f.users.updates, f.customer.NameFirst, f.customer.PackageID)
			}
			if n := len(f.mock.Calls()); n != 0 || f.kratos.Load() != 0 {
				t.Fatalf("agent calls=%d kratos calls=%d, want none", n, f.kratos.Load())
			}
		})
	}
	t.Run("update/reseller suspended", func(t *testing.T) {
		f := newRowWritesFixture(t, &models.User{Username: &name, KratosIdentityID: &kid, LinuxUID: &uid, Suspended: true, SuspendedByReseller: true})
		r := f.route(t, auth.AccessClaims{UserID: rowWritesResellerID, IsReseller: true}, true)
		rec := rowWritesDo(r, http.MethodPatch, "/api/v1/reseller/customers/"+rowWritesCustomerID, `{"name_first":"New"}`)
		if rec.Code != http.StatusOK || f.customer.NameFirst != "New" {
			t.Fatalf("status=%d body=%s name=%q, want 200 and the name written", rec.Code, rec.Body.String(), f.customer.NameFirst)
		}
	})
	t.Run("package/reseller suspended", func(t *testing.T) {
		f := newRowWritesFixture(t, &models.User{Username: &name, KratosIdentityID: &kid, LinuxUID: &uid, Suspended: true, SuspendedByReseller: true})
		r := f.route(t, auth.AccessClaims{UserID: rowWritesResellerID, IsReseller: true}, true)
		rec := rowWritesDo(r, http.MethodPut, "/api/v1/reseller/customers/"+rowWritesCustomerID+"/package", `{"package_id":"`+rowWritesOtherPkgID+`"}`)
		if rec.Code != http.StatusOK || f.customer.PackageID == nil || *f.customer.PackageID != rowWritesOtherPkgID {
			t.Fatalf("status=%d body=%s package=%v, want 200 and the package set", rec.Code, rec.Body.String(), f.customer.PackageID)
		}
	})
}

// An admin edit of a reseller customer that also names the package writes the
// profile fields; a refused package writes nothing at all.
func TestAdminPatchOfResellerCustomerWithPackage(t *testing.T) {
	name, kid, uid := "alice", "kratos-id", uint32(1010)
	admin := auth.AccessClaims{UserID: "admin-1", IsAdmin: true}
	t.Run("unchanged package and a new name", func(t *testing.T) {
		pkg := rowWritesPackageID
		f := newRowWritesFixture(t, &models.User{Username: &name, KratosIdentityID: &kid, LinuxUID: &uid, PackageID: &pkg})
		r := f.route(t, admin, false)
		rec := rowWritesDo(r, http.MethodPatch, "/api/v1/users/"+rowWritesCustomerID, `{"package_id":"`+rowWritesPackageID+`","name_first":"New"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if f.users.updates == 0 || f.users.users[rowWritesCustomerID].NameFirst != "New" {
			t.Fatalf("the edited name was not persisted: updates=%d", f.users.updates)
		}
	})
	t.Run("refused package and a new name", func(t *testing.T) {
		pkg := rowWritesPackageID
		f := newRowWritesFixture(t, &models.User{Username: &name, KratosIdentityID: &kid, LinuxUID: &uid, PackageID: &pkg})
		r := f.route(t, admin, false)
		rec := rowWritesDo(r, http.MethodPatch, "/api/v1/users/"+rowWritesCustomerID, `{"package_id":"01ARZ3NDEKTSV4RRFFQ69G5FAZ","name_first":"New"}`)
		if rec.Code < 400 || rec.Code >= 500 {
			t.Fatalf("status=%d body=%s, want a 4xx refusal", rec.Code, rec.Body.String())
		}
		if f.users.updates != 0 {
			t.Fatalf("a refused request wrote the row: updates=%d", f.users.updates)
		}
	})
}

// A reseller cannot create an account under an address another account holds.
func TestResellerCustomerCreateRefusesATakenEmail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	core := &resellerCreateRouteCore{resellerCoreTestFake: &resellerCoreTestFake{}}
	mock := &resellerCreateRouteAgent{}
	r, users, packageID := resellerCreateRoute(t, core, mock)
	other := "bob"
	users.users["01ARZ3NDEKTSV4RRFFQ69G5FB1"] = &models.User{ID: "01ARZ3NDEKTSV4RRFFQ69G5FB1", Email: "taken@example.test", Username: &other}
	rec := rowWritesDo(r, http.MethodPost, "/api/v1/reseller/customers", `{"email":"taken@example.test","username":"alice","password":"valid-password","package_id":"`+packageID+`"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"error":"email_taken"`) {
		t.Fatalf("status=%d body=%s, want 409 email_taken", rec.Code, rec.Body.String())
	}
	if core.created != nil || users.created != nil || len(mock.calls) != 0 {
		t.Fatalf("a refused create wrote: row=%v agent calls=%v", core.created, mock.calls)
	}
}
