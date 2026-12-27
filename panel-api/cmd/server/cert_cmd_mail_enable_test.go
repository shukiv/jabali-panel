package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type enableCLIRepo struct {
	repository.MailCertificateRepository
	row     *models.MailCertificate
	updated []string
}

func (m *enableCLIRepo) EnsureForDomain(context.Context, string) (*models.MailCertificate, error) {
	return m.row, nil
}
func (m *enableCLIRepo) UpdateStatus(_ context.Context, _ string, status string, _ *string) error {
	m.updated = append(m.updated, status)
	return nil
}

func TestMailCertEnableCLI_Cooldown(t *testing.T) {
	ago := func(d time.Duration) *time.Time { v := time.Now().Add(-d); return &v }
	cases := []struct {
		name    string
		issued  *time.Time
		refused bool
	}{
		{"issued 23h ago is refused", ago(23 * time.Hour), true},
		{"issued 25h ago arms", ago(25 * time.Hour), false},
		{"never issued arms", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &enableCLIRepo{row: &models.MailCertificate{ID: "c1", Status: models.MailCertStatusDisabled, IssuedAt: tc.issued}}
			err := enableMailCert(context.Background(), repo, "d1", time.Now())
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "enable again after") {
					t.Fatalf("want refusal, got %v", err)
				}
				if len(repo.updated) != 0 {
					t.Fatalf("row must stay disabled: %v", repo.updated)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(repo.updated) != 1 || repo.updated[0] != models.MailCertStatusPending {
				t.Fatalf("want one pending update: %v", repo.updated)
			}
		})
	}
}
