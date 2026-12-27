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

type ownedTokenRepo struct {
	fakeMeAPITokenRepo
	revoked int
}

func (*ownedTokenRepo) FindByID(_ context.Context, id string) (*models.UserAPIToken, error) {
	return &models.UserAPIToken{ID: id, UserID: "cust"}, nil
}
func (r *ownedTokenRepo) Revoke(context.Context, string, time.Time) error {
	r.revoked++
	return nil
}

func TestMeAPITokensActAs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reseller := &auth.AccessClaims{UserID: "cust", ImpersonatedBy: "rs1"}
	admin := &auth.AccessClaims{UserID: "cust", ImpersonatedBy: "ad1", ImpersonatorIsAdmin: true}
	owner := &auth.AccessClaims{UserID: "cust"}
	cases := []struct {
		name       string
		claims     *auth.AccessClaims
		method     string
		path       string
		wantStatus int
		wantErr    string
	}{
		{"reseller create", reseller, http.MethodPost, "/api/v1/me/api-tokens", 403, "act_as_cannot_manage_tokens"},
		{"reseller revoke", reseller, http.MethodDelete, "/api/v1/me/api-tokens/t1", 403, "act_as_cannot_manage_tokens"},
		{"reseller list", reseller, http.MethodGet, "/api/v1/me/api-tokens", 200, ""},
		{"admin create", admin, http.MethodPost, "/api/v1/me/api-tokens", 201, ""},
		{"owner create", owner, http.MethodPost, "/api/v1/me/api-tokens", 201, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &ownedTokenRepo{}
			r := gin.New()
			r.Use(func(c *gin.Context) { ginctx.SetClaims(c, tc.claims); c.Next() })
			RegisterMeAPITokensRoutes(r.Group("/api/v1"), MeAPITokensConfig{Tokens: repo})
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"name":"t","full_access":true}`))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantErr != "" {
				var got map[string]any
				_ = json.Unmarshal(w.Body.Bytes(), &got)
				if got["error"] != tc.wantErr {
					t.Errorf("error = %v, want %q", got["error"], tc.wantErr)
				}
				if repo.revoked != 0 || repo.created != nil {
					t.Error("token state changed during act-as")
				}
			}
		})
	}
}
