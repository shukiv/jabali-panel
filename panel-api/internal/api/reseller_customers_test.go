package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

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
