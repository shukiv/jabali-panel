package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type resellerTokenRepo struct{ token *models.UserAPIToken }

func (r resellerTokenRepo) Create(context.Context, *models.UserAPIToken) error { return nil }
func (r resellerTokenRepo) ListByUser(context.Context, string) ([]models.UserAPIToken, error) {
	return nil, nil
}
func (r resellerTokenRepo) FindByHash(context.Context, string) (*models.UserAPIToken, error) {
	return r.token, nil
}
func (r resellerTokenRepo) FindByID(context.Context, string) (*models.UserAPIToken, error) {
	return nil, repository.ErrNotFound
}
func (r resellerTokenRepo) Revoke(context.Context, string, time.Time) error { return nil }
func (r resellerTokenRepo) BumpLastUsed(context.Context, string, string, time.Time) error {
	return nil
}

func TestUserAPITokenForResellerDoesNotSetResellerClaim(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const userID, plaintext = "01PANEL-RESELLER", "jat_reseller-test-token"
	users := seededRepo(&models.User{ID: userID, Email: "reseller@example.test", IsReseller: true})
	tokens := resellerTokenRepo{token: &models.UserAPIToken{ID: "token-id", UserID: userID}}
	r := gin.New()
	r.GET("/me", middleware.RequireUserAuth(tokens, users, nil), func(c *gin.Context) {
		claims := ginctx.Claims(c)
		if claims == nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		if claims.IsReseller || claims.IsAdmin || claims.Source != auth.SourceUserAPIToken {
			c.Status(http.StatusForbidden)
			return
		}
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+plaintext)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}
