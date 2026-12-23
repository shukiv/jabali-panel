package reconciler

import (
	"context"
	"errors"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

const userTeardownRetryAfter = 5 * time.Minute

// processUserTeardowns schedules at most one host operation at a time. The
// reconcile loop only lists/checks tombstones; a slow userdel never stalls it.
func (r *Reconciler) processUserTeardowns(ctx context.Context) {
	if r.userTeardowns == nil || r.agent == nil || r.users == nil || !r.userTeardownRunning.CompareAndSwap(false, true) {
		return
	}
	rows, err := r.userTeardowns.List(ctx)
	if err != nil {
		r.userTeardownRunning.Store(false)
		r.log.Error("user teardowns: list failed", "err", err)
		return
	}
	now := time.Now().UTC()
	for _, row := range rows {
		if row.LastAttemptAt != nil && now.Sub(*row.LastAttemptAt) < userTeardownRetryAfter {
			continue
		}
		live, findErr := r.users.FindByUsername(ctx, row.Username)
		if findErr == nil && live != nil && live.LinuxUID == nil {
			r.log.Warn("user teardowns: username in use by an account without a uid yet; tombstone kept", "username", row.Username)
			continue
		}
		if findErr == nil && live != nil && *live.LinuxUID == row.LinuxUID {
			r.log.Error("user teardowns: username re-created with the tombstone's uid; tombstone kept, check the account", "username", row.Username)
			continue
		}
		if findErr == nil && live != nil {
			r.log.Error("user teardowns: username exists again; dropping stale tombstone", "username", row.Username)
			_ = r.userTeardowns.Delete(ctx, row.Username)
			r.applyContainmentAfterTombstone(row)
			continue
		}
		if findErr != nil && !errors.Is(findErr, repository.ErrNotFound) {
			r.log.Warn("user teardowns: live-user check failed", "username", row.Username, "err", findErr)
			continue
		}
		go r.runUserTeardown(row)
		return
	}
	r.userTeardownRunning.Store(false)
}

func (r *Reconciler) runUserTeardown(row models.UserTeardown) {
	username, uid := row.Username, row.LinuxUID
	defer r.userTeardownRunning.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := userops.RemoveOSAccount(ctx, r.agent, username, uid, 10*time.Minute)
	var ae *agentwire.AgentError
	if err == nil {
		if derr := r.userTeardowns.Delete(context.Background(), username); derr != nil {
			r.log.Warn("user teardowns: completed account but tombstone delete failed", "username", username, "err", derr)
		}
		r.log.Info("user teardowns: host-side account teardown completed", "username", username)
		// The tombstone is gone, so one apply now drops the account from the
		// containment lists. A fresh context: the teardown spent the first.
		r.applyContainmentAfterTombstone(row)
		return
	}
	if errors.As(err, &ae) && ae.Code == agentwire.CodePermissionDenied {
		if row.ContainEgress || len(row.ContainMailDomains) > 0 {
			if merr := r.userTeardowns.MarkAttempt(context.Background(), username, err.Error()); merr != nil {
				r.log.Warn("user teardowns: could not record failed attempt", "username", username, "err", merr)
			}
			r.log.Error("user teardowns: agent refused to remove a contained account; tombstone kept so its containment still holds", "username", username, "err", err)
			return
		}
		_ = r.userTeardowns.Delete(context.Background(), username)
		r.log.Error("user teardowns: agent refused to remove account; leaving it in place", "username", username, "err", err)
		r.log.Info("audit", "event", "os_account_left_in_place", "reason", err.Error(), "user_id", "", "username", username)
		return
	}
	if merr := r.userTeardowns.MarkAttempt(context.Background(), username, err.Error()); merr != nil {
		r.log.Warn("user teardowns: could not record failed attempt", "username", username, "err", merr)
	}
	r.log.Warn("user teardowns: retry failed", "username", username, "err", err)
}

// applyContainmentAfterTombstone re-applies containment once after a tombstone
// that carried it is gone, so the lists drop it at once. A fresh context: the
// caller's may be spent.
func (r *Reconciler) applyContainmentAfterTombstone(row models.UserTeardown) {
	if !row.ContainEgress && len(row.ContainMailDomains) == 0 {
		return
	}
	actx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for _, w := range r.ApplyContainment(actx) {
		r.log.Warn("user teardowns: containment apply after tombstone removal", "username", row.Username, "warning", w)
	}
}
