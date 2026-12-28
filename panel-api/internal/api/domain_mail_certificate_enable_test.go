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

type enableCertRepo struct {
	repository.MailCertificateRepository
	row     *models.MailCertificate
	updated []string
}

func (m *enableCertRepo) EnsureForDomain(context.Context, string) (*models.MailCertificate, error) {
	return m.row, nil
}
func (m *enableCertRepo) UpdateStatus(_ context.Context, _ string, status string, _ *string) error {
	m.updated = append(m.updated, status)
	return nil
}

func doEnable(t *testing.T, row *models.MailCertificate) (*httptest.ResponseRecorder, *enableCertRepo, int) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dr := newMockDomainRepo()
	_ = dr.Create(context.Background(), &models.Domain{ID: "d1", UserID: "u1", Name: "foo.test"})
	repo := &enableCertRepo{row: row}
	kicks := 0
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
		c.Next()
	})
	RegisterDomainMailCertificateRoutes(r.Group("/api/v1"), DomainMailCertHandlerConfig{
		Domains: dr, MailCerts: repo, Reconcile: func(string) { kicks++ },
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/domains/d1/mail-certificate/enable", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w, repo, kicks
}

func TestMailCertEnable_DisabledIssuedUnderCooldownIsRefused(t *testing.T) {
	issued := time.Now().Add(-23 * time.Hour)
	w, repo, kicks := doEnable(t, &models.MailCertificate{ID: "c1", DomainID: "d1", Status: models.MailCertStatusDisabled, IssuedAt: &issued})
	if w.Code != http.StatusConflict {
		t.Fatalf("want 409, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"already_issued"`) || !strings.Contains(w.Body.String(), "enable again after") {
		t.Fatalf("want already_issued code and message, got %s", w.Body.String())
	}
	if len(repo.updated) != 0 || kicks != 0 {
		t.Fatalf("row must stay disabled, no kick: updated=%v kicks=%d", repo.updated, kicks)
	}
}

func TestMailCertEnable_DisabledIssuedOverCooldownGoesPending(t *testing.T) {
	issued := time.Now().Add(-25 * time.Hour)
	w, repo, kicks := doEnable(t, &models.MailCertificate{ID: "c1", DomainID: "d1", Status: models.MailCertStatusDisabled, IssuedAt: &issued})
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.updated) != 1 || repo.updated[0] != models.MailCertStatusPending || kicks != 1 {
		t.Fatalf("want one pending update and one kick: updated=%v kicks=%d", repo.updated, kicks)
	}
}

func TestMailCertEnable_DisabledNeverIssuedGoesPending(t *testing.T) {
	w, repo, kicks := doEnable(t, &models.MailCertificate{ID: "c1", DomainID: "d1", Status: models.MailCertStatusDisabled})
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.updated) != 1 || repo.updated[0] != models.MailCertStatusPending || kicks != 1 {
		t.Fatalf("want one pending update and one kick: updated=%v kicks=%d", repo.updated, kicks)
	}
}
