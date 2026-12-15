package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
)

func TestRequireReseller(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name   string
		claims *auth.AccessClaims
		want   int
	}{
		{"reseller", &auth.AccessClaims{UserID: "r", IsReseller: true}, http.StatusNoContent},
		{"admin", &auth.AccessClaims{UserID: "a", IsAdmin: true}, http.StatusForbidden},
		{"tenant", &auth.AccessClaims{UserID: "u"}, http.StatusForbidden},
		{"impersonated reseller", &auth.AccessClaims{UserID: "r", IsReseller: true, ImpersonatedBy: "a"}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.GET("/", func(c *gin.Context) { ginctx.SetClaims(c, tc.claims); c.Next() }, middleware.RequireReseller(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			require.Equal(t, tc.want, rec.Code)
			if tc.want == http.StatusForbidden {
				require.JSONEq(t, `{"error":"forbidden"}`, rec.Body.String())
			}
		})
	}
}
