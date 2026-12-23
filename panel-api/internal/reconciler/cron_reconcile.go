package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/cronops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/suspendops"
)

// reconcileCronJobs converges cron_jobs DB rows -> systemd-user timers on disk.
//
// Per plan section 1 step 5 / section 3 invariants:
//  1. Fetch every cron_jobs row.
//  2. Group by user_id; resolve Linux username.
//  3. Compute owned docroots (Domains.ListByUserID) once per user.
//  4. Ask the agent which jabali-cron-<id>.timer files already exist on disk.
//  5. For each enabled DB row -> cron.apply (idempotent, agent skips no-op).
//  6. For each disabled DB row -> cron.remove.
//  7. For every on-disk ID that has no DB row -> cron.remove as orphan.
//
// First agent error per user is logged and the user is skipped; the rest of the
// pass continues. Mirrors the shape of reconcileWordPressInstalls.
func (r *Reconciler) reconcileCronJobs(ctx context.Context) {
	if r.cronJobs == nil {
		return
	}
	r.log.Debug("reconcile: starting cron jobs pass")

	jobs, err := r.cronJobs.ListAll(ctx)
	if err != nil {
		r.log.Error("reconcile: failed to list cron jobs", "err", err)
		return
	}

	// An account whose cron a containment holds is kept like a suspended one.
	// A containment list that can't be read leaves this pass alone: the
	// timers stay as they are, and nothing is installed.
	containedCron := map[string]bool{}
	if r.accountContainments != nil {
		rows, err := r.accountContainments.ListAll(ctx)
		if err != nil {
			r.log.Warn("reconcile: skipping cron jobs pass — containments unreadable", "err", err)
			return
		}
		for _, row := range rows {
			if row.Cron {
				containedCron[row.UserID] = true
			}
		}
	}

	byUser := make(map[string][]*models.CronJob, 16)
	for _, job := range jobs {
		byUser[job.UserID] = append(byUser[job.UserID], job)
	}

	var applied, removed, orphans int

	for userID, userJobs := range byUser {
		u, err := r.users.FindByID(ctx, userID)
		if err == nil && u != nil && u.IsAdmin {
			a, rm := r.reconcileRootCronJobs(ctx, userID, userJobs)
			applied += a
			removed += rm
			continue
		}
		if err != nil || u == nil || u.Username == nil || *u.Username == "" {
			r.log.Warn("reconcile: skipping cron jobs — user missing or has no linux username",
				"user_id", userID, "err", err)
			continue
		}
		username := *u.Username

		docroots, domains, err := r.ownedTargetsFor(ctx, userID)
		if err != nil {
			r.log.Warn("reconcile: failed to list owned docroots for cron", "user_id", userID, "err", err)
			continue
		}

		onDisk, err := r.cronListOnDisk(ctx, userID, username)
		if err != nil {
			r.log.Error("reconcile: agent cron.list failed", "user_id", userID, "err", err)
			continue
		}

		// A job with a row is never an orphan, whatever its apply or remove
		// does this tick: a failed apply must not cost the job its timer.
		for _, job := range userJobs {
			delete(onDisk, job.ID)
		}

		// A suspended or cron-contained account's jobs run nowhere: every
		// timer comes off and none is installed, whatever its row says. The
		// rows keep their enabled flag, so the jobs come back as they were
		// once neither the suspension nor the containment holds.
		if u.Suspended || containedCron[userID] {
			for _, job := range userJobs {
				// Not counted in removed: it runs on every pass while the
				// suspension lasts, and is a no-op once the timer is gone.
				if _, err := r.cronRemoveOne(ctx, userID, username, job.ID, false); err != nil {
					r.log.Warn("reconcile: agent cron.remove (suspended owner) failed", "job_id", job.ID, "err", err)
				}
			}
			// An old root job of the account's runs from a system unit.
			for _, w := range suspendops.HoldRootCron(ctx, suspendops.Deps{Agent: r.agent}, userJobs) {
				r.log.Warn("reconcile: suspended owner's root cron", "user_id", userID, "warning", w)
			}
			n, _ := r.removeCronOrphans(ctx, userID, username, onDisk)
			orphans += n
			continue
		}

		// GH #2290: the account's own shell scripts run only while its package
		// includes SSH; without it such a job's timer comes off.
		pol := cronops.ShellPolicy(ctx, r.users, r.packages, userID, false)

		for _, job := range userJobs {
			if !job.Enabled {
				continue
			}
			if !pol.ShellScripts && cronvalidate.UsesShell(job.Command) {
				changed, err := r.cronRemoveOne(ctx, userID, username, job.ID, false)
				if err != nil {
					r.log.Warn("reconcile: agent cron.remove (shell job without SSH) failed", "job_id", job.ID, "err", err)
					continue
				}
				if changed {
					removed++
				}
				continue
			}
			changed, err := r.cronApplyOne(ctx, userID, username, job, docroots, domains, pol.ShellScripts, false)
			if err != nil {
				r.log.Error("reconcile: agent cron.apply failed", "job_id", job.ID, "err", err)
				continue
			}
			if changed {
				applied++
			}
			// Harvest the last autonomous (timer) run so the panel's
			// "Last Run" reflects scheduled fires, not just Run-now.
			r.cronHarvestLastRun(ctx, userID, username, job, false)
		}

		for _, job := range userJobs {
			if job.Enabled {
				continue
			}
			changed, err := r.cronRemoveOne(ctx, userID, username, job.ID, false)
			if err != nil {
				r.log.Warn("reconcile: agent cron.remove (disabled) failed", "job_id", job.ID, "err", err)
				continue
			}
			if changed {
				removed++
			}
		}

		n, _ := r.removeCronOrphans(ctx, userID, username, onDisk)
		orphans += n
	}
	orphans += r.sweepCronOrphans(ctx, byUser)
	orphans += r.sweepRootCronOrphans(ctx, jobs)

	// Demote to Debug when nothing changed — this fires every tick
	// (~60s) and was the dominant remaining log noise after the
	// per-tick-storm cleanup work. INFO when something actually
	// happened (apply/remove/orphan-removal) stays visible.
	if applied == 0 && removed == 0 && orphans == 0 {
		r.log.Debug("reconcile: cron jobs pass complete (no-op)",
			"applied", applied, "removed", removed, "orphans_removed", orphans)
	} else {
		r.log.Info("reconcile: cron jobs pass complete",
			"applied", applied, "removed", removed, "orphans_removed", orphans)
	}
}

func (r *Reconciler) sweepRootCronOrphans(ctx context.Context, jobs []*models.CronJob) int {
	if last := r.rootCronOrphanSweepAt.Load(); last != 0 && time.Since(time.Unix(0, last)) < cronOrphanSweepEvery {
		return 0
	}
	onDisk, err := r.cronListRootOnDisk(ctx)
	if err != nil {
		r.log.Warn("reconcile: root cron orphan sweep: agent cron.list failed", "err", err)
		return 0
	}
	keep := make(map[string]bool, len(jobs))
	for _, job := range jobs {
		keep[job.ID] = true
	}
	removed := 0
	failed := false
	for id := range onDisk {
		if keep[id] {
			continue
		}
		changed, err := r.cronRemoveOne(ctx, "", "root", id, true)
		if err != nil {
			r.log.Warn("reconcile: failed to remove orphan root cron timer", "job_id", id, "err", err)
			failed = true
			continue
		}
		r.log.Info("reconcile: removed orphan root cron timer", "job_id", id)
		if changed {
			removed++
		}
	}
	if !failed {
		r.rootCronOrphanSweepAt.Store(time.Now().UnixNano())
	}
	return removed
}

func (r *Reconciler) cronListRootOnDisk(ctx context.Context) (map[string]struct{}, error) {
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := r.agent.Call(agentCtx, "cron.list", map[string]any{"scope": "root"})
	if err != nil {
		return nil, err
	}
	var resp struct {
		UnitFiles []string `json:"unit_files"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(resp.UnitFiles))
	for _, id := range resp.UnitFiles {
		set[id] = struct{}{}
	}
	return set, nil
}

// cronOrphanSweepEvery is how often the reconciler sweeps the cron units of
// accounts with no cron rows. A var so tests can change it.
var cronOrphanSweepEvery = time.Hour

// sweepCronOrphans removes the cron units of accounts with no cron rows, which
// the loop above never visits. cron.remove used to look in the wrong
// directory (GH #273 moved the units, it did not follow), so a deleted job's
// timer kept running, and an account whose last job was deleted kept them
// all. The sweep runs on the first tick after the panel starts, then hourly;
// a pass with an error runs again on the next tick.
func (r *Reconciler) sweepCronOrphans(ctx context.Context, withRows map[string][]*models.CronJob) int {
	if last := r.cronOrphanSweptAt.Load(); last != 0 && time.Since(time.Unix(0, last)) < cronOrphanSweepEvery {
		return 0
	}
	users, _, err := r.users.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.Warn("reconcile: cron orphan sweep could not list users", "err", err)
		return 0
	}
	removed, failed := 0, false
	for _, u := range users {
		if _, ok := withRows[u.ID]; ok || u.IsAdmin || u.Username == nil || *u.Username == "" {
			continue
		}
		onDisk, err := r.cronListOnDisk(ctx, u.ID, *u.Username)
		if err != nil {
			r.log.Warn("reconcile: cron orphan sweep: agent cron.list failed", "user_id", u.ID, "err", err)
			failed = true
			continue
		}
		n, f := r.removeCronOrphans(ctx, u.ID, *u.Username, onDisk)
		removed += n
		failed = failed || f
	}
	if !failed {
		r.cronOrphanSweptAt.Store(time.Now().UnixNano())
	}
	return removed
}

// removeCronOrphans removes the account's timers that have no cron row. A job
// created since this pass read the rows keeps its timer, and so does one whose
// row cannot be looked up. failed reports any error.
func (r *Reconciler) removeCronOrphans(ctx context.Context, userID, username string, onDisk map[string]struct{}) (removed int, failed bool) {
	for jobID := range onDisk {
		if _, err := r.cronJobs.FindByID(ctx, jobID); err == nil {
			continue
		} else if !errors.Is(err, repository.ErrNotFound) {
			r.log.Warn("reconcile: cron orphan: look up job", "job_id", jobID, "err", err)
			failed = true
			continue
		}
		changed, err := r.cronRemoveOne(ctx, userID, username, jobID, false)
		if err != nil {
			r.log.Warn("reconcile: failed to clean orphan cron unit", "job_id", jobID, "err", err)
			failed = true
			continue
		}
		r.log.Info("reconcile: removed orphan cron unit", "job_id", jobID, "user_id", userID)
		if changed {
			removed++
		}
	}
	return removed, failed
}

func (r *Reconciler) ownedTargetsFor(ctx context.Context, userID string) (docroots, domainNames []string, err error) {
	if r.domains == nil {
		return nil, nil, nil
	}
	doms, _, err := r.domains.ListByUserID(ctx, userID, repository.ListOptions{Limit: 1000})
	if err != nil {
		return nil, nil, err
	}
	docroots = make([]string, 0, len(doms))
	domainNames = make([]string, 0, len(doms))
	for _, d := range doms {
		if d.DocRoot != "" {
			docroots = append(docroots, d.DocRoot)
		}
		if d.Name != "" {
			domainNames = append(domainNames, d.Name)
		}
	}
	return docroots, domainNames, nil
}

func (r *Reconciler) cronListOnDisk(ctx context.Context, userID, username string) (map[string]struct{}, error) {
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := r.agent.Call(agentCtx, "cron.list", map[string]any{
		"user_id":  userID,
		"username": username,
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		UnitFiles []string `json:"unit_files"`
	}
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(resp.UnitFiles))
	for _, id := range resp.UnitFiles {
		set[id] = struct{}{}
	}
	return set, nil
}

// cronHarvestLastRun polls the user cron's systemd service for its last
// completion (cron.status) and writes last_run_at/last_exit_code back to
// the DB — but ONLY when the systemd timestamp is newer than the stored
// value, so a recent manual Run-now (#275) isn't clobbered by an older
// scheduled-fire poll (and vice-versa). Best-effort: any failure is
// logged at Debug and the pass continues (display-only).
func (r *Reconciler) cronHarvestLastRun(ctx context.Context, userID, username string, job *models.CronJob, runAsRoot bool) {
	if r.cronJobs == nil {
		return
	}
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := r.agent.Call(agentCtx, "cron.status", map[string]any{
		"user_id":     userID,
		"username":    username,
		"job_id":      job.ID,
		"run_as_root": runAsRoot,
	})
	if err != nil {
		r.log.Debug("reconcile: cron.status failed", "job_id", job.ID, "err", err)
		return
	}
	var st struct {
		HasRun    bool   `json:"has_run"`
		LastRunAt string `json:"last_run_at"`
		ExitCode  int    `json:"exit_code"`
	}
	if jErr := json.Unmarshal(raw, &st); jErr != nil || !st.HasRun {
		return
	}
	t, pErr := time.Parse(time.RFC3339, st.LastRunAt)
	if pErr != nil {
		return
	}
	// Don't clobber a newer stored value (e.g. a Run-now that just landed).
	if job.LastRunAt != nil && !t.After(*job.LastRunAt) {
		return
	}
	if uErr := r.cronJobs.UpdateStatus(ctx, job.ID, t.UTC(), st.ExitCode, ""); uErr != nil {
		r.log.Debug("reconcile: cron.status write-back failed", "job_id", job.ID, "err", uErr)
	}
}

// cronApplyOne installs job's unit. allowShell tells the agent the account's
// package includes SSH (GH #2290); it is never set for a root job.
func (r *Reconciler) cronApplyOne(ctx context.Context, userID, username string, job *models.CronJob, docroots, domains []string, allowShell, runAsRoot bool) (bool, error) {
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := r.agent.Call(agentCtx, "cron.apply", map[string]any{
		"user_id":        userID,
		"username":       username,
		"job_id":         job.ID,
		"name":           job.Name,
		"command":        job.Command,
		"schedule":       job.Schedule,
		"owned_docroots": docroots,
		"owned_domains":  domains,
		"run_as_root":    runAsRoot,
		// GH #2290
		"allow_shell_scripts": allowShell && !runAsRoot,
	})
	return cronAgentChanged(raw), err
}

func (r *Reconciler) cronRemoveOne(ctx context.Context, userID, username, jobID string, runAsRoot bool) (bool, error) {
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := r.agent.Call(agentCtx, "cron.remove", map[string]any{
		"user_id":     userID,
		"username":    username,
		"job_id":      jobID,
		"run_as_root": runAsRoot,
	})
	return cronAgentChanged(raw), err
}

func cronAgentChanged(raw json.RawMessage) bool {
	var response struct {
		NoChange bool `json:"no_change"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return true
	}
	return !response.NoChange
}

// reconcileRootCronJobs converges an admin's root jobs (JAB-293): system
// units that run as root, so they need no Linux account of the admin's. The
// loop above skips admin owners for that reason, which left these never
// re-applied (a unit kept whatever it was first written with) and their Last
// run never harvested. Only an admin's root jobs are handled here; a root row
// owned by a tenant stays on the tenant path and never runs as root. An
// admin's other jobs stay skipped, as before.
func (r *Reconciler) reconcileRootCronJobs(ctx context.Context, userID string, jobs []*models.CronJob) (applied, removed int) {
	docroots, domains, err := r.ownedTargetsFor(ctx, userID)
	if err != nil {
		r.log.Warn("reconcile: failed to list owned docroots for root cron", "user_id", userID, "err", err)
		return 0, 0
	}
	for _, job := range jobs {
		if !job.RunAsRoot {
			continue
		}
		if !job.Enabled {
			changed, err := r.cronRemoveOne(ctx, userID, "root", job.ID, true)
			if err != nil {
				r.log.Warn("reconcile: agent cron.remove (disabled root job) failed", "job_id", job.ID, "err", err)
				continue
			}
			if changed {
				removed++
			}
			continue
		}
		changed, err := r.cronApplyOne(ctx, userID, "root", job, docroots, domains, false, true)
		if err != nil {
			r.log.Error("reconcile: agent cron.apply (root job) failed", "job_id", job.ID, "err", err)
			continue
		}
		if changed {
			applied++
		}
		r.cronHarvestLastRun(ctx, userID, "root", job, true)
	}
	return applied, removed
}
