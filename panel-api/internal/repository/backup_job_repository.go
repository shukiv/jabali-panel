// Package repository — BackupJobRepository owns the backup_jobs table.
// Step 1 lands minimal CRUD: Create on schedule, Get for status reads,
// MarkStatus for state transitions, ListForUser for the UI list page.
// Step 6 wires the orchestrator on top; Step 8 wires the REST handlers.
//
// Schema: migration 000084 (M30 / ADR-0075).
package repository

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// BackupJobRepository is the narrow interface every consumer (orchestrator,
// REST handler, retention timer) depends on. New methods land here as the
// surface grows; do not widen ListForUser into a generic ListOptions until
// a real second caller appears.
type BackupJobRepository interface {
	Create(ctx context.Context, job *models.BackupJob) error
	Delete(ctx context.Context, id string) error
	Get(ctx context.Context, id string) (*models.BackupJob, error)
	// FindBySnapshotID returns the BACKUP job that produced the given restic
	// snapshot (GH #1044 — a restore inherits its Content so a restore of a
	// database-only backup reads "Database Restore"). Restore jobs carry no
	// snapshot, so this only ever matches the source backup. ErrNotFound when
	// no backup owns that snapshot (deleted, or a cross-host snapshot).
	FindBySnapshotID(ctx context.Context, snapshotID string) (*models.BackupJob, error)
	ListForUser(ctx context.Context, userID string, limit, offset int) ([]models.BackupJob, int64, error)
	// OldestForgettable returns the user's OLDEST account_backup that the
	// backup limit may forget, or ErrNotFound. Only finished backups (succeeded
	// or partial) qualify, never one that is queued or running, and never the
	// account's newest succeeded backup: the limit must not leave an account
	// without a restore point. A non-empty scheduleID narrows it to the
	// backups that schedule made. Owner-scoped by user_id.
	OldestForgettable(ctx context.Context, userID, scheduleID string) (*models.BackupJob, error)
	ListAll(ctx context.Context, limit, offset int) ([]models.BackupJob, int64, error)
	MarkStarted(ctx context.Context, id string) error
	MarkFinished(ctx context.Context, id, status string, snapshotID, parentSnapshot string, bytesAdded, bytesTotal uint64, manifest, warnings json.RawMessage, errText string) error
	// MarkCancelledIfActive seals a queued or running job as cancelled and
	// reports whether it did; false means the job had already ended, and its
	// real outcome is kept (GH #2245).
	MarkCancelledIfActive(ctx context.Context, id, errText string) (bool, error)

	// Queue helpers — used by the in-process dispatcher (M30.1
	// follow-up). CountByStatus + ListQueuedOldest let it cap
	// dispatches at server_settings.backup_max_concurrent_jobs.
	CountByStatus(ctx context.Context, status string) (int64, error)
	// CountRunningByDestination returns the number of status='running' jobs
	// grouped by destination id, mirroring CountByStatus('running') exactly
	// (all kinds, incl. restores). The nil/empty destination bucket is keyed by
	// "". The dispatcher uses it to cap the slots any one destination may hold
	// (JAB-362).
	CountRunningByDestination(ctx context.Context) (map[string]int, error)
	// HasPendingForTarget reports whether a queued or running backup_job already
	// exists for this (schedule, destination, user) target. The scheduler uses it
	// to skip re-enqueueing while a prior job is still pending — otherwise a
	// slow/dead destination that holds each slot for the finalizer's 4h stall
	// window lets the cadence pile unbounded duplicate jobs and starve every
	// other backup (JAB-361).
	HasPendingForTarget(ctx context.Context, scheduleID, destinationID, userID string) (bool, error)
	// HasActiveOfKind reports whether userID has a running job of kind, or
	// one queued within the last ActiveQueuedWindow. The manual backup and
	// restore starts use it to refuse a second submit while the first is
	// still pending. The finalizer's stall sweep ends running jobs; nothing
	// ends a queued one, so an older queued job no longer blocks a start.
	HasActiveOfKind(ctx context.Context, userID, kind string) (bool, error)
	ListQueuedOldest(ctx context.Context, limit int) ([]models.BackupJob, error)
	// ListRunning is the finalizer's worklist. It must query status
	// directly: paging the newest N of ALL statuses and filtering in Go
	// loses the oldest-created running jobs of a big fan-out, which then
	// wedge the queue permanently. See the method comment.
	ListRunning(ctx context.Context, limit int) ([]models.BackupJob, error)
	// CountRetainedForUser counts the user's RETAINED account backups for
	// the retention cap: kind=account_backup in a live status (queued,
	// running, succeeded, partial). Failed and cancelled attempts and
	// restores of ANY status do NOT consume the cap — counting every row
	// ever (the original behaviour) permanently ate the allowance: a tenant
	// whose early attempts failed crossed the cap without owning a single
	// snapshot, and every scheduled backup silently rejected forever
	// (GH #1045, mrlp57's "scheduled backups never fire").
	// materialising rows.
	CountRetainedForUser(ctx context.Context, userID string) (int64, error)
	// CountFinishedForUser counts the user's FINISHED account backups
	// (succeeded or partial): what the backup limit measures. Queued and
	// running ones never make the limit forget anything.
	CountFinishedForUser(ctx context.Context, userID string) (int64, error)
	// CountRetainedForSchedule counts the finished backups (succeeded or
	// partial) one schedule made of one account. A schedule with a keep rule
	// removes its own oldest to stay within the plan's limit, never its last
	// (GH #2300).
	CountRetainedForSchedule(ctx context.Context, userID, scheduleID string) (int64, error)

	// Run grouping — admin UI rolls scheduler-fired jobs under one
	// header per run_id. ListRuns aggregates jobs that share a run_id;
	// ListByRun fetches all child jobs for an expanded row;
	// ListManual streams jobs with run_id NULL (manual creates) so
	// the UI can interleave them with grouped runs.
	ListRuns(ctx context.Context, limit, offset int) ([]BackupRunSummary, int64, error)
	ListByRun(ctx context.Context, runID string) ([]models.BackupJob, error)
	ListManual(ctx context.Context, limit, offset int) ([]models.BackupJob, int64, error)

	// ListByStatusSince returns rows whose status matches AND
	// finished_at >= since. Used by the M14 backup_fail event source
	// to drain newly-failed jobs into the notification dispatcher.
	// Limit caps the scan so a wave of failures from a stuck backend
	// can't blow up memory.
	ListByStatusSince(ctx context.Context, status string, since time.Time, limit int) ([]models.BackupJob, error)
	// ListFinishedBackupsForDestination returns the account and system
	// backups on destinationID that ended with one of statuses before
	// `before`, oldest first, with only the identifying columns (no
	// manifest or warnings JSON). The retention sweep uses it to find rows
	// whose snapshots are no longer in that destination's repository. No
	// statuses, no rows.
	ListFinishedBackupsForDestination(ctx context.Context, destinationID string, statuses []string, before time.Time) ([]models.BackupJob, error)
	// ListAccountBackupsBefore returns the user's account_backup jobs
	// (kind=account_backup, status in succeeded/partial, non-empty
	// snapshot_id, created_at before cutoff), newest first, at most
	// `limit` rows (zero means no limit — callers that pass a cap use 0
	// only in tests). The malware backup-restore plan uses it to find
	// candidates per flagged path.
	ListAccountBackupsBefore(ctx context.Context, userID string, cutoff time.Time, limit int) ([]models.BackupJob, error)

	// GH #2998: background delete. Deleting a backup marks its row pending;
	// a panel worker forgets the snapshots, then drops the row.
	//
	// ListByIDs returns the rows with the given ids (missing ids are absent).
	ListByIDs(ctx context.Context, ids []string) ([]models.BackupJob, error)
	// MarkDeletePending marks the given rows in ONE statement and returns how
	// many it marked. A row that is already pending, or queued or running, is
	// left alone, so the count can be lower than len(ids).
	MarkDeletePending(ctx context.Context, ids []string, requestedBy string, now time.Time) (int64, error)
	// ListPendingDeleteDestinations returns the destination ids (NULL = "")
	// that hold pending rows due for an attempt at `now`.
	ListPendingDeleteDestinations(ctx context.Context, now time.Time) ([]string, error)
	// ListPendingDelete returns up to limit pending rows of one destination
	// (destinationID "" = the default local repo) due at `now`, oldest first.
	ListPendingDelete(ctx context.Context, destinationID string, now time.Time, limit int) ([]models.BackupJob, error)
	// DeleteForgotten drops pending rows whose snapshots are gone.
	DeleteForgotten(ctx context.Context, ids []string) error
	// RecordDeleteFailure adds one attempt to a pending row, stores the error
	// (cut to 1024) and the next attempt time, and returns the new attempt count.
	RecordDeleteFailure(ctx context.Context, id, errText string, next time.Time) (uint32, error)
	// CountPendingDelete counts the pending rows of one destination
	// (destinationID "" = the default local repo), due or not.
	CountPendingDelete(ctx context.Context, destinationID string) (int64, error)
	// CountPendingDeleteForUser counts the pending rows of one account.
	CountPendingDeleteForUser(ctx context.Context, userID string) (int64, error)
}

// BackupRunSummary aggregates one logical scheduler tick (run_id) into
// the columns the admin UI needs for its parent rows. Per-job detail
// loads on demand via ListByRun.
type BackupRunSummary struct {
	RunID       string  `json:"run_id"`
	ScheduleID  *string `json:"schedule_id,omitempty"`
	Kind        string  `json:"kind"`
	Content     string  `json:"content"`
	HasAccounts bool    `json:"has_accounts"`
	// Accounts is the number of per-account snapshots in the run (GH #502) — so
	// the UI can label a Full Server run "system + N accounts" on the collapsed
	// row instead of making the admin expand it to count.
	Accounts int `json:"accounts"`
	// UserID is the run's account when every job belongs to one (a system-only
	// run: "system"); nil for a run over several accounts. DestinationID is the
	// run's destination when every job shares one, nil when that one is the
	// implicit local repo or the jobs differ; Destinations tells those apart
	// (distinct destinations, NULL counted as local). The Admin Backups list
	// names both on the collapsed row (GH #2089).
	UserID        *string   `json:"user_id,omitempty"`
	DestinationID *string   `json:"destination_id,omitempty"`
	Destinations  int       `json:"destinations"`
	Total         int       `json:"total"`
	Succeeded     int       `json:"succeeded"`
	Failed        int       `json:"failed"`
	Running       int       `json:"running"`
	Queued        int       `json:"queued"`
	Cancelled     int       `json:"cancelled"`
	Partial       int       `json:"partial"`
	BytesAdded    uint64    `json:"bytes_added"`
	BytesTotal    uint64    `json:"bytes_total"`
	StartedAt     time.Time `json:"started_at"`
	LatestUpdated time.Time `json:"latest_updated"`
}

type backupJobRepo struct{ db *gorm.DB }

// NewBackupJobRepository returns a GORM-backed BackupJobRepository.
func NewBackupJobRepository(db *gorm.DB) BackupJobRepository {
	return &backupJobRepo{db: db}
}

func (r *backupJobRepo) Create(ctx context.Context, job *models.BackupJob) error {
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now().UTC()
	}
	if job.Status == "" {
		job.Status = models.BackupJobStatusQueued
	}
	if err := r.db.WithContext(ctx).Create(job).Error; err != nil {
		return translate(err)
	}
	return nil
}

func (r *backupJobRepo) Get(ctx context.Context, id string) (*models.BackupJob, error) {
	var out models.BackupJob
	if err := r.db.WithContext(ctx).First(&out, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}
	return &out, nil
}

// FindBySnapshotID returns the backup job that produced snapshotID. Scoped to
// backup kinds (restores carry an empty snapshot, so they never collide); when
// more than one backup shares a snapshot the oldest wins deterministically.
func (r *backupJobRepo) FindBySnapshotID(ctx context.Context, snapshotID string) (*models.BackupJob, error) {
	if snapshotID == "" {
		return nil, ErrNotFound
	}
	var out models.BackupJob
	err := r.db.WithContext(ctx).
		Where("snapshot_id = ? AND kind IN ?", snapshotID,
			[]string{models.BackupJobKindAccountBackup, models.BackupJobKindSystemBackup}).
		Order("created_at ASC").
		First(&out).Error
	if err != nil {
		return nil, translate(err)
	}
	return &out, nil
}

// Delete removes a backup job row. The restic snapshots are forgotten
// separately by the agent (backup.forget) before this is called.
func (r *backupJobRepo) Delete(ctx context.Context, id string) error {
	return translate(r.db.WithContext(ctx).Delete(&models.BackupJob{}, "id = ?", id).Error)
}

// backupJobsForUserWhere selects every backup job a user owns — all kinds and
// statuses. ListForUser (the /me/backups list) and countJobsForUser (the tenant
// sidebar badge) share it so the badge and the list total count the same rows
// (GH #2505).
const backupJobsForUserWhere = "user_id = ?"

func (r *backupJobRepo) ListForUser(ctx context.Context, userID string, limit, offset int) ([]models.BackupJob, int64, error) {
	return r.list(ctx, backupJobsForUserWhere, []any{userID}, limit, offset)
}

// OldestForgettable implements BackupJobRepository. A succeeded backup is
// forgettable only when a newer succeeded one exists (compared by created_at,
// then id); a partial one always is. The correlated EXISTS has no NULL case:
// an account with no succeeded backup has nothing to exclude.
func (r *backupJobRepo) OldestForgettable(ctx context.Context, userID, scheduleID string) (*models.BackupJob, error) {
	q := r.db.WithContext(ctx).Model(&models.BackupJob{}).
		Where("user_id = ? AND kind = ? AND status IN ? AND delete_requested_at IS NULL", userID, models.BackupJobKindAccountBackup,
			[]string{models.BackupJobStatusSucceeded, models.BackupJobStatusPartial})
	if scheduleID != "" {
		q = q.Where("schedule_id = ?", scheduleID)
	}
	var out models.BackupJob
	err := q.Where("(status <> ? OR EXISTS (SELECT 1 FROM backup_jobs newer WHERE newer.user_id = backup_jobs.user_id"+
		" AND newer.kind = ? AND newer.status = ? AND newer.delete_requested_at IS NULL"+
		" AND (newer.created_at > backup_jobs.created_at OR (newer.created_at = backup_jobs.created_at AND newer.id > backup_jobs.id))))",
		models.BackupJobStatusSucceeded, models.BackupJobKindAccountBackup, models.BackupJobStatusSucceeded).
		Order("created_at ASC, id ASC").
		First(&out).Error
	if err != nil {
		return nil, translate(err)
	}
	return &out, nil
}

// finishedForSchedule scopes to the finished account backups one schedule made
// of one account.
func (r *backupJobRepo) finishedForSchedule(ctx context.Context, userID, scheduleID string) *gorm.DB {
	return r.db.WithContext(ctx).Model(&models.BackupJob{}).
		Where("user_id = ? AND schedule_id = ? AND kind = ? AND status IN ? AND delete_requested_at IS NULL", userID, scheduleID,
			models.BackupJobKindAccountBackup,
			[]string{models.BackupJobStatusSucceeded, models.BackupJobStatusPartial})
}

func (r *backupJobRepo) CountRetainedForSchedule(ctx context.Context, userID, scheduleID string) (int64, error) {
	var n int64
	if err := r.finishedForSchedule(ctx, userID, scheduleID).Count(&n).Error; err != nil {
		return 0, translate(err)
	}
	return n, nil
}

func (r *backupJobRepo) ListAll(ctx context.Context, limit, offset int) ([]models.BackupJob, int64, error) {
	return r.list(ctx, "", nil, limit, offset)
}

func (r *backupJobRepo) list(ctx context.Context, where string, args []any, limit, offset int) ([]models.BackupJob, int64, error) {
	var (
		out   []models.BackupJob
		total int64
	)
	q := r.db.WithContext(ctx).Model(&models.BackupJob{})
	if where != "" {
		q = q.Where(where, args...)
	}
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, translate(err)
	}
	if limit <= 0 {
		limit = 50
	}
	if err := q.Order("created_at DESC").
		Limit(limit).Offset(offset).
		Find(&out).Error; err != nil {
		return nil, 0, translate(err)
	}
	return out, total, nil
}

func (r *backupJobRepo) CountByStatus(ctx context.Context, status string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&models.BackupJob{}).
		Where("status = ?", status).
		Count(&n).Error
	if err != nil {
		return 0, translate(err)
	}
	return n, nil
}

func (r *backupJobRepo) CountRunningByDestination(ctx context.Context) (map[string]int, error) {
	type row struct {
		DestinationID *string
		N             int
	}
	var rows []row
	// Same predicate as CountByStatus('running') — all kinds, incl. restores —
	// so the per-destination counts sum to the global running count the
	// dispatcher gates on. COALESCE the nullable destination_id to '' so legacy
	// rows bucket together under the "" key.
	err := r.db.WithContext(ctx).
		Model(&models.BackupJob{}).
		Select("destination_id, COUNT(*) AS n").
		Where("status = ?", models.BackupJobStatusRunning).
		Group("destination_id").
		Scan(&rows).Error
	if err != nil {
		return nil, translate(err)
	}
	out := make(map[string]int, len(rows))
	for _, r := range rows {
		key := ""
		if r.DestinationID != nil {
			key = *r.DestinationID
		}
		out[key] += r.N
	}
	return out, nil
}

func (r *backupJobRepo) HasPendingForTarget(ctx context.Context, scheduleID, destinationID, userID string) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&models.BackupJob{}).
		Where("schedule_id = ? AND destination_id = ? AND user_id = ? AND status IN ?",
			scheduleID, destinationID, userID,
			[]string{models.BackupJobStatusQueued, models.BackupJobStatusRunning}).
		Limit(1).
		Count(&n).Error
	if err != nil {
		return false, translate(err)
	}
	return n > 0, nil
}

// ActiveQueuedWindow is how long a queued job counts as pending for
// HasActiveOfKind.
const ActiveQueuedWindow = 6 * time.Hour

func (r *backupJobRepo) HasActiveOfKind(ctx context.Context, userID, kind string) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&models.BackupJob{}).
		Where("user_id = ? AND kind = ? AND (status = ? OR (status = ? AND created_at > ?))", userID, kind,
			models.BackupJobStatusRunning, models.BackupJobStatusQueued, time.Now().UTC().Add(-ActiveQueuedWindow)).
		Limit(1).
		Count(&n).Error
	if err != nil {
		return false, translate(err)
	}
	return n > 0, nil
}

// countBackupRuns returns the number of grouped backup runs — DISTINCT run_id
// among run-tagged jobs. This is the RUN denomination the Admin Backups page
// (GET /admin/backup-runs) and its sidebar badge use: a Full-Server/scheduled
// run fans out to one account_backup child per account, so counting the child
// jobs would multiply a run by its account count (GH #1784). Shared with the
// admin nav-count so the two surfaces can't drift.
func countBackupRuns(ctx context.Context, db *gorm.DB) (int64, error) {
	var n int64
	if err := db.WithContext(ctx).
		Raw(`SELECT COUNT(DISTINCT run_id) FROM backup_jobs WHERE run_id IS NOT NULL`).
		Scan(&n).Error; err != nil {
		return 0, translate(err)
	}
	return n, nil
}

// countJobsForUser counts every backup job a user owns — all kinds and
// statuses — the exact rows GET /me/backups lists (GH #2505). Shared with the
// tenant nav-count badge so the two surfaces can't drift.
func countJobsForUser(ctx context.Context, db *gorm.DB, userID string) (int64, error) {
	var n int64
	if err := db.WithContext(ctx).Model(&models.BackupJob{}).
		Where(backupJobsForUserWhere, userID).Count(&n).Error; err != nil {
		return 0, translate(err)
	}
	return n, nil
}

// countManualBackups returns the number of manual (ungrouped) backup jobs —
// run_id IS NULL — the other half of the Admin Backups page denomination,
// matching ListManual's filter (GH #1784).
func countManualBackups(ctx context.Context, db *gorm.DB) (int64, error) {
	var n int64
	if err := db.WithContext(ctx).Model(&models.BackupJob{}).
		Where("run_id IS NULL").Count(&n).Error; err != nil {
		return 0, translate(err)
	}
	return n, nil
}

func (r *backupJobRepo) ListRuns(ctx context.Context, limit, offset int) ([]BackupRunSummary, int64, error) {
	if limit <= 0 {
		limit = 50
	}
	total, err := countBackupRuns(ctx, r.db)
	if err != nil {
		return nil, 0, err
	}
	type row struct {
		RunID         string
		ScheduleID    *string
		Kind          string
		Content       string
		HasAccounts   bool
		Accounts      int
		UserID        *string
		DestinationID *string
		Destinations  int
		Total         int
		Succeeded     int
		Failed        int
		Running       int
		Queued        int
		Cancelled     int
		Partial       int
		BytesAdded    uint64
		BytesTotal    uint64
		StartedAt     time.Time
		LatestUpdated time.Time
	}
	var rows []row
	err = r.db.WithContext(ctx).Raw(`
SELECT run_id                                                             AS run_id,
       MAX(schedule_id)                                                   AS schedule_id,
       MAX(kind)                                                          AS kind,
       CASE WHEN COUNT(DISTINCT content) = 1 THEN MAX(content)
            ELSE 'full' END                                              AS content,
       SUM(kind = 'account_backup') > 0                                  AS has_accounts,
       SUM(kind = 'account_backup')                                      AS accounts,
       CASE WHEN COUNT(DISTINCT user_id) = 1 THEN MAX(user_id) END       AS user_id,
       CASE WHEN COUNT(DISTINCT COALESCE(destination_id, '')) = 1 THEN MAX(destination_id) END AS destination_id,
       COUNT(DISTINCT COALESCE(destination_id, ''))                      AS destinations,
       COUNT(*)                                                           AS total,
       SUM(status = 'succeeded')                                          AS succeeded,
       SUM(status = 'failed')                                             AS failed,
       SUM(status = 'running')                                            AS running,
       SUM(status = 'queued')                                             AS queued,
       SUM(status = 'cancelled')                                          AS cancelled,
       SUM(status = 'partial')                                            AS partial,
       SUM(bytes_added)                                                   AS bytes_added,
       SUM(bytes_total)                                                   AS bytes_total,
       MIN(created_at)                                                    AS started_at,
       GREATEST(MAX(COALESCE(finished_at, '1970-01-01')),
                MAX(COALESCE(started_at,  '1970-01-01')),
                MAX(created_at))                                          AS latest_updated
  FROM backup_jobs
 WHERE run_id IS NOT NULL
 GROUP BY run_id
 ORDER BY started_at DESC
 LIMIT ? OFFSET ?`, limit, offset).Scan(&rows).Error
	if err != nil {
		return nil, 0, translate(err)
	}
	out := make([]BackupRunSummary, 0, len(rows))
	for _, x := range rows {
		out = append(out, BackupRunSummary{
			RunID:         x.RunID,
			ScheduleID:    x.ScheduleID,
			Kind:          x.Kind,
			Content:       x.Content,
			HasAccounts:   x.HasAccounts,
			Accounts:      x.Accounts,
			UserID:        x.UserID,
			DestinationID: x.DestinationID,
			Destinations:  x.Destinations,
			Total:         x.Total,
			Succeeded:     x.Succeeded,
			Failed:        x.Failed,
			Running:       x.Running,
			Queued:        x.Queued,
			Cancelled:     x.Cancelled,
			Partial:       x.Partial,
			BytesAdded:    x.BytesAdded,
			BytesTotal:    x.BytesTotal,
			StartedAt:     x.StartedAt,
			LatestUpdated: x.LatestUpdated,
		})
	}
	return out, total, nil
}

func (r *backupJobRepo) ListByRun(ctx context.Context, runID string) ([]models.BackupJob, error) {
	var out []models.BackupJob
	err := r.db.WithContext(ctx).
		Where("run_id = ?", runID).
		Order("created_at ASC").
		Find(&out).Error
	if err != nil {
		return nil, translate(err)
	}
	return out, nil
}

func (r *backupJobRepo) ListManual(ctx context.Context, limit, offset int) ([]models.BackupJob, int64, error) {
	return r.list(ctx, "run_id IS NULL", nil, limit, offset)
}

// ListRunning returns jobs currently in `running`, oldest-started first.
//
// The finalizer MUST use this rather than filtering ListAll in memory.
// ListAll pages `created_at DESC`, while the dispatcher admits work via
// ListQueuedOldest (`created_at ASC`) — so the running jobs are the
// OLDEST-created of a fan-out batch and fall outside the newest-N page as
// soon as a schedule creates more than N jobs. Those jobs could then be
// neither finalized nor stall-timed-out: they stayed `running` forever,
// CountByStatus(running) stayed at the cap, and the whole backup queue
// deadlocked until someone edited the DB by hand.
//
// Indexed by idx_backup_jobs_status.
func (r *backupJobRepo) ListRunning(ctx context.Context, limit int) ([]models.BackupJob, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []models.BackupJob
	err := r.db.WithContext(ctx).
		Where("status = ?", models.BackupJobStatusRunning).
		Order("started_at ASC").
		Limit(limit).
		Find(&out).Error
	if err != nil {
		return nil, translate(err)
	}
	return out, nil
}

// CountRetainedForUser counts retained account backups without
// materialising rows. The
// retention cap check used ListForUser(userID, 1, 0), which runs a COUNT(*)
// AND a LIMIT 1 SELECT purely to read the total — once per (user,
// destination) pair inside the enqueue tick.
func (r *backupJobRepo) CountRetainedForUser(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&models.BackupJob{}).
		Where("user_id = ? AND kind = ? AND status IN ? AND delete_requested_at IS NULL", userID,
			models.BackupJobKindAccountBackup,
			[]string{models.BackupJobStatusQueued, models.BackupJobStatusRunning,
				models.BackupJobStatusSucceeded, models.BackupJobStatusPartial}).
		Count(&n).Error
	if err != nil {
		return 0, translate(err)
	}
	return n, nil
}

// CountFinishedForUser counts the user's succeeded and partial account backups.
func (r *backupJobRepo) CountFinishedForUser(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).
		Model(&models.BackupJob{}).
		Where("user_id = ? AND kind = ? AND status IN ? AND delete_requested_at IS NULL", userID,
			models.BackupJobKindAccountBackup,
			[]string{models.BackupJobStatusSucceeded, models.BackupJobStatusPartial}).
		Count(&n).Error
	if err != nil {
		return 0, translate(err)
	}
	return n, nil
}

func (r *backupJobRepo) ListQueuedOldest(ctx context.Context, limit int) ([]models.BackupJob, error) {
	if limit <= 0 {
		limit = 10
	}
	var out []models.BackupJob
	err := r.db.WithContext(ctx).
		Where("status = ?", models.BackupJobStatusQueued).
		Order("created_at ASC").
		Limit(limit).
		Find(&out).Error
	if err != nil {
		return nil, translate(err)
	}
	return out, nil
}

func (r *backupJobRepo) MarkStarted(ctx context.Context, id string) error {
	now := time.Now().UTC()
	res := r.db.WithContext(ctx).
		Model(&models.BackupJob{}).
		Where("id = ? AND status = ?", id, models.BackupJobStatusQueued).
		Updates(map[string]any{
			"status":     models.BackupJobStatusRunning,
			"started_at": now,
		})
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkFinished closes a job. Status must be one of succeeded/partial/
// failed/cancelled; callers are expected to pre-validate. Manifest and
// warnings are pass-through JSON so the worker can serialize whatever
// shape ADR-0075 / Step 2 finalizes.
func (r *backupJobRepo) MarkFinished(
	ctx context.Context,
	id, status string,
	snapshotID, parentSnapshot string,
	bytesAdded, bytesTotal uint64,
	manifest, warnings json.RawMessage,
	errText string,
) error {
	now := time.Now().UTC()
	updates := map[string]any{
		"status":          status,
		"finished_at":     now,
		"snapshot_id":     snapshotID,
		"parent_snapshot": parentSnapshot,
		"bytes_added":     bytesAdded,
		"bytes_total":     bytesTotal,
	}
	if len(manifest) > 0 {
		updates["manifest_json"] = manifest
	}
	if len(warnings) > 0 {
		updates["warnings_json"] = warnings
	}
	if errText != "" {
		updates["error_text"] = errText
	}
	res := r.db.WithContext(ctx).
		Model(&models.BackupJob{}).
		Where("id = ?", id).
		Updates(updates)
	if res.Error != nil {
		return translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkCancelledIfActive implements BackupJobRepository. The status guard is
// in the UPDATE itself, so a job the finalizer seals at the same moment keeps
// the finalizer's outcome.
func (r *backupJobRepo) MarkCancelledIfActive(ctx context.Context, id, errText string) (bool, error) {
	res := r.db.WithContext(ctx).
		Model(&models.BackupJob{}).
		Where("id = ? AND status IN ?", id,
			[]string{models.BackupJobStatusQueued, models.BackupJobStatusRunning}).
		Updates(map[string]any{
			"status":      models.BackupJobStatusCancelled,
			"finished_at": time.Now().UTC(),
			"error_text":  errText,
		})
	if res.Error != nil {
		return false, translate(res.Error)
	}
	return res.RowsAffected > 0, nil
}

// ListByStatusSince implements BackupJobRepository.
func (r *backupJobRepo) ListByStatusSince(ctx context.Context, status string, since time.Time, limit int) ([]models.BackupJob, error) {
	if limit <= 0 {
		limit = 200
	}
	var rows []models.BackupJob
	if err := r.db.WithContext(ctx).
		Where("status = ? AND finished_at >= ?", status, since).
		Order("finished_at ASC").
		Limit(limit).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ListFinishedBackupsForDestination implements BackupJobRepository.
func (r *backupJobRepo) ListFinishedBackupsForDestination(ctx context.Context, destinationID string, statuses []string, before time.Time) ([]models.BackupJob, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	var rows []models.BackupJob
	if err := r.db.WithContext(ctx).
		Select("id", "user_id", "destination_id", "kind", "status", "snapshot_id", "created_at", "finished_at").
		Where("destination_id = ? AND kind IN ? AND status IN ? AND COALESCE(finished_at, created_at) < ?",
			destinationID,
			[]string{models.BackupJobKindAccountBackup, models.BackupJobKindSystemBackup},
			statuses,
			before).
		Order("created_at ASC").
		Find(&rows).Error; err != nil {
		return nil, translate(err)
	}
	return rows, nil
}

// ListAccountBackupsBefore implements BackupJobRepository.
func (r *backupJobRepo) ListAccountBackupsBefore(ctx context.Context, userID string, cutoff time.Time, limit int) ([]models.BackupJob, error) {
	var rows []models.BackupJob
	q := r.db.WithContext(ctx).
		Where("user_id = ? AND kind = ? AND status IN ? AND snapshot_id != '' AND created_at < ?",
			userID, models.BackupJobKindAccountBackup,
			[]string{models.BackupJobStatusSucceeded, models.BackupJobStatusPartial},
			cutoff).
		Order("created_at DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Find(&rows).Error; err != nil {
		return nil, translate(err)
	}
	return rows, nil
}

// MarkDeletePending implements BackupJobRepository.
func (r *backupJobRepo) MarkDeletePending(ctx context.Context, ids []string, requestedBy string, now time.Time) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	upd := map[string]any{
		"delete_requested_at":    now,
		"delete_attempts":        0,
		"delete_last_error":      nil,
		"delete_next_attempt_at": nil,
	}
	if requestedBy != "" {
		upd["delete_requested_by"] = requestedBy
	}
	res := r.db.WithContext(ctx).Model(&models.BackupJob{}).
		Where("id IN ? AND delete_requested_at IS NULL AND status NOT IN ?", ids,
			[]string{models.BackupJobStatusQueued, models.BackupJobStatusRunning}).
		Updates(upd)
	if res.Error != nil {
		return 0, translate(res.Error)
	}
	return res.RowsAffected, nil
}

// destKeyCond matches a destination key: "" is the NULL (default local) bucket.
func destKeyCond(destinationID string) (string, []any) {
	if destinationID == "" {
		return "(destination_id IS NULL OR destination_id = '')", nil
	}
	return "destination_id = ?", []any{destinationID}
}

// ListPendingDeleteDestinations implements BackupJobRepository.
func (r *backupJobRepo) ListPendingDeleteDestinations(ctx context.Context, now time.Time) ([]string, error) {
	var out []string
	err := r.db.WithContext(ctx).Model(&models.BackupJob{}).
		Where("delete_requested_at IS NOT NULL AND (delete_next_attempt_at IS NULL OR delete_next_attempt_at <= ?)", now).
		Distinct().Pluck("COALESCE(destination_id, '')", &out).Error
	if err != nil {
		return nil, translate(err)
	}
	return out, nil
}

// ListPendingDelete implements BackupJobRepository.
func (r *backupJobRepo) ListPendingDelete(ctx context.Context, destinationID string, now time.Time, limit int) ([]models.BackupJob, error) {
	if limit <= 0 {
		limit = 200
	}
	cond, args := destKeyCond(destinationID)
	var out []models.BackupJob
	err := r.db.WithContext(ctx).
		Where("delete_requested_at IS NOT NULL AND (delete_next_attempt_at IS NULL OR delete_next_attempt_at <= ?)", now).
		Where(cond, args...).
		Order("delete_requested_at ASC, id ASC").Limit(limit).Find(&out).Error
	if err != nil {
		return nil, translate(err)
	}
	return out, nil
}

// DeleteForgotten implements BackupJobRepository.
func (r *backupJobRepo) DeleteForgotten(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return translate(r.db.WithContext(ctx).
		Where("id IN ? AND delete_requested_at IS NOT NULL", ids).
		Delete(&models.BackupJob{}).Error)
}

// maxDeleteErrorLen is the width of backup_jobs.delete_last_error.
const maxDeleteErrorLen = 1024

// RecordDeleteFailure implements BackupJobRepository.
func (r *backupJobRepo) RecordDeleteFailure(ctx context.Context, id, errText string, next time.Time) (uint32, error) {
	if len(errText) > maxDeleteErrorLen {
		errText = strings.ToValidUTF8(errText[:maxDeleteErrorLen], "")
	}
	res := r.db.WithContext(ctx).Model(&models.BackupJob{}).
		Where("id = ? AND delete_requested_at IS NOT NULL", id).
		Updates(map[string]any{
			"delete_attempts":        gorm.Expr("delete_attempts + 1"),
			"delete_last_error":      errText,
			"delete_next_attempt_at": next,
		})
	if res.Error != nil {
		return 0, translate(res.Error)
	}
	if res.RowsAffected == 0 {
		return 0, ErrNotFound
	}
	var attempts uint32
	if err := r.db.WithContext(ctx).Model(&models.BackupJob{}).Where("id = ?", id).
		Pluck("delete_attempts", &attempts).Error; err != nil {
		return 0, translate(err)
	}
	return attempts, nil
}

// CountPendingDelete implements BackupJobRepository.
func (r *backupJobRepo) CountPendingDelete(ctx context.Context, destinationID string) (int64, error) {
	cond, args := destKeyCond(destinationID)
	var n int64
	err := r.db.WithContext(ctx).Model(&models.BackupJob{}).
		Where("delete_requested_at IS NOT NULL").Where(cond, args...).Count(&n).Error
	return n, translate(err)
}

// CountPendingDeleteForUser implements BackupJobRepository.
func (r *backupJobRepo) CountPendingDeleteForUser(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&models.BackupJob{}).
		Where("delete_requested_at IS NOT NULL AND user_id = ?", userID).Count(&n).Error
	return n, translate(err)
}

// ListByIDs implements BackupJobRepository.
func (r *backupJobRepo) ListByIDs(ctx context.Context, ids []string) ([]models.BackupJob, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []models.BackupJob
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&out).Error; err != nil {
		return nil, translate(err)
	}
	return out, nil
}
