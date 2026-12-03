package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// limitsRepo stores SetPHPMaxChildren, which the shared mock only accepts.
type limitsRepo struct{ *mockDomainRepo }

func (r limitsRepo) SetPHPMaxChildren(_ context.Context, id string, v *uint32) error {
	d, ok := r.domains[id]
	if !ok {
		return errNoDomainForTest
	}
	d.PHPMaxChildren = v
	return nil
}

type limitsErr string

func (e limitsErr) Error() string { return string(e) }

const errNoDomainForTest = limitsErr("no such domain")

// GH #2680: PUT /admin/domains/:id/php-limits. Admin only, bounded to the admin
// pm_max_children cap, and null clears the override.
func newLimitsRouter(t *testing.T, isAdmin bool, domains *mockDomainRepo) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u-caller", IsAdmin: isAdmin})
		c.Next()
	})
	RegisterDomainPHPLimitsRoutes(r.Group("/api/v1"), DomainPHPLimitsHandlerConfig{Domains: limitsRepo{domains}})
	return r
}

func putLimits(r *gin.Engine, domainID, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/domains/"+domainID+"/php-limits", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestDomainPHPLimitsAdminBounds(t *testing.T) {
	for _, body := range []string{
		`{"max_children":0}`,
		`{"max_children":2001}`,
		`{"max_children":-1}`,
		`{"max_children":1.5}`,
		`{"max_children":"ten"}`,
		`{}`,
	} {
		t.Run(body, func(t *testing.T) {
			base := newMockDomainRepo()
			base.domains["d1"] = &models.Domain{ID: "d1", Name: "ex.test", UserID: "u1"}
			r := newLimitsRouter(t, true, base)
			w := putLimits(r, "d1", body)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Nil(t, base.domains["d1"].PHPMaxChildren, "a refused value must not be stored")
		})
	}
}

func TestDomainPHPLimitsAdminSetAndClear(t *testing.T) {
	base := newMockDomainRepo()
	base.domains["d1"] = &models.Domain{ID: "d1", Name: "ex.test", UserID: "u1"}
	r := newLimitsRouter(t, true, base)

	w := putLimits(r, "d1", `{"max_children":2000}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotNil(t, base.domains["d1"].PHPMaxChildren)
	require.Equal(t, uint32(2000), *base.domains["d1"].PHPMaxChildren, "the admin cap itself is allowed")

	w = putLimits(r, "d1", `{"max_children":null}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Nil(t, base.domains["d1"].PHPMaxChildren, "null clears the override")

	w = putLimits(r, "nope", `{"max_children":3}`)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

// A tenant can't reach the admin route, and the tenant domain PHP settings save
// can't write the field: a tenant request carrying it changes nothing.
func TestDomainPHPMaxChildrenTenantCannotSet(t *testing.T) {
	base := newMockDomainRepo()
	base.domains["d1"] = &models.Domain{ID: "d1", Name: "ex.test", UserID: "u1"}
	r := newLimitsRouter(t, false, base)
	w := putLimits(r, "d1", `{"max_children":7}`)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Nil(t, base.domains["d1"].PHPMaxChildren)

	f := newPHPPolicyFixture(t, "")
	f.domains.domains["d1"].PHPMaxChildren = u32ptr(4)
	w = f.patch(t, map[string]any{"php_memory_limit": "512M", "php_max_children": 999})
	require.Equal(t, http.StatusOK, w.Code, "the save itself must go through: %s", w.Body.String())
	require.NotNil(t, f.domains.domains["d1"].PHPMaxChildren)
	require.Equal(t, uint32(4), *f.domains.domains["d1"].PHPMaxChildren, "the tenant settings save must not change the admin's cap")
}

func u32ptr(v uint32) *uint32 { return &v }

// SetPHPDedicated: fake for the GH #2680 phase 2 repo method.
func (r limitsRepo) SetPHPDedicated(context.Context, string, bool, *uint32) error { return nil }
