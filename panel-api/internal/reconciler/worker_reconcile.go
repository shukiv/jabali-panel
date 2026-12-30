package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/cronops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/workerops"
)

// WithBackgroundWorkers adds the background-worker repository (GH #2878) and
// the key that opens its env. Without the repository the worker pass is a
// no-op.
func (r *Reconciler) WithBackgroundWorkers(repo repository.BackgroundWorkerRepository, key *ssokey.Key) *Reconciler {
	r.bgWorkers = repo
	r.bgWorkerKey = key
	return r
}

// reconcileBackgroundWorkers converges the host's jabali-worker units to the
// background_workers rows (GH #2878):
//
//   - an owner that is suspended, or whose cron a containment holds, or whose
//     package lost SSH, has every worker stopped; the rows keep their enabled
//     flag, so they start again once nothing holds;
//   - worker.apply goes out only when what it would send differs from what
//     the last successful apply sent (workerops.Converge), or the unit is not
//     on the host. An apply of an unchanged unit that is not running starts it
//     again, so sending one every tick would restart a crash-looping worker
//     each minute;
//   - a unit with no row is removed, and so is one whose User= is not its
//     row's owner (a rename), the second followed by an apply of the row.
//
// Every read comes before the first agent call. A read that fails leaves the
// pass alone: nothing is started and nothing removed. An owner that cannot be
// read is skipped, and nothing is removed unless both the row list and the
// host list were read.
func (r *Reconciler) reconcileBackgroundWorkers(ctx context.Context) {
	if r.bgWorkers == nil {
		return
	}
	if r.accountContainments == nil || r.users == nil || r.agent == nil {
		r.log.Warn("reconcile: skipping background workers pass — containments, users or agent not wired")
		return
	}
	rows, err := r.bgWorkers.ListAll(ctx)
	if err != nil {
		r.log.Warn("reconcile: skipping background workers pass — workers unreadable", "err", err)
		return
	}
	contained, err := r.accountContainments.ListAll(ctx)
	if err != nil {
		r.log.Warn("reconcile: skipping background workers pass — containments unreadable", "err", err)
		return
	}
	cronHeld := map[string]bool{}
	for _, c := range contained {
		if c.Cron {
			cronHeld[c.UserID] = true
		}
	}
	units, listErr := r.workerUnitsOnHost(ctx)
	if listErr != nil {
		r.log.Warn("reconcile: background workers: host list failed — no unit is removed this pass", "err", listErr)
	}
	unitOwner := make(map[string]string, len(units))
	for _, u := range units {
		unitOwner[u.JobID] = u.Username
	}

	d := workerops.Deps{
		Users: r.users, Packages: r.packages, Workers: r.bgWorkers, SSOKey: r.bgWorkerKey,
		Agent: r.agent, Containments: r.accountContainments,
	}
	byUser := map[string][]*models.BackgroundWorker{}
	hasRow := make(map[string]bool, len(rows))
	for _, w := range rows {
		byUser[w.UserID] = append(byUser[w.UserID], w)
		hasRow[w.ID] = true
	}

	applied, removed := 0, 0
	for userID, userRows := range byUser {
		u, username, err := workerops.Owner(ctx, d, userID)
		if err != nil {
			r.log.Warn("reconcile: skipping background workers — owner missing or unreadable", "user_id", userID, "err", err)
			continue
		}
		st := workerops.OwnerState{
			Username:   username,
			Held:       u.Suspended || cronHeld[userID],
			AllowShell: cronops.ShellPolicy(ctx, r.users, r.packages, userID, false).ShellScripts,
		}
		// Stop every worker of a held account at once, before the rows: a
		// release since the read above is re-checked under the account lock.
		if st.Held {
			if err := workerops.HoldAllIfHeld(ctx, d, userID, username); err != nil {
				r.log.Warn("reconcile: background workers: stopping all of a held account's workers failed", "user_id", userID, "err", err)
			}
		}
		for _, w := range userRows {
			// A failed list leaves "is it on the host" unknown: only a change
			// in the params sends then.
			onHost := listErr != nil
			if listErr == nil {
				owner, listed := unitOwner[w.ID]
				onHost = listed
				if listed && owner != username {
					if !r.removeWorkerUnit(ctx, w.ID, owner, "owner changed") {
						continue
					}
					removed++
					onHost = false
				}
			}
			did, err := workerops.Converge(ctx, d, w, st, onHost)
			if err != nil {
				r.log.Warn("reconcile: background worker apply failed", "job_id", w.ID, "err", err)
				continue
			}
			if did {
				applied++
			}
		}
	}

	if listErr == nil {
		for _, u := range units {
			if hasRow[u.JobID] {
				continue
			}
			// A worker created since the rows were read keeps its unit.
			if _, err := r.bgWorkers.FindByID(ctx, u.JobID); err == nil {
				continue
			} else if !errors.Is(err, repository.ErrNotFound) {
				r.log.Warn("reconcile: background worker orphan: look up worker", "job_id", u.JobID, "err", err)
				continue
			}
			if r.removeWorkerUnit(ctx, u.JobID, u.Username, "no row") {
				removed++
			}
		}
	}

	if applied == 0 && removed == 0 {
		r.log.Debug("reconcile: background workers pass complete (no-op)")
	} else {
		r.log.Info("reconcile: background workers pass complete", "applied", applied, "removed", removed)
	}
}

// workerUnitsOnHost asks the agent for every worker unit and its owner.
func (r *Reconciler) workerUnitsOnHost(ctx context.Context) ([]agentwire.WorkerUnit, error) {
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := r.agent.Call(agentCtx, "worker.list", agentwire.WorkerListParams{All: true})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Units []agentwire.WorkerUnit `json:"units"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, err
	}
	return resp.Units, nil
}

// removeWorkerUnit removes a unit as its own owner (the User= its file names)
// and forgets what was last sent for it. It reports whether the unit is gone.
func (r *Reconciler) removeWorkerUnit(ctx context.Context, jobID, owner, why string) bool {
	if owner == "" {
		r.log.Warn("reconcile: background worker unit names no owner — left alone", "job_id", jobID)
		return false
	}
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := r.agent.Call(agentCtx, "worker.remove", agentwire.WorkerJobParams{JobID: jobID, Username: owner}); err != nil {
		r.log.Warn("reconcile: background worker unit removal failed", "job_id", jobID, "reason", why, "err", err)
		return false
	}
	workerops.ForgetSent(jobID)
	r.log.Info("reconcile: removed background worker unit", "job_id", jobID, "reason", why)
	return true
}
