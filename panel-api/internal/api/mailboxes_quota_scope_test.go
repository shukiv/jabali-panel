package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

const initialMailboxQuota = 512 << 20

type quotaScopeMailboxRepo struct {
	saMailboxRepo
	calls      int
	mailboxID  string
	quotaBytes uint64
}

func (r *quotaScopeMailboxRepo) UpdateQuota(_ context.Context, id string, quotaBytes uint64) error {
	r.calls++
	r.mailboxID = id
	r.quotaBytes = quotaBytes
	return nil
}

func patchMailboxQuota(t *testing.T, claims *auth.AccessClaims, wantStatus int) *quotaScopeMailboxRepo {
	t.Helper()
	mb := &models.Mailbox{ID: "mb1", DomainID: "dom1", LocalPart: "alice", EmailCached: "alice@x.test", QuotaBytes: initialMailboxQuota}
	repo := &quotaScopeMailboxRepo{
		saMailboxRepo: saMailboxRepo{byID: map[string]*models.Mailbox{"mb1": mb}},
	}
	cfg := MailboxHandlerConfig{
		Mailboxes: repo,
		Domains:   &saDomainRepo{byID: map[string]*models.Domain{"dom1": {ID: "dom1", Name: "x.test", UserID: "u1"}}},
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, claims)
		c.Next()
	})
	RegisterMailboxRoutes(r.Group(""), cfg)

	req := httptest.NewRequest(http.MethodPatch, "/mailboxes/mb1", strings.NewReader(`{"quota_bytes": 1073741824}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != wantStatus {
		t.Errorf("status %d, want %d: %s", w.Code, wantStatus, w.Body.String())
	}
	return repo
}

func assertMailboxQuotaDenied(t *testing.T, claims *auth.AccessClaims) {
	t.Helper()
	repo := patchMailboxQuota(t, claims, http.StatusNotFound)
	if repo.calls != 0 {
		t.Errorf("UpdateQuota called %d times, want 0", repo.calls)
	}
	if got := repo.byID["mb1"].QuotaBytes; got != initialMailboxQuota {
		t.Errorf("stored quota %d, want unchanged %d", got, initialMailboxQuota)
	}
}

func TestMailboxUpdate_QuotaOtherAccountIs404(t *testing.T) {
	assertMailboxQuotaDenied(t, &auth.AccessClaims{UserID: "u2"})
}

func TestMailboxUpdate_QuotaOwnerIsApplied(t *testing.T) {
	repo := patchMailboxQuota(t, &auth.AccessClaims{UserID: "u1"}, http.StatusOK)
	if repo.calls != 1 || repo.mailboxID != "mb1" || repo.quotaBytes != 1073741824 {
		t.Errorf("UpdateQuota called %d times with (%q, %d), want once with (mb1, 1073741824)", repo.calls, repo.mailboxID, repo.quotaBytes)
	}
}

func TestMailboxUpdate_QuotaOtherResellerIs404(t *testing.T) {
	assertMailboxQuotaDenied(t, &auth.AccessClaims{UserID: "r1", IsReseller: true})
}
