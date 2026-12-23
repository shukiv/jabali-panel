package reconciler

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// A bandwidth restore ends the quota hold only: a domain a containment still
// holds stays disabled, and a free one is enabled as before.
func TestUnsuspendUserDomains_KeepsContainedDomainOff(t *testing.T) {
	repo := &fakeDomainRepo{domains: map[string]*models.Domain{}}
	r := New(repo, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{})
	r.unsuspendUserDomains(context.Background(), "u1", []models.Domain{
		{ID: "both", UserID: "u1", IsQuotaSuspended: true, ContainDisabled: true},
		{ID: "susp", UserID: "u1", IsQuotaSuspended: true, AccountSuspended: true},
		{ID: "quota", UserID: "u1", IsQuotaSuspended: true},
	}, 0, 0)

	if both := repo.domains["both"]; both == nil || both.IsEnabled || both.IsQuotaSuspended || !both.ContainDisabled {
		t.Fatalf("contained domain: %+v, want disabled, quota cleared, contain marker kept", both)
	}
	if susp := repo.domains["susp"]; susp == nil || susp.IsEnabled || susp.IsQuotaSuspended || !susp.AccountSuspended {
		t.Fatalf("suspended domain: %+v, want disabled, quota cleared, suspension marker kept", susp)
	}
	if quota := repo.domains["quota"]; quota == nil || !quota.IsEnabled || quota.IsQuotaSuspended {
		t.Fatalf("quota-only domain: %+v, want enabled", quota)
	}
}
