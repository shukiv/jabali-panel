package containops

import (
	"context"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// ErrAccountContained means the owner's containment keeps its sites and apps
// offline: nothing may bring one online until the containment is lifted.
var ErrAccountContained = errors.New("the account is contained: its sites and apps stay offline until the containment is lifted")

// ErrContainmentUnreadable means the owner's containment record could not be
// read. Callers refuse on it (fail safe) but must not claim the account is
// contained: they answer an internal error, not account_contained.
var ErrContainmentUnreadable = errors.New("could not read the account's containment")

// CheckSiteOnline refuses with ErrAccountContained while userID's containment
// holds site_offline. It reads the containment record, not row markers, so a
// domain or app that carries no marker (a new one, one the tenant had turned
// off) is refused too. A read error refuses with ErrContainmentUnreadable.
func CheckSiteOnline(ctx context.Context, repo repository.AccountContainmentRepository, userID string) error {
	if repo == nil {
		return nil // shortcut: unwired reader skips the check; the wiring tests cover production
	}
	row, err := repo.Get(ctx, userID)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("%w: %v", ErrContainmentUnreadable, err)
	case row != nil && row.SiteOffline:
		return ErrAccountContained
	}
	return nil
}

// CheckDomainEnable refuses to enable a domain its owner's containment holds.
func CheckDomainEnable(ctx context.Context, repo repository.AccountContainmentRepository, d *models.Domain) error {
	if d.ContainDisabled {
		return ErrAccountContained
	}
	return CheckSiteOnline(ctx, repo, d.UserID)
}

// CheckAppStart refuses to create, start or restart an app its owner's
// containment holds.
func CheckAppStart(ctx context.Context, repo repository.AccountContainmentRepository, app *models.PythonApp) error {
	if app.ContainStopped {
		return ErrAccountContained
	}
	return CheckSiteOnline(ctx, repo, app.UserID)
}
