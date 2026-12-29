// Package backupdeleter is the background worker behind backup deletion
// (GH #2998). Every delete path in the panel only marks a backup_jobs row
// delete_pending; this worker forgets and prunes the row's restic snapshots on
// the agent, then drops the row. restic's forget takes the repository's
// EXCLUSIVE lock and a prune can run for hours, so none of it can live inside
// an HTTP request.
//
// The control-plane DB is the truth: a snapshot id is never taken from a
// request, the agent lists snapshots by the job-id tag of the rows named here.
package backupdeleter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupwrapperhelpers"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/destlock"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

const (
	// backupDeleteTimeout bounds one backup.forget call: a prune of a big
	// repository legitimately runs for hours. It is derived from the worker's
	// lifecycle context, so a shutdown or standby switch cancels it sooner.
	backupDeleteTimeout = 2 * time.Hour
	// PassInterval is how often the worker looks for pending rows.
	PassInterval = 30 * time.Second
	// maxPerDestination caps the rows one destination deletes per pass.
	maxPerDestination = 200
	// maxConcurrent caps the destinations deleted at once.
	maxConcurrent = 2
	// notifyAfterAttempts is the failed attempt that raises the admin notice.
	notifyAfterAttempts = 5
	// lastErrorLimit is the width of backup_jobs.delete_last_error.
	lastErrorLimit = 1024
)

// backoff is the wait after the 1st, 2nd, 3rd and every later failed attempt.
var backoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour}

func backoffFor(attempts uint32) time.Duration {
	if int(attempts) >= len(backoff) {
		return backoff[len(backoff)-1]
	}
	return backoff[attempts]
}

// Deps is the dependency bundle passed by serve.go.
type Deps struct {
	Jobs         repository.BackupJobRepository
	Destinations repository.BackupDestinationRepository
	Settings     repository.ServerSettingsRepository
	Agent        agent.AgentInterface
	SSOKey       *ssokey.Key
	// Notify is optional: nil skips the admin notice.
	Notify *notifications.Queue
	// Marks is the destination mark shared with the scheduler and every
	// restic-starting path. nil uses destlock.Shared.
	Marks *destlock.Marks
	Log   *slog.Logger
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
}

// Worker deletes pending backups in the background.
type Worker struct {
	deps Deps

	mu      sync.Mutex
	sem     int // destinations being deleted now
	cancels map[string]context.CancelFunc
	wg      sync.WaitGroup
}

// New returns a worker, or nil when a required dependency is missing.
func New(deps Deps) *Worker {
	if deps.Jobs == nil || deps.Destinations == nil || deps.Agent == nil || deps.Log == nil {
		return nil
	}
	deps.Marks = destlock.Or(deps.Marks)
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Worker{deps: deps, cancels: map[string]context.CancelFunc{}}
}

// Start runs one pass every PassInterval until ctx is done.
func (w *Worker) Start(ctx context.Context) {
	w.deps.Log.Info("backup delete worker started", "interval", PassInterval)
	t := time.NewTicker(PassInterval)
	defer t.Stop()
	for {
		w.pass(ctx, false)
		select {
		case <-ctx.Done():
			w.wg.Wait()
			w.deps.Log.Info("backup delete worker stopped")
			return
		case <-t.C:
		}
	}
}

// RunPass runs one pass and waits for the deletions it started. Tests and the
// CLI use it.
func (w *Worker) RunPass(ctx context.Context) { w.pass(ctx, true) }

// standby reports a DR standby: its DB is a copy of the primary's, so it
// forgets nothing (same rule as the backup scheduler).
func (w *Worker) standby(ctx context.Context) bool {
	if w.deps.Settings == nil {
		return false
	}
	set, err := w.deps.Settings.Get(ctx)
	return err == nil && set != nil && set.IsStandby()
}

func (w *Worker) cancelInflight() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.cancels {
		c()
	}
}

func (w *Worker) pass(ctx context.Context, wait bool) {
	if w.standby(ctx) {
		w.cancelInflight()
		return
	}
	dests, err := w.deps.Jobs.ListPendingDeleteDestinations(ctx, w.deps.Now())
	if err != nil {
		w.deps.Log.Error("backup delete: list destinations failed", "err", err)
		return
	}
	sort.Strings(dests)
	for _, dest := range dests {
		if ctx.Err() != nil {
			break
		}
		w.mu.Lock()
		if w.sem >= maxConcurrent {
			w.mu.Unlock()
			break // the rest wait for the next pass
		}
		w.sem++
		w.mu.Unlock()
		// SET the mark first; the running-job count comes after it.
		unmark, ok := w.deps.Marks.TryMark(dest)
		if !ok {
			w.release()
			continue // already being deleted
		}
		dctx, cancel := context.WithCancel(ctx)
		w.mu.Lock()
		w.cancels[dest] = cancel
		w.mu.Unlock()
		w.wg.Add(1)
		go func(dest string) {
			defer w.wg.Done()
			defer w.release()
			defer unmark()
			defer func() {
				w.mu.Lock()
				delete(w.cancels, dest)
				w.mu.Unlock()
				cancel()
			}()
			w.deleteDestination(dctx, dest)
		}(dest)
	}
	if wait {
		w.wg.Wait()
	}
}

func (w *Worker) release() {
	w.mu.Lock()
	w.sem--
	w.mu.Unlock()
}

// busy reports whether a backup, restore or other restic user holds dest. The
// destination is marked already, so no new one can start. ORDER MATTERS: read
// Active first, the running count second. A Begin holder that is gone by the
// first read has committed its job row before it released, so the later count
// sees it; counting first would miss a job that starts in between.
func (w *Worker) busy(ctx context.Context, dest string) (bool, error) {
	if w.deps.Marks.Active(dest) > 0 {
		return true, nil
	}
	running, err := w.deps.Jobs.CountRunningByDestination(ctx)
	if err != nil {
		return false, err
	}
	return running[dest] > 0, nil
}

func (w *Worker) deleteDestination(ctx context.Context, dest string) {
	log := w.deps.Log.With("destination_id", dest)
	busy, err := w.busy(ctx, dest)
	if err != nil {
		log.Error("backup delete: count running jobs failed", "err", err)
		return
	}
	if busy {
		log.Info("backup delete: destination is busy with a running job; trying later")
		return
	}
	rows, err := w.deps.Jobs.ListPendingDelete(ctx, dest, w.deps.Now(), maxPerDestination)
	if err != nil {
		log.Error("backup delete: list pending failed", "err", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	d, err := w.loadDestination(ctx, dest)
	if err != nil {
		w.fail(ctx, rows, "load backup destination: "+err.Error())
		return
	}
	// ONE forget per destination: backup.forget picks snapshots by job-id tag,
	// so the account is no part of it, and each call is a full prune.
	removed, err := w.forget(ctx, d, rows)
	if err != nil {
		if ctx.Err() != nil {
			return // cancelled, not a failed attempt
		}
		if stuck := w.fail(ctx, rows, err.Error()); stuck > 0 {
			w.notifyStuck(ctx, d, dest, stuck)
		}
		return
	}
	jobIDs := make([]string, len(rows))
	for i := range rows {
		jobIDs[i] = rows[i].ID
	}
	if err := w.deps.Jobs.DeleteForgotten(ctx, jobIDs); err != nil {
		log.Error("backup delete: drop forgotten rows failed", "err", err)
		return
	}
	// removed is -1 when the agent's reply could not be read.
	log.Info("backup delete: batch done", "jobs", len(rows), "removed", removed)
}

// loadDestination returns the destination row; nil means the default local
// repo (a job with no destination, or whose destination is gone).
func (w *Worker) loadDestination(ctx context.Context, dest string) (*models.BackupDestination, error) {
	if dest == "" {
		return nil, nil
	}
	d, err := w.deps.Destinations.Get(ctx, dest)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%s: %w", dest, err)
	}
	return d, nil
}

// forget asks the agent to forget+prune the destination's pending jobs in one
// call. user_id is "" (the agent's batched job slot); kind is the first row's.
// It returns the number of snapshots the agent removed, or -1 when the reply
// could not be decoded (the call itself still succeeded).
func (w *Worker) forget(ctx context.Context, d *models.BackupDestination, rows []models.BackupJob) (int, error) {
	jobIDs := make([]string, len(rows))
	for i := range rows {
		jobIDs[i] = rows[i].ID
	}
	params := map[string]any{"job_ids": jobIDs, "user_id": "", "kind": rows[0].Kind}
	for k, v := range backupwrapperhelpers.DestWireParams(d) {
		params[k] = v
	}
	// Opt in: a shutdown or standby switch must end the prune call at once.
	cctx, cancel := context.WithTimeout(agent.WithCancelOnDone(ctx), backupDeleteTimeout)
	defer cancel()
	var pwFile string
	removed := -1
	call := func(passwordFile string) error {
		if passwordFile != "" {
			pwFile = passwordFile
			params["password_file"] = passwordFile
		}
		raw, err := w.deps.Agent.Call(cctx, "backup.forget", params)
		if err != nil {
			return err
		}
		var reply struct {
			Removed int `json:"removed"`
		}
		if json.Unmarshal(raw, &reply) == nil {
			removed = reply.Removed
		}
		return nil
	}
	var err error
	if d != nil {
		err = backupwrapperhelpers.WithDestPasswordFile(cctx, d, w.deps.Agent, w.deps.SSOKey, call)
	} else {
		err = call("")
	}
	if err != nil && pwFile != "" {
		err = errors.New(strings.ReplaceAll(err.Error(), pwFile, "[password-file]"))
	}
	return removed, err
}

// fail records one failed attempt on every row and returns how many rows
// reached the notice threshold on this attempt.
func (w *Worker) fail(ctx context.Context, rows []models.BackupJob, msg string) int {
	if len(msg) > lastErrorLimit {
		msg = strings.ToValidUTF8(msg[:lastErrorLimit], "")
	}
	stuck := 0
	for _, r := range rows {
		next := w.deps.Now().Add(backoffFor(r.DeleteAttempts))
		n, err := w.deps.Jobs.RecordDeleteFailure(ctx, r.ID, msg, next)
		if err != nil {
			w.deps.Log.Error("backup delete: record failure failed", "job_id", r.ID, "err", err)
			continue
		}
		if n == notifyAfterAttempts {
			stuck++
		}
	}
	w.deps.Log.Warn("backup delete failed; will retry", "rows", len(rows), "err", msg)
	return stuck
}

// notifyStuck tells the admins that backups on a destination could not be
// deleted after repeated attempts. It goes through the same queue as a failed
// backup (backup.fail); it carries no restic output.
func (w *Worker) notifyStuck(ctx context.Context, d *models.BackupDestination, dest string, count int) {
	if w.deps.Notify == nil {
		return
	}
	name := "the default local repository"
	if d != nil {
		name = d.Name
	} else if dest != "" {
		name = dest
	}
	nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, _ = w.deps.Notify.Publish(nctx, notifications.Envelope{
		EventKind: "backup.fail",
		Severity:  "critical",
		Title:     "Backup deletion keeps failing",
		Body: fmt.Sprintf("%d backup(s) on %s could not be deleted after %d attempts. They stay marked Deleting and are retried; see the backups page for the error.",
			count, name, notifyAfterAttempts),
		Deeplink: "/jabali-admin/backups",
	})
}
