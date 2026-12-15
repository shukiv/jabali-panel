package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
)

func TestMeCanManageCustomers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name   string
		claims auth.AccessClaims
		want   bool
	}{
		{name: "reseller", claims: auth.AccessClaims{UserID: "r", IsReseller: true}, want: true},
		{name: "admin", claims: auth.AccessClaims{UserID: "a", IsAdmin: true}},
		{name: "tenant", claims: auth.AccessClaims{UserID: "u"}},
		{name: "reseller under impersonation", claims: auth.AccessClaims{UserID: "r", IsReseller: true, ImpersonatedBy: "a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for name, handler := range map[string]gin.HandlerFunc{"bare": meHandler, "configured": meHandlerWithConfig(MeHandlerConfig{})} {
				r := gin.New()
				r.GET("/me", func(c *gin.Context) { ginctx.SetClaims(c, &tc.claims); handler(c) })
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/me", nil))
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("%s: decode response: %v", name, err)
				}
				if got, ok := body["can_manage_customers"].(bool); !ok || got != tc.want {
					t.Errorf("%s can_manage_customers = %v; want %t", name, body["can_manage_customers"], tc.want)
				}
			}
		})
	}
}
