package middleware

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// caseInsensitiveTokenRepo looks token ids up ignoring case, as the
// automation_tokens table's case-insensitive collation does.
type caseInsensitiveTokenRepo struct{ *fakeAutoTokenRepo }

func (f caseInsensitiveTokenRepo) FindByID(ctx context.Context, id string) (*models.AutomationToken, error) {
	for k := range f.tokens {
		if strings.EqualFold(k, id) {
			return f.fakeAutoTokenRepo.FindByID(ctx, k)
		}
	}
	return nil, repository.ErrNotFound
}

func setupHMACReplayRouter(t *testing.T, repo repository.AutomationTokenRepository, fake *fakeAutoTokenRepo) (*gin.Engine, string, string) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	k := newTestKey(t)
	id, secret := mintTestToken(t, fake, k, models.AutomationScopes{"read:*"})
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/p", RequireAutomationHMAC(repo, k, rdb), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{})
	})
	return r, id, secret
}

func sendHMAC(r *gin.Engine, kid, ts, sig string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/p", nil)
	req.Header.Set("Authorization", fmt.Sprintf("Jabali-HMAC kid=%s, ts=%s, sig=%s", kid, ts, sig))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// The replay key uses the canonical signature, so the same signature in
// another accepted encoding is the same request.
func TestRequireAutomationHMAC_ReplayKeyUsesCanonicalSignature(t *testing.T) {
	fake := &fakeAutoTokenRepo{tokens: map[string]*models.AutomationToken{}}
	r, id, secret := setupHMACReplayRouter(t, fake, fake)
	ts := fmt.Sprintf("%d", time.Now().Unix())
	sig := signRequest(secret, http.MethodGet, "/p", ts, "")

	if w := sendHMAC(r, id, ts, sig); w.Code != http.StatusOK {
		t.Fatalf("first request: want 200, got %d %s", w.Code, w.Body.String())
	}
	for _, again := range []string{sig, strings.ToUpper(sig)} {
		w := sendHMAC(r, id, ts, again)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "replay detected") {
			t.Fatalf("repeat with sig %q: want 401 replay detected, got %d %s", again, w.Code, w.Body.String())
		}
	}
}

// The replay key uses the stored token id, so a kid that resolves to the same
// token is the same request.
func TestRequireAutomationHMAC_ReplayKeyUsesStoredTokenID(t *testing.T) {
	fake := &fakeAutoTokenRepo{tokens: map[string]*models.AutomationToken{}}
	r, id, secret := setupHMACReplayRouter(t, caseInsensitiveTokenRepo{fake}, fake)
	ts := fmt.Sprintf("%d", time.Now().Unix())
	sig := signRequest(secret, http.MethodGet, "/p", ts, "")

	if w := sendHMAC(r, id, ts, sig); w.Code != http.StatusOK {
		t.Fatalf("first request: want 200, got %d %s", w.Code, w.Body.String())
	}
	w := sendHMAC(r, strings.ToLower(id), ts, sig)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "replay detected") {
		t.Fatalf("repeat with kid %q: want 401 replay detected, got %d %s", strings.ToLower(id), w.Code, w.Body.String())
	}
}
