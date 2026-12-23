package containops

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type errContainmentRepo struct{ *memContainmentRepo }

func (errContainmentRepo) Get(context.Context, string) (*models.AccountContainment, error) {
	return nil, errors.New("db down")
}

func TestCheckSiteOnline(t *testing.T) {
	ctx := context.Background()
	repo := newMemContainmentRepo()
	repo.rows["held"] = &models.AccountContainment{UserID: "held", SiteOffline: true}
	repo.rows["egress"] = &models.AccountContainment{UserID: "egress", Egress: true}

	if err := CheckSiteOnline(ctx, repo, "free"); err != nil {
		t.Fatalf("an account with no containment is allowed: %v", err)
	}
	if err := CheckSiteOnline(ctx, repo, "egress"); err != nil {
		t.Fatalf("a containment without site_offline is allowed: %v", err)
	}
	if err := CheckSiteOnline(ctx, repo, "held"); !errors.Is(err, ErrAccountContained) {
		t.Fatalf("site_offline must refuse: %v", err)
	}
	if err := CheckSiteOnline(ctx, errContainmentRepo{repo}, "free"); !errors.Is(err, ErrContainmentUnreadable) || errors.Is(err, ErrAccountContained) {
		t.Fatalf("a read error refuses as unreadable, never as contained: %v", err)
	}
}

func TestCheckDomainEnableAndAppStart_MarkersRefuseWithoutRecord(t *testing.T) {
	ctx := context.Background()
	repo := newMemContainmentRepo()
	if err := CheckDomainEnable(ctx, repo, &models.Domain{UserID: "u", ContainDisabled: true}); !errors.Is(err, ErrAccountContained) {
		t.Fatalf("contain_disabled domain: %v", err)
	}
	if err := CheckAppStart(ctx, repo, &models.PythonApp{UserID: "u", ContainStopped: true}); !errors.Is(err, ErrAccountContained) {
		t.Fatalf("contain_stopped app: %v", err)
	}
	if err := CheckDomainEnable(ctx, repo, &models.Domain{UserID: "u"}); err != nil {
		t.Fatalf("a free domain: %v", err)
	}
	// A domain or app with no marker is refused by the record.
	repo.rows["u"] = &models.AccountContainment{UserID: "u", SiteOffline: true}
	if err := CheckDomainEnable(ctx, repo, &models.Domain{UserID: "u"}); !errors.Is(err, ErrAccountContained) {
		t.Fatalf("a domain the tenant disabled before containment must still be refused: %v", err)
	}
	if err := CheckAppStart(ctx, repo, &models.PythonApp{UserID: "u"}); !errors.Is(err, ErrAccountContained) {
		t.Fatalf("an app stopped before containment must still be refused: %v", err)
	}
}
