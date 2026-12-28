package backupscheduler

// The backup limit removes old backups only after a new one succeeded: at the
// limit a scheduled run is queued with nothing forgotten, and the finalizer
// removes the oldest once the run has succeeded. A backup that is not the
// account's newest succeeded one may still be forgotten to bring an account
// that is over its limit back down.

import (
	"context"
	"errors"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupretention"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

var pruneOnePlan = &models.HostingPackage{MaxBackups: 1, BackupRetentionPolicy: "prune"}

func runOnce(s *Scheduler, sched models.BackupSchedule, plan *models.HostingPackage) bool {
	return s.enqueueAccountBackup(context.Background(), sched, &models.User{ID: "u1"}, plan, limitDest, "run1")
}

func TestEnqueueAccountBackup_PruneAtLimit_KeepsTheOnlyBackupUntilTheNewOneSucceeds(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{job("A", models.BackupJobStatusSucceeded)}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)

	if !runOnce(s, models.BackupSchedule{ID: "s1"}, pruneOnePlan) {
		t.Fatal("the run must be queued")
	}
	if len(jobs.deleted) != 0 || len(ag.forgets) != 0 {
		t.Errorf("A must stay until B has succeeded; deleted=%v forgets=%v", jobs.deleted, ag.forgets)
	}
	if len(jobs.created) != 1 || len(jobs.rows) != 2 {
		t.Errorf("want B queued next to A; rows: %s", describe(jobs.rows))
	}
}

// A partial backup that is not the newest succeeded one makes room; the
// succeeded one stays.
func TestEnqueueAccountBackup_PruneAtLimit_ForgetsAPartialBackupNotTheSucceededOne(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		job("A", models.BackupJobStatusSucceeded), job("B", models.BackupJobStatusPartial),
	}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)

	if !runOnce(s, models.BackupSchedule{ID: "s1"}, pruneOnePlan) {
		t.Fatal("the run must be queued")
	}
	if len(jobs.deleted) != 1 || jobs.deleted[0] != "B" {
		t.Errorf("deleted %v, want only the partial backup [B]", jobs.deleted)
	}
	if len(jobs.created) != 1 {
		t.Errorf("want C queued, created=%d", len(jobs.created))
	}
}

// A succeeded backup next to a queued run: the queued run is not counted
// against the limit, so nothing is forgotten and the next run is queued too.
// (Replaces the test that expected this run to be refused.)
func TestEnqueueAccountBackup_PruneAtLimit_QueuedRunIsNotCountedAgainstTheLimit(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		job("A", models.BackupJobStatusSucceeded), job("B", models.BackupJobStatusQueued),
	}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)

	if !runOnce(s, models.BackupSchedule{ID: "s1"}, pruneOnePlan) {
		t.Fatal("one finished backup is within the limit: the run must be queued")
	}
	if len(jobs.deleted) != 0 || len(ag.forgets) != 0 || len(jobs.created) != 1 {
		t.Errorf("nothing may be forgotten; deleted=%v forgets=%v created=%d", jobs.deleted, ag.forgets, len(jobs.created))
	}
}

// A partial backup as the newest one: finished 2 > 1, so the partial one goes
// and the older succeeded one stays. With only A, nothing is forgotten.
func TestEnqueueAccountBackup_PruneOverLimit_NewestPartialIsForgottenOlderSucceededStays(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		job("A", models.BackupJobStatusSucceeded), job("P", models.BackupJobStatusPartial),
	}}
	s := limitScheduler(jobs, &limitAgent{})
	if !runOnce(s, models.BackupSchedule{ID: "s1"}, pruneOnePlan) {
		t.Fatal("the run must be queued")
	}
	if len(jobs.deleted) != 1 || jobs.deleted[0] != "P" {
		t.Errorf("deleted %v, want only [P]", jobs.deleted)
	}
}

func TestEnqueueAccountBackup_PruneAtFinishedLimit_ForgetsNothing(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{job("A", models.BackupJobStatusSucceeded)}}
	s := limitScheduler(jobs, &limitAgent{})
	if !runOnce(s, models.BackupSchedule{ID: "s1"}, pruneOnePlan) || len(jobs.deleted) != 0 {
		t.Errorf("want queued with nothing forgotten; deleted=%v", jobs.deleted)
	}
}

// Under "reject" (no keep rule) in-flight backups still count: A succeeded and
// B queued at a limit of two refuse the next run. Unchanged by the finished-count rule.
func TestEnqueueAccountBackup_Reject_QueuedRunCountsAgainstTheLimit(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		job("A", models.BackupJobStatusSucceeded), job("B", models.BackupJobStatusQueued),
	}}
	s := limitScheduler(jobs, &limitAgent{})
	plan := &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "reject"}
	if runOnce(s, models.BackupSchedule{ID: "s1"}, plan) {
		t.Fatal("total 2 at max 2 under reject: the run must be refused")
	}
	if len(jobs.created) != 0 || len(jobs.deleted) != 0 {
		t.Errorf("nothing may change; created=%d deleted=%v", len(jobs.created), jobs.deleted)
	}
}

// The plan was lowered from 10 to 2 with ten succeeded backups: one run
// forgets at most backupretention.MaxForgetsPerCall of them, never the newest succeeded one.
func TestEnqueueAccountBackup_PlanLowered_ForgetsAtMostMaxPrunesPerCall(t *testing.T) {
	var rows []models.BackupJob
	for _, id := range []string{"b01", "b02", "b03", "b04", "b05", "b06", "b07", "b08", "b09", "b10"} {
		rows = append(rows, job(id, models.BackupJobStatusSucceeded))
	}
	jobs := &limitFakeJobs{rows: rows}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	plan := &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "prune"}

	if runOnce(s, models.BackupSchedule{ID: "s1"}, plan) {
		t.Fatal("five forgets leave the account over its limit, so this run is refused")
	}
	if len(jobs.deleted) != backupretention.MaxForgetsPerCall {
		t.Fatalf("forgot %d backups, want %d: %v", len(jobs.deleted), backupretention.MaxForgetsPerCall, jobs.deleted)
	}
	for _, id := range jobs.deleted {
		if id == "b10" {
			t.Errorf("the newest succeeded backup must never be forgotten: %v", jobs.deleted)
		}
	}
	if jobs.deleted[0] != "b01" || jobs.deleted[backupretention.MaxForgetsPerCall-1] != "b05" {
		t.Errorf("want the oldest first, got %v", jobs.deleted)
	}

	// The next run forgets what is left over, down to the limit, then queues.
	if !runOnce(s, models.BackupSchedule{ID: "s1"}, plan) {
		t.Fatal("the second run must be queued")
	}
	if len(jobs.deleted) != 8 {
		t.Errorf("forgot %d backups in all, want 8 (b01..b08): %v", len(jobs.deleted), jobs.deleted)
	}
	if len(jobs.created) != 1 {
		t.Errorf("want one queued run, created=%d", len(jobs.created))
	}
	for _, j := range jobs.rows {
		if j.ID == "b09" || j.ID == "b10" {
			continue
		}
		if j.Status != models.BackupJobStatusQueued {
			t.Errorf("%s must be gone; rows: %s", j.ID, describe(jobs.rows))
		}
	}
}

// A schedule an admin made covers an account with a limit of one under
// "prune": the backup limit counts it too, so the same order applies.
func TestEnqueueAccountBackup_AdminSchedule_PruneAtLimit_ForgetsNothingFirst(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{job("A", models.BackupJobStatusSucceeded)}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	sched := models.BackupSchedule{ID: "adm1", Kind: models.BackupScheduleKindAccount} // UserID nil: an admin's schedule

	if !runOnce(s, sched, pruneOnePlan) {
		t.Fatal("the run must be queued")
	}
	if len(jobs.deleted) != 0 || len(ag.forgets) != 0 {
		t.Errorf("A must stay until B has succeeded; deleted=%v forgets=%v", jobs.deleted, ag.forgets)
	}
	if len(jobs.created) != 1 {
		t.Errorf("want B queued, created=%d", len(jobs.created))
	}
}

// An account over its limit is brought back to the limit, not below it.
func TestEnqueueAccountBackup_PlanLowered_StopsAtTheLimit(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		job("b1", models.BackupJobStatusSucceeded), job("b2", models.BackupJobStatusSucceeded), job("b3", models.BackupJobStatusSucceeded),
	}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	plan := &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "prune"}

	if !runOnce(s, models.BackupSchedule{ID: "s1"}, plan) {
		t.Fatal("the run must be queued")
	}
	if len(jobs.deleted) != 1 || jobs.deleted[0] != "b1" {
		t.Errorf("deleted %v, want only the oldest [b1]", jobs.deleted)
	}
}

// A mark that fails keeps the row, and the run is refused.
func TestEnqueueAccountBackup_MarkFails_KeepsTheRowAndRefusesTheRun(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		job("b1", models.BackupJobStatusSucceeded), job("b2", models.BackupJobStatusSucceeded), job("b3", models.BackupJobStatusSucceeded),
	}}
	jobs.markErr = errors.New("db is read-only")
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	plan := &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "prune"}

	if runOnce(s, models.BackupSchedule{ID: "s1"}, plan) {
		t.Fatal("a backup that could not be marked must refuse the run")
	}
	if len(jobs.deleted) != 0 || len(jobs.created) != 0 {
		t.Errorf("the row must stay; deleted=%v created=%d", jobs.deleted, len(jobs.created))
	}
}

// Deleted backups the worker has not forgotten yet are bounded: a stuck worker
// must not let an account pile up storage by create-then-delete (GH #2998).
func TestEnqueueAccountBackup_TooManyPendingDeletes_RefusesTheRun(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{job("b1", models.BackupJobStatusSucceeded)}, pendingN: 4}
	s := limitScheduler(jobs, &limitAgent{})
	plan := &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "prune"}
	if runOnce(s, models.BackupSchedule{ID: "s1", UserID: strptr("u1")}, plan) {
		t.Fatal("4 pending deletes at a limit of 2 must refuse the account's own schedule")
	}
	if len(jobs.created) != 0 {
		t.Errorf("nothing may be queued, created=%d", len(jobs.created))
	}
	jobs.pendingN = 3
	if !runOnce(s, models.BackupSchedule{ID: "s1", UserID: strptr("u1")}, plan) {
		t.Fatal("below the bound the run is queued")
	}
}

// An admin's blanket schedule is not suppressed by an account's pending deletes.
func TestEnqueueAccountBackup_AdminSchedule_IgnoresPendingDeleteBound(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{job("b1", models.BackupJobStatusSucceeded)}, pendingN: 99}
	s := limitScheduler(jobs, &limitAgent{})
	plan := &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "prune"}
	// runOnce uses a schedule with no owner (an admin's).
	if !runOnce(s, models.BackupSchedule{ID: "s1"}, plan) {
		t.Fatal("an admin schedule must run whatever the account's pending deletes")
	}
}
