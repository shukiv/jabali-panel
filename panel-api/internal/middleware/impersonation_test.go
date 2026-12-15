package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type fakeGrants struct {
	grant *models.ImpersonationGrant
}

func (f *fakeGrants) Create(context.Context, *models.ImpersonationGrant) error { return nil }
func (f *fakeGrants) FindActive(_ context.Context, id string, now time.Time) (*models.ImpersonationGrant, error) {
	if f.grant != nil && f.grant.ID == id && f.grant.EndedAt == nil && f.grant.ExpiresAt.After(now) {
		return f.grant, nil
	}
	return nil, repository.ErrNotFound
}
func (f *fakeGrants) End(context.Context, string, time.Time) error { return nil }
func (f *fakeGrants) ListActiveByAdmin(context.Context, string, time.Time) ([]models.ImpersonationGrant, error) {
	return nil, nil
}
func (f *fakeGrants) ReapExpired(context.Context, time.Time) (int64, error) { return 0, nil }
func (f *fakeGrants) ListAllActive(context.Context, time.Time) ([]models.ImpersonationGrant, error) {
	return nil, nil
}

type fakeUsers struct{ users map[string]*models.User }

func (f *fakeUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if u, ok := f.users[id]; ok {
		return u, nil
	}
	return nil, repository.ErrNotFound
}

// run builds a one-route engine: a fake auth middleware sets `real`, then
// ResolveImpersonation runs, then the handler reports the EFFECTIVE claims.
func run(t *testing.T, real *auth.AccessClaims, grants *fakeGrants, users *fakeUsers, path, header string) (int, *auth.AccessClaims) {
	return runMethod(t, http.MethodGet, real, grants, users, path, header)
}

func runMethod(t *testing.T, method string, real *auth.AccessClaims, grants *fakeGrants, users *fakeUsers, path, header string) (int, *auth.AccessClaims) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if real != nil {
			ginctx.SetClaims(c, real)
		}
		c.Next()
	})
	now := func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }
	r.Use(ResolveImpersonation(grants, users, now))
	var got *auth.AccessClaims
	r.Any("/*any", func(c *gin.Context) {
		got = ginctx.Claims(c)
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(method, path, nil)
	if header != "" {
		req.Header.Set(ImpersonateHeader, header)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, got
}

func adminClaims() *auth.AccessClaims {
	return &auth.AccessClaims{UserID: "admin1", Email: "admin@x", IsAdmin: true}
}

func validGrant() *fakeGrants {
	return &fakeGrants{grant: &models.ImpersonationGrant{
		ID: "grant1", AdminUserID: "admin1", TargetUserID: "user9",
		ExpiresAt: time.Date(2026, 6, 15, 13, 0, 0, 0, time.UTC),
	}}
}

func usersWith(u ...*models.User) *fakeUsers {
	m := map[string]*models.User{}
	for _, x := range u {
		m[x.ID] = x
	}
	return &fakeUsers{users: m}
}

func TestResolveImpersonation_NoHeader_NoOverride(t *testing.T) {
	code, got := run(t, adminClaims(), validGrant(), usersWith(), "/api/v1/domains", "")
	if code != http.StatusOK || got == nil || got.UserID != "admin1" || got.ImpersonatedBy != "" {
		t.Fatalf("no header should not override: code=%d got=%+v", code, got)
	}
}

func TestResolveImpersonation_NonAdminHeader_Ignored(t *testing.T) {
	real := &auth.AccessClaims{UserID: "user9", IsAdmin: false}
	code, got := run(t, real, validGrant(), usersWith(), "/api/v1/domains", "grant1")
	if code != http.StatusOK || got.UserID != "user9" || got.ImpersonatedBy != "" {
		t.Fatalf("non-admin header must be ignored (no override, no 403): code=%d got=%+v", code, got)
	}
}

func TestResolveImpersonation_TenantIgnoresValidResellerGrant(t *testing.T) {
	real := &auth.AccessClaims{UserID: "tenant1"}
	g := validGrant()
	g.grant.AdminUserID = "reseller1"
	code, got := run(t, real, g, usersWith(&models.User{ID: "user9", ParentUserID: ptr("reseller1")}), "/api/v1/domains", "grant1")
	if code != http.StatusOK || got.UserID != "tenant1" || got.ImpersonatedBy != "" {
		t.Fatalf("tenant header should be ignored: status=%d claims=%+v", code, got)
	}
}

func TestResolveImpersonation_ValidGrant_Overrides(t *testing.T) {
	target := &models.User{ID: "user9", Email: "u9@x", IsAdmin: false, IsReseller: true}
	code, got := run(t, adminClaims(), validGrant(), usersWith(target), "/api/v1/domains", "grant1")
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	if got.UserID != "user9" || got.IsAdmin != false || got.IsReseller || got.ImpersonatedBy != "admin1" || !got.ImpersonatorIsAdmin {
		t.Fatalf("override wrong: %+v", got)
	}
}

func TestResolveImpersonation_GrantForDifferentAdmin_403(t *testing.T) {
	g := validGrant()
	g.grant.AdminUserID = "someoneelse"
	code, _ := run(t, adminClaims(), g, usersWith(&models.User{ID: "user9"}), "/api/v1/domains", "grant1")
	if code != http.StatusForbidden {
		t.Fatalf("grant owned by another admin must 403, got %d", code)
	}
}

func TestResolveImpersonation_InvalidGrant_403(t *testing.T) {
	code, _ := run(t, adminClaims(), &fakeGrants{}, usersWith(), "/api/v1/domains", "nope")
	if code != http.StatusForbidden {
		t.Fatalf("invalid/expired grant must 403, got %d", code)
	}
}

func TestResolveImpersonation_TargetIsAdmin_403(t *testing.T) {
	target := &models.User{ID: "user9", IsAdmin: true}
	code, _ := run(t, adminClaims(), validGrant(), usersWith(target), "/api/v1/domains", "grant1")
	if code != http.StatusForbidden {
		t.Fatalf("must refuse to act as an admin target, got %d", code)
	}
}

func TestResolveImpersonation_ManagementPath_NoOverride(t *testing.T) {
	target := &models.User{ID: "user9", IsAdmin: false}
	// Even with a valid grant + header, the management path stays the real admin.
	code, got := run(t, adminClaims(), validGrant(), usersWith(target), "/api/v1/admin/impersonation/grant1", "grant1")
	if code != http.StatusOK || got.UserID != "admin1" || got.ImpersonatedBy != "" {
		t.Fatalf("management path must not be overridden: code=%d got=%+v", code, got)
	}
}

func TestResolveImpersonation_ResellerOwnCustomer(t *testing.T) {
	reseller := &auth.AccessClaims{UserID: "reseller1", IsReseller: true}
	g := validGrant()
	g.grant.AdminUserID = "reseller1"
	target := &models.User{ID: "user9", ParentUserID: ptr("reseller1")}
	code, got := run(t, reseller, g, usersWith(target), "/api/v1/domains", "grant1")
	if code != http.StatusOK || got.UserID != "user9" || got.IsAdmin || got.IsReseller || got.ImpersonatedBy != "reseller1" || got.ImpersonatorIsAdmin {
		t.Fatalf("reseller override wrong: status=%d claims=%+v", code, got)
	}
}

func ptr(s string) *string { return &s }

func TestResolveImpersonation_ResellerRevalidatesGrantAndCustomer(t *testing.T) {
	reseller := &auth.AccessClaims{UserID: "reseller1", IsReseller: true}
	for _, tc := range []struct {
		name       string
		grantOwner string
		target     *models.User
		expired    bool
	}{
		{name: "detached customer", target: &models.User{ID: "user9"}},
		{name: "suspended customer", target: &models.User{ID: "user9", ParentUserID: ptr("reseller1"), Suspended: true}},
		{name: "promoted customer", target: &models.User{ID: "user9", ParentUserID: ptr("reseller1"), IsReseller: true}},
		{name: "admin target", target: &models.User{ID: "user9", ParentUserID: ptr("reseller1"), IsAdmin: true}},
		{name: "another reseller grant", grantOwner: "reseller2", target: &models.User{ID: "user9", ParentUserID: ptr("reseller1")}},
		{name: "expired grant", target: &models.User{ID: "user9", ParentUserID: ptr("reseller1")}, expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := validGrant()
			if tc.grantOwner != "" {
				g.grant.AdminUserID = tc.grantOwner
			}
			if tc.expired {
				g.grant.ExpiresAt = time.Date(2026, 6, 15, 11, 0, 0, 0, time.UTC)
			}
			code, _ := run(t, reseller, g, usersWith(tc.target), "/api/v1/domains", "grant1")
			if code != http.StatusForbidden {
				t.Fatalf("got %d, want invalid-grant 403", code)
			}
		})
	}
}

func TestResolveImpersonation_ResellerQueryFallbackAndManagementSkip(t *testing.T) {
	reseller := &auth.AccessClaims{UserID: "reseller1", IsReseller: true}
	g := validGrant()
	g.grant.AdminUserID = "reseller1"
	target := &models.User{ID: "user9", ParentUserID: ptr("reseller1")}
	code, got := run(t, reseller, g, usersWith(target), "/api/v1/domains?act_as=grant1", "")
	if code != http.StatusOK || got.UserID != "user9" || got.ImpersonatorIsAdmin {
		t.Fatalf("query act-as: status=%d claims=%+v", code, got)
	}
	code, got = runMethod(t, http.MethodDelete, reseller, g, usersWith(target), "/api/v1/reseller/impersonation/grant1", "grant1")
	if code != http.StatusOK || got.UserID != "reseller1" || got.ImpersonatedBy != "" {
		t.Fatalf("management skip: status=%d claims=%+v", code, got)
	}
}

func TestResolveImpersonation_PostQueryFallbackIgnored(t *testing.T) {
	reseller := &auth.AccessClaims{UserID: "reseller1", IsReseller: true}
	g := validGrant()
	g.grant.AdminUserID = "reseller1"
	code, got := runMethod(t, http.MethodPost, reseller, g, usersWith(&models.User{ID: "user9", ParentUserID: ptr("reseller1")}), "/api/v1/domains?act_as=grant1", "")
	if code != http.StatusOK || got.UserID != "reseller1" || got.ImpersonatedBy != "" {
		t.Fatalf("POST query fallback: status=%d claims=%+v", code, got)
	}
}

func TestResolveImpersonation_ResellerClaimsCannotBypassTenantPolicy(t *testing.T) {
	reseller := &auth.AccessClaims{UserID: "reseller1", IsReseller: true}
	g := validGrant()
	g.grant.AdminUserID = "reseller1"
	target := &models.User{ID: "user9", ParentUserID: ptr("reseller1")}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) { ginctx.SetClaims(c, reseller); c.Next() })
	r.Use(ResolveImpersonation(g, usersWith(target), func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }))
	r.GET("/", func(c *gin.Context) {
		cl := ginctx.Claims(c)
		caller := authz.FromClaims(cl)
		if authz.CanBypassTenantPHPPolicy(caller) {
			t.Error("reseller grant bypassed tenant PHP policy")
		}
		if authz.CanManageCustomers(caller) {
			t.Error("reseller grant retained customer-management authority")
		}
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/?act_as=grant1", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
}

func TestResolveImpersonation_ResellerClaimsCannotEnterResellerOrAdminRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reseller := &auth.AccessClaims{UserID: "reseller1", IsReseller: true}
	g := validGrant()
	g.grant.AdminUserID = "reseller1"
	now := func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }
	r := gin.New()
	r.Use(func(c *gin.Context) { ginctx.SetClaims(c, reseller); c.Next() })
	r.Use(ResolveImpersonation(g, usersWith(&models.User{ID: "user9", ParentUserID: ptr("reseller1")}), now))
	r.GET("/api/v1/reseller/customers", RequireReseller(), func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/api/v1/admin/users", RequireAdmin(), func(c *gin.Context) { c.Status(http.StatusOK) })
	for _, path := range []string{"/api/v1/reseller/customers", "/api/v1/admin/users"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set(ImpersonateHeader, "grant1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s status=%d body=%s, want 403", path, w.Code, w.Body.String())
		}
	}
}

type impersonationAuditRecorder struct{ event *models.AuditEvent }

func (r *impersonationAuditRecorder) Record(event *models.AuditEvent) { r.event = event }

func TestResolveImpersonation_ResellerGrantAuditIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reseller := &auth.AccessClaims{UserID: "reseller1", IsReseller: true}
	g := validGrant()
	g.grant.AdminUserID = "reseller1"
	recorder := &impersonationAuditRecorder{}
	r := gin.New()
	r.Use(func(c *gin.Context) { ginctx.SetClaims(c, reseller); c.Next() })
	r.Use(ResolveImpersonation(g, usersWith(&models.User{ID: "user9", ParentUserID: ptr("reseller1")}), func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }))
	r.Use(AuditRecord(recorder))
	r.POST("/api/v1/test", func(c *gin.Context) { c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodPost, "/api/v1/test", nil)
	req.Header.Set(ImpersonateHeader, "grant1")
	r.ServeHTTP(httptest.NewRecorder(), req)
	if recorder.event == nil || recorder.event.ActorKind != models.AuditActorReseller || recorder.event.ActorUserID == nil || *recorder.event.ActorUserID != "reseller1" || recorder.event.SubjectUserID == nil || *recorder.event.SubjectUserID != "user9" {
		t.Fatalf("unexpected reseller act-as audit: %+v", recorder.event)
	}
}
