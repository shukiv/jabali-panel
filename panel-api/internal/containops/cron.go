package containops

import (
	"context"
	"errors"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// CronContainedDetail is what a refused Run now says, on the API and the CLI.
const CronContainedDetail = "the account is contained: its cron jobs don't run until the containment is released"

// CronHeld reports whether the account's cron jobs are held by a containment.
// A containment that can't be read holds them: an error returns true with the
// error, so callers fail closed and log it.
func CronHeld(ctx context.Context, repo repository.AccountContainmentRepository, userID string) (bool, error) {
	row, err := repo.Get(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return false, nil
		}
		return true, err
	}
	return row != nil && row.Cron, nil
}

// containCron takes the account's cron timers off the host once the cron
// effect is recorded. The reconciler keeps them off while it lasts.
func containCron(ctx context.Context, d Deps, user *models.User, e Effects) []string {
	if !e.Cron {
		return nil
	}
	if d.HoldCron == nil {
		return []string{"cron_hold_skipped: not wired"}
	}
	return d.HoldCron(ctx, user.ID, *user.Username)
}

// releaseCron starts the account's old root cron jobs again when the release
// cleared the cron effect and nothing else holds them: not a suspension, not
// a cron containment. User-manager timers come back through the reconciler.
func releaseCron(ctx context.Context, d Deps, user *models.User, e *Effects) []string {
	if e != nil && !e.Cron {
		return nil
	}
	if held, err := CronHeld(ctx, d.Containments, user.ID); held {
		if err != nil {
			return []string{"cron_root_release_skipped: containment unreadable"}
		}
		return nil
	}
	// Re-read the account for its suspension; without a reader, trust the
	// caller's copy.
	u := user
	if d.Users != nil {
		var err error
		if u, err = d.Users.FindByID(ctx, user.ID); err != nil || u == nil {
			return []string{"cron_root_release_skipped: account unreadable"}
		}
	}
	if u.Suspended {
		return nil
	}
	if d.ReleaseRootCron == nil {
		return []string{"cron_root_release_skipped: not wired"}
	}
	return d.ReleaseRootCron(ctx, user.ID)
}

// CronHeldFunc adapts CronHeld to the func suspendops.Deps.CronContained
// takes. A nil repo is an unreadable containment: it holds.
func CronHeldFunc(repo repository.AccountContainmentRepository) func(ctx context.Context, userID string) (bool, error) {
	return func(ctx context.Context, userID string) (bool, error) {
		if repo == nil {
			return true, errors.New("containment repository not wired")
		}
		return CronHeld(ctx, repo, userID)
	}
}
