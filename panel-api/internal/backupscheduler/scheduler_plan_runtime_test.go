package backupscheduler

// An account's own schedules follow its current plan when they run, not only
// when they are saved: a run is skipped while the plan has no backups, no
// scheduled backups, or too few schedules, and a destination whose kind the
// plan does not allow is skipped alone. Schedules an admin made (no owner) keep
// running as before.

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type rtSchedules struct {
	repository.BackupScheduleRepository
	dests        []models.BackupDestination
	userIDs      []string
	owned        []models.BackupSchedule
	nextRunCalls int
	markRanCalls int
}

func (f *rtSchedules) GetDestinations(context.Context, string) ([]models.BackupDestination, error) {
	return f.dests, nil
}
func (f *rtSchedules) GetUserIDs(context.Context, string) ([]string, error) { return f.userIDs, nil }
func (f *rtSchedules) ListForUser(context.Context, string) ([]models.BackupSchedule, error) {
	return f.owned, nil
}
func (f *rtSchedules) UpdateNextRun(context.Context, string, time.Time) error {
	f.nextRunCalls++
	return nil
}
func (f *rtSchedules) MarkRan(context.Context, string, time.Time, time.Time) error {
	f.markRanCalls++
	return nil
}

type rtUsers struct {
	repository.UserRepository
	user *models.User
}

func (f *rtUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if f.user != nil && f.user.ID == id {
		u := *f.user
		return &u, nil
	}
	return nil, repository.ErrNotFound
}

type rtPackages struct {
	repository.PackageRepository
	pkg *models.HostingPackage
	err error
}

func (f *rtPackages) FindByID(context.Context, string) (*models.HostingPackage, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.pkg, nil
}

type rtEnv struct {
	s      *Scheduler
	jobs   *retFakeJobs
	scheds *rtSchedules
}

func localDest(id string) models.BackupDestination {
	return models.BackupDestination{ID: id, Kind: models.BackupDestinationKindLocal, Enabled: true, URL: "/var/backups/jabali/" + id}
}

func sftpDest(id string) models.BackupDestination {
	return models.BackupDestination{ID: id, Kind: models.BackupDestinationKindSFTP, Enabled: true, URL: "sftp:backup@storage.example:/srv/" + id}
}

// goodPlan lets an account run up to two scheduled backups to local storage.
func goodPlan() *models.HostingPackage {
	return &models.HostingPackage{
		MaxBackups: 5, ScheduledBackupsEnabled: true, MaxBackupSchedules: 2,
		BackupRetentionPolicy: "reject", AllowedBackupDestinationKinds: "local",
	}
}

func newRTEnv(pkg *models.HostingPackage, pkgErr error, withPackage bool, dests ...models.BackupDestination) *rtEnv {
	user := &models.User{ID: "u1"}
	if withPackage {
		pid := "pkg1"
		user.PackageID = &pid
	}
	jobs := &retFakeJobs{}
	scheds := &rtSchedules{dests: dests, userIDs: []string{"u1"}}
	return &rtEnv{
		jobs: jobs, scheds: scheds,
		s: &Scheduler{deps: Deps{
			Schedules: scheds, Jobs: jobs, Users: &rtUsers{user: user},
			Packages: &rtPackages{pkg: pkg, err: pkgErr}, Log: slog.Default(),
		}},
	}
}

func ownedSchedule(id string, created time.Time) models.BackupSchedule {
	owner := "u1"
	return models.BackupSchedule{
		ID: id, Kind: models.BackupScheduleKindAccount, UserID: &owner,
		CronExpr: "0 * * * *", CreatedAt: created,
	}
}

// enqueue runs one tick of sched; the account's schedules default to just it.
func (e *rtEnv) enqueue(sched models.BackupSchedule) {
	if e.scheds.owned == nil {
		e.scheds.owned = []models.BackupSchedule{sched}
	}
	e.s.enqueue(context.Background(), sched)
}

func (e *rtEnv) assertSkipped(t *testing.T, sched models.BackupSchedule) {
	t.Helper()
	e.enqueue(sched)
	if len(e.jobs.created) != 0 {
		t.Errorf("no job may be created; got %s", describe(e.jobs.created))
	}
	if e.scheds.nextRunCalls != 1 || e.scheds.markRanCalls != 0 {
		t.Errorf("a skipped run must advance next_run_at once without marking ran; nextRun=%d markRan=%d",
			e.scheds.nextRunCalls, e.scheds.markRanCalls)
	}
}

func TestEnqueue_OwnedSchedule_NoPackage_Skips(t *testing.T) {
	e := newRTEnv(goodPlan(), nil, false, localDest("l1"))
	e.assertSkipped(t, ownedSchedule("s1", time.Now()))
}

func TestEnqueue_OwnedSchedule_PackageLookupError_Skips(t *testing.T) {
	e := newRTEnv(nil, errors.New("db down"), true, localDest("l1"))
	e.assertSkipped(t, ownedSchedule("s1", time.Now()))
}

func TestEnqueue_OwnedSchedule_BackupsOff_Skips(t *testing.T) {
	plan := goodPlan()
	plan.MaxBackups = 0
	e := newRTEnv(plan, nil, true, localDest("l1"))
	e.assertSkipped(t, ownedSchedule("s1", time.Now()))
}

func TestEnqueue_OwnedSchedule_ScheduledBackupsOff_Skips(t *testing.T) {
	plan := goodPlan()
	plan.ScheduledBackupsEnabled = false
	e := newRTEnv(plan, nil, true, localDest("l1"))
	e.assertSkipped(t, ownedSchedule("s1", time.Now()))
}

func TestEnqueue_OwnedSchedule_CountError_Skips(t *testing.T) {
	e := newRTEnv(goodPlan(), nil, true, localDest("l1"))
	e.jobs.countErr = errors.New("db down")
	e.assertSkipped(t, ownedSchedule("s1", time.Now()))
}

// A destination whose kind the plan no longer allows is skipped alone; the
// schedule's other destinations still run.
func TestEnqueue_OwnedSchedule_DestinationKindNotAllowed_SkipsOnlyThatOne(t *testing.T) {
	e := newRTEnv(goodPlan(), nil, true, localDest("l1"), sftpDest("r1"))
	e.enqueue(ownedSchedule("s1", time.Now()))
	if len(e.jobs.created) != 1 || e.jobs.created[0].DestinationID == nil || *e.jobs.created[0].DestinationID != "l1" {
		t.Fatalf("want one job to the allowed local destination, got %s", describe(e.jobs.created))
	}
	if e.scheds.markRanCalls != 1 {
		t.Errorf("the run happened, so it is marked ran; markRan=%d", e.scheds.markRanCalls)
	}
}

func TestEnqueue_OwnedSchedule_NoAllowedDestination_Skips(t *testing.T) {
	e := newRTEnv(goodPlan(), nil, true, sftpDest("r1"))
	e.assertSkipped(t, ownedSchedule("s1", time.Now()))
}

// The plan allows two schedules; the account has three. The first two by
// creation time run, the third waits for an upgrade.
func TestEnqueue_OwnedSchedule_BeyondThePlansScheduleLimit_Skips(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	s1 := ownedSchedule("s1", base)
	s2 := ownedSchedule("s2", base.Add(time.Minute))
	s3 := ownedSchedule("s3", base.Add(2*time.Minute))
	for _, sched := range []models.BackupSchedule{s1, s2} {
		e := newRTEnv(goodPlan(), nil, true, localDest("l1"))
		e.scheds.owned = []models.BackupSchedule{s3, s1, s2} // the repository does not order by creation
		e.s.enqueue(context.Background(), sched)
		if len(e.jobs.created) != 1 {
			t.Errorf("schedule %s is within the plan's limit and must run; got %s", sched.ID, describe(e.jobs.created))
		}
	}
	e := newRTEnv(goodPlan(), nil, true, localDest("l1"))
	e.scheds.owned = []models.BackupSchedule{s3, s1, s2}
	e.assertSkipped(t, s3)
}

func TestEnqueue_OwnedWindowSchedule_NoPackage_Skips(t *testing.T) {
	e := newRTEnv(goodPlan(), nil, false, localDest("l1"))
	sched := ownedSchedule("s1", time.Now())
	sched.Cadence = "hourly"
	e.scheds.owned = []models.BackupSchedule{sched}
	e.s.enqueueTenantWindow(context.Background(), sched)
	if len(e.jobs.created) != 0 {
		t.Errorf("no job may be created; got %s", describe(e.jobs.created))
	}
	if e.scheds.nextRunCalls != 1 || e.scheds.markRanCalls != 0 {
		t.Errorf("nextRun=%d markRan=%d, want 1 and 0", e.scheds.nextRunCalls, e.scheds.markRanCalls)
	}
}

// A schedule an admin made (no owner) covering an account without a plan runs
// as it always did.
func TestEnqueue_AdminSchedule_AccountWithoutPackage_StillRuns(t *testing.T) {
	e := newRTEnv(nil, nil, false, localDest("l1"))
	sched := ownedSchedule("s1", time.Now())
	sched.UserID = nil
	e.enqueue(sched)
	if len(e.jobs.created) != 1 {
		t.Fatalf("the admin schedule must still create its job; got %s", describe(e.jobs.created))
	}
	if e.scheds.markRanCalls != 1 {
		t.Errorf("markRan=%d, want 1", e.scheds.markRanCalls)
	}
}

// One tick of a schedule with two enabled destinations queues both runs. The
// first run, already queued, must not make the second forget an older backup:
// nothing has succeeded yet.
func TestEnqueue_OwnedSchedule_TwoDestinations_PruneForgetsNothingBeforeSuccess(t *testing.T) {
	plan := goodPlan()
	plan.MaxBackups = 2
	plan.BackupRetentionPolicy = "prune"
	e := newRTEnv(plan, nil, true, localDest("l1"), localDest("l2"))
	e.jobs.rows = []models.BackupJob{job("A", models.BackupJobStatusSucceeded), job("B", models.BackupJobStatusSucceeded)}

	e.enqueue(ownedSchedule("s1", time.Now()))

	if len(e.jobs.created) != 2 {
		t.Fatalf("want 2 queued jobs, got %d: %s", len(e.jobs.created), describe(e.jobs.rows))
	}
	if len(e.jobs.deleted) != 0 {
		t.Errorf("nothing may be forgotten before a run succeeded; deleted=%v", e.jobs.deleted)
	}
}
