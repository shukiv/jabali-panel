package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type fakeMeAPITokenRepo struct{ created *models.UserAPIToken }

func (f *fakeMeAPITokenRepo) Create(_ context.Context, tok *models.UserAPIToken) error {
	f.created = tok
	return nil
}
func (*fakeMeAPITokenRepo) ListByUser(context.Context, string) ([]models.UserAPIToken, error) {
	return nil, nil
}
func (*fakeMeAPITokenRepo) FindByHash(context.Context, string) (*models.UserAPIToken, error) {
	return nil, nil
}
func (*fakeMeAPITokenRepo) FindByID(context.Context, string) (*models.UserAPIToken, error) {
	return nil, nil
}
func (*fakeMeAPITokenRepo) Revoke(context.Context, string, time.Time) error { return nil }
func (*fakeMeAPITokenRepo) BumpLastUsed(context.Context, string, string, time.Time) error {
	return nil
}

func TestMeAPITokensCreateScopes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name, body, wantError string
		wantStatus            int
		wantScopes            models.UserAPIScopes
	}{
		{"missing scopes", `{"name":"test"}`, "scopes_required", http.StatusBadRequest, nil},
		{"empty scopes", `{"name":"test","scopes":[]}`, "scopes_required", http.StatusBadRequest, nil},
		{"full with scopes", `{"name":"test","full_access":true,"scopes":["read:dns"]}`, "full_access_with_scopes", http.StatusBadRequest, nil},
		{"explicit full", `{"name":"test","full_access":true}`, "", http.StatusCreated, models.UserAPIScopes{}},
		{"valid scopes", `{"name":"test","scopes":["read:dns"]}`, "", http.StatusCreated, models.UserAPIScopes{"read:dns"}},
		{"unknown scope", `{"name":"test","scopes":["read:unknown"]}`, "invalid_scope", http.StatusBadRequest, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &fakeMeAPITokenRepo{}
			r := gin.New()
			r.Use(func(c *gin.Context) {
				ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
				c.Next()
			})
			RegisterMeAPITokensRoutes(r.Group("/api/v1"), MeAPITokensConfig{Tokens: repo})
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/me/api-tokens", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantError != "" {
				var got map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if got["error"] != tc.wantError {
					t.Errorf("error = %v, want %q", got["error"], tc.wantError)
				}
				return
			}
			if repo.created == nil {
				t.Fatal("token was not persisted")
			}
			if len(repo.created.Scopes) != len(tc.wantScopes) {
				t.Errorf("stored scopes = %#v, want %#v", repo.created.Scopes, tc.wantScopes)
			}
			for i := range tc.wantScopes {
				if repo.created.Scopes[i] != tc.wantScopes[i] {
					t.Errorf("stored scopes = %#v, want %#v", repo.created.Scopes, tc.wantScopes)
				}
			}
		})
	}
}
