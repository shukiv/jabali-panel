package reconciler

import (
	"context"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/suspendops"
)

// WithDatabaseUsers wires the database accounts a suspension locks.
func (r *Reconciler) WithDatabaseUsers(repo repository.DatabaseUserRepository) *Reconciler {
	r.dbUsers = repo
	return r
}

// reconcileSuspensionHolds keeps a suspended account's apps stopped and its
// database accounts locked, whatever was started or created since the
// suspension, and releases what holds left behind for accounts that are no
// longer suspended. The cron pass keeps a suspended account's timers off on
// its own. userops.Suspend and Unsuspend do the same at once; this pass is
// what makes it last.
func (r *Reconciler) reconcileSuspensionHolds(ctx context.Context) {
	if r.agent == nil || r.users == nil {
		return
	}
	d := suspendops.Deps{Agent: r.agent, Log: r.log}
	if r.dbUsers != nil {
		d.DBUsers = r.dbUsers
	}
	if r.pythonApps != nil {
		d.Apps = r.pythonApps
	}
	if d.DBUsers == nil && d.Apps == nil {
		return
	}
	suspended := true
	users, _, err := r.users.List(ctx, repository.ListOptions{Suspended: &suspended})
	if err != nil {
		r.log.Warn("reconcile: listing suspended users failed", "err", err)
		return
	}
	for _, u := range users {
		if u.IsAdmin {
			continue
		}
		var warns []string
		if d.Apps != nil {
			warns = append(warns, suspendops.HoldApps(ctx, d, u.ID)...)
		}
		if d.DBUsers != nil && u.Username != nil {
			warns = append(warns, suspendops.HoldDB(ctx, d, u.ID, *u.Username)...)
		}
		for _, w := range warns {
			r.log.Warn("reconcile: suspension hold", "user_id", u.ID, "warning", w)
		}
	}
	for _, w := range suspendops.ReleaseStale(ctx, d, r.users) {
		r.log.Warn("reconcile: suspension release", "warning", w)
	}
}
