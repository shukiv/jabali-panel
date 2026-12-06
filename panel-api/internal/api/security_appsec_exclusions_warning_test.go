package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type memExclusions struct{ rows []models.CRSRuleExclusion }

func (m *memExclusions) List(context.Context) ([]models.CRSRuleExclusion, error) { return m.rows, nil }
func (m *memExclusions) Create(_ context.Context, e *models.CRSRuleExclusion) error {
	m.rows = append(m.rows, *e)
	return nil
}
func (m *memExclusions) DeleteByID(context.Context, string) error { return repository.ErrNotFound }

type memHostModes struct{}

func (memHostModes) List(context.Context) ([]models.CRSHostMode, error) { return nil, nil }
func (memHostModes) ListStored(context.Context) ([]models.CRSHostMode, error) {
	return nil, nil
}
func (memHostModes) Upsert(context.Context, *models.CRSHostMode) error { return nil }
func (memHostModes) DeleteByHost(context.Context, string) error        { return nil }

// The login gate checks only a cookie's name, so adding a gated row for a SQLi
// (or RCE / PHP / generic injection) rule must come back with a warning, and a
// gated XSS row must not.
func TestAppSecExclusionAdd_LoginGateWarning(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "test-admin", IsAdmin: true})
		c.Next()
	})
	ag := agent.NewMockClient().On(appseccfg.OperatorApplyVerb, map[string]any{"changed": true, "reloaded": true})
	RegisterSecurityAppSecExclusionRoutes(v1, SecurityAppSecExclusionConfig{
		Agent: ag, Exclusions: &memExclusions{}, HostModes: memHostModes{},
	})

	post := func(rule string) map[string]any {
		t.Helper()
		body := `{"host":"shop.example.com","uri_prefix":"/wp-admin/admin-ajax.php","rule_id":"` + rule + `","wp_login_only":true}`
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/security/crowdsec/appsec/exclusions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var out map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}

	sqli := post("942190")
	warn, _ := sqli["warning"].(string)
	require.Contains(t, warn, "SQL injection")
	require.Contains(t, warn, "wordpress_logged_in_")

	xss := post("941100")
	_, has := xss["warning"]
	require.False(t, has, "a gated XSS row must not warn: %v", xss)
}
