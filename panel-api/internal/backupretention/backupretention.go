// Package backupretention is the one rule for an account's backup limit
// (max_backups), shared by the scheduler, the on-demand create and the
// finalizer.
//
//   - A finished backup (succeeded or partial) is forgotten by the limit only
//     when it is not the account's newest succeeded backup, and never while it
//     is queued or running.
//   - The limit counts FINISHED backups (succeeded or partial). Backups still
//     queued or running never make it forget anything, so an account holds at
//     most max finished backups plus the runs in flight (storage only). The
//     backup that makes room is removed after the new one succeeded (see
//     AfterSuccess), so a failed or cancelled run never costs a restore point.
package backupretention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// MaxForgetsPerCall bounds how many backups one call forgets. Each forget is a
// synchronous `restic forget` that takes the repository lock, so an unbounded
// loop (a plan lowered from 10 to 2) would block a caller for minutes.
// Whatever is left over is removed by the next call.
const MaxForgetsPerCall = 5

// Jobs is the part of the backup job repository the limit needs.
type Jobs interface {
	CountRetainedForUser(ctx context.Context, userID string) (int64, error)
	CountFinishedForUser(ctx context.Context, userID string) (int64, error)
	CountRetainedForSchedule(ctx context.Context, userID, scheduleID string) (int64, error)
	// CountPendingDeleteForUser counts the account's backups waiting for the
	// delete worker (GH #2998).
	CountPendingDeleteForUser(ctx context.Context, userID string) (int64, error)
	OldestForgettable(ctx context.Context, userID, scheduleID string) (*models.BackupJob, error)
	// MarkDeletePending marks backups for the background delete worker
	// (GH #2998); retention never runs restic itself.
	MarkDeletePending(ctx context.Context, ids []string, requestedBy string, now time.Time) (int64, error)
}

// KeepsOwnBackups reports whether the schedule has a keep rule, so the nightly
// retention sweep removes its old backups.
func KeepsOwnBackups(s models.BackupSchedule) bool {
	set := func(v *int) bool { return v != nil && *v > 0 }
	return set(s.KeepDaily) || set(s.KeepWeekly) || set(s.KeepMonthly) || set(s.KeepWithinDays)
}

// trim forgets backups, oldest first, until the account holds at most max
// finished ones; queued and running backups are not counted. scheduleID
// narrows it to one schedule's backups, and then never removes that
// schedule's last one. It returns how many it marked and the finished count it
// ended on. A marked backup is no longer counted; the delete worker forgets its
// snapshots and drops the row (GH #2998).
func trim(ctx context.Context, jobs Jobs, log *slog.Logger, userID, scheduleID string, max int) (int, int64, error) {
	forgotten := 0
	for i := 0; i < MaxForgetsPerCall; i++ {
		total, err := jobs.CountFinishedForUser(ctx, userID)
		if err != nil {
			return forgotten, 0, fmt.Errorf("count finished backups: %w", err)
		}
		if total <= int64(max) {
			return forgotten, total, nil
		}
		if scheduleID != "" {
			own, err := jobs.CountRetainedForSchedule(ctx, userID, scheduleID)
			if err != nil {
				return forgotten, total, fmt.Errorf("count the schedule's backups: %w", err)
			}
			if own < 2 {
				return forgotten, total, nil
			}
		}
		oldest, err := jobs.OldestForgettable(ctx, userID, scheduleID)
		if errors.Is(err, repository.ErrNotFound) {
			return forgotten, total, nil
		}
		if err != nil {
			return forgotten, total, fmt.Errorf("find the oldest forgettable backup: %w", err)
		}
		if oldest == nil {
			return forgotten, total, nil
		}
		n, err := jobs.MarkDeletePending(ctx, []string{oldest.ID}, "", time.Now().UTC())
		if err != nil {
			return forgotten, total, fmt.Errorf("mark backup %s for deletion: %w", oldest.ID, err)
		}
		if n == 0 {
			// Raced with another delete or a state change; the next call retries.
			return forgotten, total, nil
		}
		forgotten++
	}
	total, err := jobs.CountFinishedForUser(ctx, userID)
	if err != nil {
		return forgotten, 0, fmt.Errorf("count finished backups: %w", err)
	}
	return forgotten, total, nil
}

// AdmitRequest describes a backup about to be queued for an account whose plan
// caps backups at Max (Max > 0).
type AdmitRequest struct {
	UserID string
	Max    int
	// Prune is the plan's "remove the oldest" policy.
	Prune bool
	// ScheduleID and KeepRule describe the schedule making the backup (empty
	// for an on-demand backup). A schedule with a keep rule may remove its own
	// oldest backups under the "reject" policy.
	ScheduleID string
	KeepRule   bool
	// SkipPendingBound leaves out the bound on backups waiting for the delete
	// worker: set for an admin's schedule, which an account must not be able to
	// suppress by deleting its own backups (GH #2998).
	SkipPendingBound bool
	Log              *slog.Logger
}

// Decision is the outcome of Admit.
type Decision struct {
	// Admit reports whether the backup may be queued.
	Admit bool
	// Forgotten is how many backups were removed to get there.
	Forgotten int
	// PendingBlocked reports a refusal because too many of the account's
	// deleted backups still wait for the delete worker (GH #2998).
	PendingBlocked bool
}

// Admit decides whether a new backup may be queued, removing old ones only to
// bring an account whose finished backups are over its limit back to it. A
// total (in-flight included) below the limit always admits. Otherwise, with
// the finished count at the limit, the backup is queued with nothing removed: the pass after the new backup
// succeeded (AfterSuccess) removes the oldest, so a failed run never costs a
// restore point. A forget that fails refuses the backup. The error is only a
// failed count; the caller chooses whether that blocks the backup.
func Admit(ctx context.Context, jobs Jobs, r AdmitRequest) (Decision, error) {
	// Backups waiting for the delete worker are not counted below, so bound
	// them: a stuck worker must not let an account pile up storage by
	// create-then-delete. Fails closed (the error refuses the backup).
	if r.Max > 0 && !r.SkipPendingBound {
		pend, err := jobs.CountPendingDeleteForUser(ctx, r.UserID)
		if err != nil {
			return Decision{}, fmt.Errorf("count backups waiting to be deleted: %w", err)
		}
		if pend >= 2*int64(r.Max) {
			return Decision{PendingBlocked: true}, nil
		}
	}
	total, err := jobs.CountRetainedForUser(ctx, r.UserID)
	if err != nil {
		return Decision{}, fmt.Errorf("count retained backups: %w", err)
	}
	if total < int64(r.Max) {
		return Decision{Admit: true}, nil
	}
	var d Decision
	if r.Prune {
		n, left, err := trim(ctx, jobs, r.Log, r.UserID, "", r.Max)
		d.Forgotten += n
		if err == nil && left <= int64(r.Max) {
			d.Admit = true
			return d, nil
		}
		if err != nil && r.Log != nil {
			r.Log.Warn("backup limit: could not make room under the prune policy", "user_id", r.UserID, "err", err)
		}
	}
	if r.KeepRule && r.ScheduleID != "" {
		n, left, err := trim(ctx, jobs, r.Log, r.UserID, r.ScheduleID, r.Max)
		d.Forgotten += n
		if err != nil || left > int64(r.Max) {
			return d, nil
		}
		if left == int64(r.Max) {
			// At the limit the new backup will push the account to max+1, and
			// the pass after its success can only remove this schedule's own
			// backups: the schedule must hold one to make that room.
			own, err := jobs.CountRetainedForSchedule(ctx, r.UserID, r.ScheduleID)
			if err != nil || own < 1 {
				return d, nil
			}
		}
		d.Admit = true
	}
	return d, nil
}

// AfterSuccessRequest describes an account backup that has just succeeded.
type AfterSuccessRequest struct {
	UserID string
	Max    int
	Prune  bool
	// ScheduleID and KeepRule describe the schedule that made the backup; the
	// keep rule is used when the policy does not prune.
	ScheduleID string
	KeepRule   bool
	Log        *slog.Logger
}

// AfterSuccess brings the account down to its limit once a backup succeeded:
// under the prune policy it removes the account's oldest forgettable backups;
// otherwise, if the schedule has a keep rule, that schedule's. It returns how
// many it removed.
func AfterSuccess(ctx context.Context, jobs Jobs, r AfterSuccessRequest) (int, error) {
	switch {
	case r.Prune:
		n, _, err := trim(ctx, jobs, r.Log, r.UserID, "", r.Max)
		return n, err
	case r.KeepRule && r.ScheduleID != "":
		n, _, err := trim(ctx, jobs, r.Log, r.UserID, r.ScheduleID, r.Max)
		return n, err
	}
	return 0, nil
}

// NotifyOnDemandLimit is NotifyLimit for a backup the account asked for itself.
func NotifyOnDemandLimit(ctx context.Context, q *notifications.Queue, user *models.User, outcome string, limit uint32) {
	if q == nil {
		return
	}
	who := user.ID
	if user.Username != nil && *user.Username != "" {
		who = *user.Username
	}
	var tenantBody, adminBody string
	if outcome == "prune" {
		tenantBody = fmt.Sprintf("You reached your plan's backup limit (%d). Your oldest backup was automatically removed to make room for the new one.", limit)
		adminBody = fmt.Sprintf("Tenant %s reached their backup limit (%d); the oldest backup was auto-pruned per the package retention policy.", who, limit)
	} else {
		tenantBody = fmt.Sprintf("You reached your plan's backup limit (%d). Delete an old backup before creating another, or ask your host to raise the limit.", limit)
		adminBody = fmt.Sprintf("Tenant %s reached their backup limit (%d); the new backup was blocked (reject policy).", who, limit)
	}
	nctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _ = q.Publish(nctx, notifications.Envelope{
		EventKind: "backup.limit.reached", Severity: "warning",
		Title: "Backup limit reached", Body: tenantBody, UserID: user.ID,
	})
	_, _ = q.Publish(nctx, notifications.Envelope{
		EventKind: "backup.limit.reached", Severity: "warning",
		Title: "Tenant backup limit reached", Body: adminBody,
	})
}

// NotifyLimit fires backup.limit.reached to the account's inbox and broadcasts
// it to the admins, tailored to the outcome ("prune": the oldest was removed,
// anything else: the run was skipped). Best-effort.
func NotifyLimit(ctx context.Context, q *notifications.Queue, user *models.User, outcome string, limit uint32) {
	if q == nil {
		return
	}
	who := user.ID
	if user.Username != nil && *user.Username != "" {
		who = *user.Username
	}
	var tenantBody, adminBody string
	if outcome == "prune" {
		tenantBody = fmt.Sprintf("Your scheduled backup reached your plan's limit (%d); the oldest backup was automatically removed to make room.", limit)
		adminBody = fmt.Sprintf("Scheduled backup for tenant %s hit the backup limit (%d); the oldest was auto-pruned per the package retention policy.", who, limit)
	} else {
		tenantBody = fmt.Sprintf("Your scheduled backup was skipped: you reached your plan's backup limit (%d). Delete an old backup or ask your host to raise the limit.", limit)
		adminBody = fmt.Sprintf("Scheduled backup for tenant %s was skipped — backup limit (%d) reached (reject policy).", who, limit)
	}
	nctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _ = q.Publish(nctx, notifications.Envelope{
		EventKind: "backup.limit.reached", Severity: "warning",
		Title: "Scheduled backup limit reached", Body: tenantBody, UserID: user.ID,
	})
	_, _ = q.Publish(nctx, notifications.Envelope{
		EventKind: "backup.limit.reached", Severity: "warning",
		Title: "Tenant scheduled backup limit reached", Body: adminBody,
	})
}
