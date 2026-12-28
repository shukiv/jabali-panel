package backupscheduler

// GH #2300: under a plan's default "reject" policy, a scheduled run at the
// plan's backup limit was skipped. A schedule whose keep rule reached the
// limit (an account's "Days to keep" may be set up to it) then never ran
// again: the nightly sweep keeps exactly what the rule asks for, so the
// account stayed at the limit and every later run was refused. Daily
// schedules too. A schedule with a keep rule now removes its own oldest
// backup to make room, since its sweep would remove that one anyway; it never
// removes its last, and without a keep rule the run is still refused.

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// limitFakeJobs is retFakeJobs seeded with the account's retained backups,
// oldest first, each tagged with the schedule that made it ("" for a manual
// backup).
type limitFakeJobs = retFakeJobs

// limitFakePackages only has to be non-nil: the caller hands the plan in.
type limitFakePackages struct{ repository.PackageRepository }

type limitAgent struct {
	forgets []map[string]any
	err     error
}

func (a *limitAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	if command == "backup.forget" {
		a.forgets = append(a.forgets, params.(map[string]any))
		if a.err != nil {
			return nil, a.err
		}
	}
	return json.RawMessage(`{}`), nil
}

func scheduled(id, scheduleID string) models.BackupJob {
	d := "local1"
	j := models.BackupJob{ID: id, UserID: "u1", Kind: models.BackupJobKindAccountBackup,
		Status: models.BackupJobStatusSucceeded, DestinationID: &d}
	if scheduleID != "" {
		sid := scheduleID
		j.ScheduleID = &sid
	}
	return j
}

func intp(n int) *int { return &n }

// rejectPlan allows three backups and refuses new ones at the limit.
var rejectPlan = &models.HostingPackage{MaxBackups: 3, BackupRetentionPolicy: "reject"}

var limitDest = &models.BackupDestination{ID: "local1", Kind: models.BackupDestinationKindLocal, Enabled: true, URL: "/var/backups/jabali/local1"}

func limitScheduler(jobs *limitFakeJobs, ag *limitAgent) *Scheduler {
	return &Scheduler{deps: Deps{
		Jobs: jobs, Packages: limitFakePackages{}, Agent: ag, Log: slog.Default(),
		Destinations: &pruneFakeDests{dests: map[string]*models.BackupDestination{"local1": limitDest}},
	}}
}

func TestEnqueueAccountBackup_AtLimit_ScheduleWithKeepRule_RunsFirstAndRemovesNothing(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		scheduled("d1", "s1"), scheduled("d2", "s1"), scheduled("d3", "s1"),
	}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	sched := models.BackupSchedule{ID: "s1", Kind: models.BackupScheduleKindAccount, KeepDaily: intp(3)}

	if !s.enqueueAccountBackup(context.Background(), sched, &models.User{ID: "u1"}, rejectPlan, limitDest, "run1") {
		t.Fatal("a schedule with a keep rule must run at the limit")
	}
	if len(jobs.created) != 1 {
		t.Errorf("want the new backup queued, created=%d", len(jobs.created))
	}
	if len(jobs.deleted) != 0 || len(ag.forgets) != 0 {
		t.Errorf("no backup may be removed before the new one succeeded; deleted=%v forgets=%v", jobs.deleted, ag.forgets)
	}
}

// Over the limit (the plan was lowered), the schedule removes its own oldest
// backups down to the limit, then runs.
func TestEnqueueAccountBackup_OverLimit_ScheduleWithKeepRule_DropsItsOldestToTheLimit(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		scheduled("d1", "s1"), scheduled("d2", "s1"), scheduled("d3", "s1"), scheduled("d4", "s1"),
	}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	sched := models.BackupSchedule{ID: "s1", Kind: models.BackupScheduleKindAccount, KeepDaily: intp(3)}

	if !s.enqueueAccountBackup(context.Background(), sched, &models.User{ID: "u1"}, rejectPlan, limitDest, "run1") {
		t.Fatal("a schedule with a keep rule must make room and run")
	}
	if len(jobs.created) != 1 {
		t.Errorf("want the new backup queued, created=%d", len(jobs.created))
	}
	if len(jobs.deleted) != 1 || jobs.deleted[0] != "d1" {
		t.Errorf("deleted %v, want the schedule's oldest [d1]", jobs.deleted)
	}
	// GH #2998: the limit only marks the row; the delete worker runs restic.
	if len(ag.forgets) != 0 {
		t.Errorf("the enqueue must not call backup.forget, got %v", ag.forgets)
	}
}

func TestEnqueueAccountBackup_AtLimit_NoKeepRule_StillRejects(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		scheduled("d1", "s1"), scheduled("d2", "s1"), scheduled("d3", "s1"),
	}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	sched := models.BackupSchedule{ID: "s1", Kind: models.BackupScheduleKindAccount}

	if s.enqueueAccountBackup(context.Background(), sched, &models.User{ID: "u1"}, rejectPlan, limitDest, "run1") {
		t.Fatal("without a keep rule nothing removes old backups, so the run is refused")
	}
	if len(jobs.created) != 0 || len(jobs.deleted) != 0 || len(ag.forgets) != 0 {
		t.Errorf("nothing may change; created=%d deleted=%v forgets=%v", len(jobs.created), jobs.deleted, ag.forgets)
	}
}

// The limit is held by manual backups and one scheduled backup, and the
// account is over it: making room would remove the schedule's only backup, so
// the run is refused.
func TestEnqueueAccountBackup_OverLimit_NeverRemovesTheSchedulesLast(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		scheduled("m1", ""), scheduled("m2", ""), scheduled("m3", ""), scheduled("d1", "s1"),
	}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	sched := models.BackupSchedule{ID: "s1", Kind: models.BackupScheduleKindAccount, KeepDaily: intp(7)}

	if s.enqueueAccountBackup(context.Background(), sched, &models.User{ID: "u1"}, rejectPlan, limitDest, "run1") {
		t.Fatal("the run must be refused rather than remove the schedule's only backup")
	}
	if len(jobs.created) != 0 || len(jobs.deleted) != 0 || len(ag.forgets) != 0 {
		t.Errorf("nothing may change; created=%d deleted=%v forgets=%v", len(jobs.created), jobs.deleted, ag.forgets)
	}
}

// At the limit with none of the schedule's backups held, the after-success
// pass would have nothing of the schedule's to remove, so the run is refused
// rather than leave the account over the limit for good.
func TestEnqueueAccountBackup_AtLimit_KeepRuleWithoutOwnBackup_Rejects(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		scheduled("m1", ""), scheduled("m2", ""), scheduled("m3", ""),
	}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	sched := models.BackupSchedule{ID: "s1", Kind: models.BackupScheduleKindAccount, KeepDaily: intp(7)}

	if s.enqueueAccountBackup(context.Background(), sched, &models.User{ID: "u1"}, rejectPlan, limitDest, "run1") {
		t.Fatal("the run must be refused")
	}
	if len(jobs.created) != 0 || len(jobs.deleted) != 0 {
		t.Errorf("nothing may change; created=%d deleted=%v", len(jobs.created), jobs.deleted)
	}
}

// Another schedule's backups are never touched.
func TestEnqueueAccountBackup_OverLimit_LeavesOtherSchedulesAlone(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{
		scheduled("o1", "other"), scheduled("d1", "s1"), scheduled("d2", "s1"), scheduled("d3", "s1"),
	}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	sched := models.BackupSchedule{ID: "s1", Kind: models.BackupScheduleKindAccount, KeepWeekly: intp(4)}

	if !s.enqueueAccountBackup(context.Background(), sched, &models.User{ID: "u1"}, rejectPlan, limitDest, "run1") {
		t.Fatal("the schedule has three backups, so it can make room")
	}
	if len(jobs.deleted) != 1 || jobs.deleted[0] != "d1" {
		t.Errorf("deleted %v, want this schedule's oldest [d1], not another schedule's", jobs.deleted)
	}
}

func TestEnqueueAccountBackup_AtLimitPending_PruneDoesNotForget(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{scheduled("d0", "other"), scheduled("d1", "other"), scheduled("d2", "s1")}, pending: true}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	prunePlan := &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "prune"}

	if s.enqueueAccountBackup(context.Background(), models.BackupSchedule{ID: "s1"}, &models.User{ID: "u1"}, prunePlan, limitDest, "run1") {
		t.Fatal("pending target must not enqueue another job")
	}
	if len(jobs.created) != 0 || len(jobs.deleted) != 0 || len(ag.forgets) != 0 {
		t.Errorf("pending target must not prune or enqueue; created=%d deleted=%v forgets=%v", len(jobs.created), jobs.deleted, ag.forgets)
	}
}

// At the limit under "prune", the oldest backup stays until the new one has
// succeeded; the run is queued with nothing forgotten.
func TestEnqueueAccountBackup_AtLimit_PruneKeepsTheOldestUntilTheNewOneSucceeds(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{scheduled("d1", "other"), scheduled("d2", "s1")}}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)
	prunePlan := &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "prune"}

	if !s.enqueueAccountBackup(context.Background(), models.BackupSchedule{ID: "s1"}, &models.User{ID: "u1"}, prunePlan, limitDest, "run1") {
		t.Fatal("the run should be queued")
	}
	if len(jobs.created) != 1 || len(jobs.deleted) != 0 || len(ag.forgets) != 0 {
		t.Errorf("want one queued job and nothing forgotten; created=%d deleted=%v forgets=%v", len(jobs.created), jobs.deleted, ag.forgets)
	}
}

func TestEnqueueAccountBackup_OverLimitPending_KeepRuleDoesNotDropOldest(t *testing.T) {
	jobs := &limitFakeJobs{rows: []models.BackupJob{scheduled("d0", "s1"), scheduled("d1", "s1"), scheduled("d2", "s1"), scheduled("d3", "s1")}, pending: true}
	ag := &limitAgent{}
	s := limitScheduler(jobs, ag)

	if s.enqueueAccountBackup(context.Background(), models.BackupSchedule{ID: "s1", KeepDaily: intp(2)}, &models.User{ID: "u1"}, rejectPlan, limitDest, "run1") {
		t.Fatal("pending target must not enqueue another job")
	}
	if len(jobs.created) != 0 || len(jobs.deleted) != 0 || len(ag.forgets) != 0 {
		t.Errorf("pending target must not drop or enqueue; created=%d deleted=%v forgets=%v", len(jobs.created), jobs.deleted, ag.forgets)
	}
}
