package api_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

type automationTokenCreateStub struct{ createErr error }

func (s automationTokenCreateStub) Create(context.Context, *models.AutomationToken) error {
	return s.createErr
}
func (automationTokenCreateStub) List(context.Context) ([]models.AutomationToken, error) {
	return nil, nil
}
func (automationTokenCreateStub) FindByID(context.Context, string) (*models.AutomationToken, error) {
	return nil, nil
}
func (automationTokenCreateStub) Revoke(context.Context, string) error                 { return nil }
func (automationTokenCreateStub) BumpLastUsed(context.Context, string, string) error   { return nil }
func (automationTokenCreateStub) SetWritesEnabled(context.Context, string, bool) error { return nil }

func TestAdminAutomationTokens_CreateErrorResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{
			name: "name conflict", err: repository.ErrConflict, status: http.StatusConflict,
			body: `{"error":"name_taken","detail":"An automation token with this name already exists. Revoked tokens keep their name, so choose another name."}`,
		},
		{
			name: "internal error", err: errors.New("database error 1062 Duplicate entry secret"), status: http.StatusInternalServerError,
			body: `{"error":"internal"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			v1 := r.Group("/api/v1")
			v1.Use(func(c *gin.Context) {
				ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin", IsAdmin: true})
				c.Next()
			})
			var key ssokey.Key
			api.RegisterAdminAutomationTokens(v1, api.AdminAutomationTokensConfig{
				Repo: automationTokenCreateStub{createErr: tc.err}, Key: &key,
			})

			req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/automation/tokens", strings.NewReader(`{"name":"claude","scopes":["read:status"]}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
			require.JSONEq(t, tc.body, rec.Body.String())
			require.NotContains(t, rec.Body.String(), "1062")
			require.NotContains(t, rec.Body.String(), "Duplicate")
		})
	}
}
