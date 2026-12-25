package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	ginctx "git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type reissueCertRepo struct {
	repository.MailCertificateRepository
	row     *models.MailCertificate
	updated []string
}

func (m *reissueCertRepo) GetByDomain(context.Context, string) (*models.MailCertificate, error) {
	return m.row, nil
}
func (m *reissueCertRepo) UpdateStatus(_ context.Context, _ string, status string, _ *string) error {
	m.updated = append(m.updated, status)
	return nil
}

func doReissue(t *testing.T, row *models.MailCertificate) (*httptest.ResponseRecorder, *reissueCertRepo, int) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dr := newMockDomainRepo()
	_ = dr.Create(context.Background(), &models.Domain{ID: "d1", UserID: "u1", Name: "foo.test"})
	repo := &reissueCertRepo{row: row}
	kicks := 0
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
		c.Next()
	})
	RegisterDomainMailCertificateRoutes(r.Group("/api/v1"), DomainMailCertHandlerConfig{
		Domains: dr, MailCerts: repo, Reconcile: func(string) { kicks++ },
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/domains/d1/mail-certificate/reissue", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w, repo, kicks
}

func TestMailCertReissue_IssuedNotDueIsRefused(t *testing.T) {
	exp := time.Now().Add(60 * 24 * time.Hour)
	issued := time.Now().Add(-23 * time.Hour)
	w, repo, kicks := doReissue(t, &models.MailCertificate{ID: "c1", DomainID: "d1", Status: models.MailCertStatusIssued, ExpiresAt: &exp, IssuedAt: &issued})
	if w.Code != http.StatusConflict {
		t.Fatalf("want 409, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"already_issued"`) {
		t.Fatalf("want already_issued code, got %s", w.Body.String())
	}
	if len(repo.updated) != 0 || kicks != 0 {
		t.Fatalf("row must be untouched and no reconcile kicked: updated=%v kicks=%d", repo.updated, kicks)
	}
}

func TestMailCertReissue_FailedRowStillReissues(t *testing.T) {
	w, repo, kicks := doReissue(t, &models.MailCertificate{ID: "c1", DomainID: "d1", Status: models.MailCertStatusFailed})
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.updated) != 1 || repo.updated[0] != models.MailCertStatusPending || kicks != 1 {
		t.Fatalf("want one pending update and one kick: updated=%v kicks=%d", repo.updated, kicks)
	}
}

func TestMailCertReissue_IssuedInsideRenewWindowReissues(t *testing.T) {
	exp := time.Now().Add(10 * 24 * time.Hour)
	w, _, kicks := doReissue(t, &models.MailCertificate{ID: "c1", DomainID: "d1", Status: models.MailCertStatusIssued, ExpiresAt: &exp})
	if w.Code != http.StatusOK || kicks != 1 {
		t.Fatalf("want 200 + kick, got %d kicks=%d", w.Code, kicks)
	}
}

func TestMailCertReissue_IssuedNotDueOlderThanCooldownReissues(t *testing.T) {
	exp := time.Now().Add(60 * 24 * time.Hour)
	issued := time.Now().Add(-25 * time.Hour)
	w, repo, kicks := doReissue(t, &models.MailCertificate{ID: "c1", DomainID: "d1", Status: models.MailCertStatusIssued, ExpiresAt: &exp, IssuedAt: &issued})
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.updated) != 1 || repo.updated[0] != models.MailCertStatusPending || kicks != 1 {
		t.Fatalf("want one pending update and one kick: updated=%v kicks=%d", repo.updated, kicks)
	}
}
