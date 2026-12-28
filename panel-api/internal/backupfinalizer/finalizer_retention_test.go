package backupfinalizer

// The backup limit removes old backups only after a new one succeeded. When
// the finalizer seals an account backup as succeeded and the account holds
// more backups than its plan allows, it removes the oldest ones that are not
// the account's newest succeeded backup. A failed, cancelled or partial run
// removes nothing.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const (
	replySucceeded = `{"manifest_found":true,"snapshots":[{"id":"snapM","tags":["stage=manifest"]}]}`
	replyPartial   = `{"manifest_found":true,"failed_stages":["home"],"snapshots":[{"id":"snapM","tags":["stage=manifest"]}]}`
	replyFailed    = `{"job_state":"failed","error":"repository is already locked"}`
)

// retJobs holds an account's account_backup rows, oldest first, and answers the
// retention queries the way the repository does.
type retJobs struct {
	repository.BackupJobRepository
	rows    []models.BackupJob
	deleted []string
	// onMark sees each id the limit marks for the delete worker; markErr fails it.
	onMark  func(id string)
	markErr error
}

// MarkDeletePending takes the rows out of the counted set, as the real
// repository's pending marker does (GH #2998).
func (f *retJobs) MarkDeletePending(ctx context.Context, ids []string, _ string, _ time.Time) (int64, error) {
	for _, id := range ids {
		if f.onMark != nil {
			f.onMark(id)
		}
		if f.markErr != nil {
			return 0, f.markErr
		}
		_ = f.Delete(ctx, id)
	}
	return int64(len(ids)), nil
}

func inFlightOrKept(j models.BackupJob) bool {
	switch j.Status {
	case models.BackupJobStatusQueued, models.BackupJobStatusRunning,
		models.BackupJobStatusSucceeded, models.BackupJobStatusPartial:
		return true
	}
	return false
}

func isFinished(j models.BackupJob) bool {
	return j.Status == models.BackupJobStatusSucceeded || j.Status == models.BackupJobStatusPartial
}

func (f *retJobs) MarkFinished(_ context.Context, id, status string, _, _ string, _, _ uint64, _, _ json.RawMessage, _ string) error {
	for i := range f.rows {
		if f.rows[i].ID == id {
			f.rows[i].Status = status
		}
	}
	return nil
}

func (f *retJobs) CountRetainedForUser(context.Context, string) (int64, error) {
	var n int64
	for _, j := range f.rows {
		if inFlightOrKept(j) {
			n++
		}
	}
	return n, nil
}

func (f *retJobs) CountFinishedForUser(context.Context, string) (int64, error) {
	var n int64
	for _, j := range f.rows {
		if isFinished(j) {
			n++
		}
	}
	return n, nil
}

func (f *retJobs) CountRetainedForSchedule(_ context.Context, _ string, scheduleID string) (int64, error) {
	var n int64
	for _, j := range f.rows {
		if isFinished(j) && j.ScheduleID != nil && *j.ScheduleID == scheduleID {
			n++
		}
	}
	return n, nil
}

func (f *retJobs) OldestForgettable(_ context.Context, _ string, scheduleID string) (*models.BackupJob, error) {
	newest := -1
	for i, j := range f.rows {
		if j.Status == models.BackupJobStatusSucceeded {
			newest = i
		}
	}
	for i, j := range f.rows {
		if !isFinished(j) || i == newest {
			continue
		}
		if scheduleID != "" && (j.ScheduleID == nil || *j.ScheduleID != scheduleID) {
			continue
		}
		j := j
		return &j, nil
	}
	return nil, repository.ErrNotFound
}

func (f *retJobs) Delete(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	for i, j := range f.rows {
		if j.ID == id {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			break
		}
	}
	return nil
}

type retSchedules struct {
	repository.BackupScheduleRepository
	byID map[string]*models.BackupSchedule
}

func (f *retSchedules) Get(_ context.Context, id string) (*models.BackupSchedule, error) {
	if s, ok := f.byID[id]; ok {
		return s, nil
	}
	return nil, repository.ErrNotFound
}

type retUsers struct {
	repository.UserRepository
	user models.User
}

func (f *retUsers) FindByID(context.Context, string) (*models.User, error) {
	u := f.user
	return &u, nil
}

type retPackages struct {
	repository.PackageRepository
	pkg *models.HostingPackage
}

func (f *retPackages) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return f.pkg, nil
}

type retEnv struct {
	f      *Finalizer
	jobs   *retJobs
	forgot []string // ids the limit marked for deletion
	redis  *redis.Client
}

func sched(id string, keep bool) *models.BackupSchedule {
	s := &models.BackupSchedule{ID: id, Kind: models.BackupScheduleKindAccount}
	if keep {
		n := 3
		s.KeepDaily = &n
	}
	return s
}

func row(id, status, scheduleID string) models.BackupJob {
	j := models.BackupJob{ID: id, UserID: "u1", Kind: models.BackupJobKindAccountBackup, Status: status}
	if scheduleID != "" {
		sid := scheduleID
		j.ScheduleID = &sid
	}
	return j
}

func newRetEnv(t *testing.T, reply string, pkg *models.HostingPackage, schedules []*models.BackupSchedule, rows ...models.BackupJob) *retEnv {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	e := &retEnv{jobs: &retJobs{rows: rows}, redis: rdb}
	e.jobs.onMark = func(id string) { e.forgot = append(e.forgot, id) }
	byID := map[string]*models.BackupSchedule{}
	for _, s := range schedules {
		byID[s.ID] = s
	}
	pid := "pkg1"
	e.f = &Finalizer{deps: Deps{
		Jobs:      e.jobs,
		Schedules: &retSchedules{byID: byID},
		Agent:     &fakeStatusAgent{reply: reply},
		Users:     &retUsers{user: models.User{ID: "u1", PackageID: &pid}},
		Packages:  &retPackages{pkg: pkg},
		Notify:    notifications.NewQueue(rdb),
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	return e
}

// finalize seals the running job "B" and returns the notices published (one
// notice is a tenant message and an admin message).
func (e *retEnv) finalize(t *testing.T) int64 { return e.finalizeJob(t, "B") }

// finalizeJob seals the running job id and returns the notices published so far.
func (e *retEnv) finalizeJob(t *testing.T, id string) int64 {
	t.Helper()
	var b models.BackupJob
	for _, j := range e.jobs.rows {
		if j.ID == id {
			b = j
		}
	}
	e.f.checkOne(context.Background(), b)
	n, err := e.redis.XLen(context.Background(), notifications.StreamQueue).Result()
	if err != nil {
		return 0
	}
	return n / 2
}

func statusOf(e *retEnv, id string) string {
	for _, j := range e.jobs.rows {
		if j.ID == id {
			return j.Status
		}
	}
	return "(gone)"
}

var (
	prunePlanOne  = &models.HostingPackage{MaxBackups: 1, BackupRetentionPolicy: "prune"}
	rejectPlanOne = &models.HostingPackage{MaxBackups: 1, BackupRetentionPolicy: "reject"}
)

func TestCheckOne_Succeeded_PruneForgetsTheOldestAndNotifiesOnce(t *testing.T) {
	e := newRetEnv(t, replySucceeded, prunePlanOne, nil,
		row("A", models.BackupJobStatusSucceeded, ""), row("B", models.BackupJobStatusRunning, ""))

	notices := e.finalize(t)

	if len(e.forgot) != 1 || e.forgot[0] != "A" {
		t.Errorf("forgot %v, want only the oldest [A]", e.forgot)
	}
	if len(e.jobs.deleted) != 1 || e.jobs.deleted[0] != "A" || statusOf(e, "B") != models.BackupJobStatusSucceeded {
		t.Errorf("want A's row deleted and B kept succeeded; deleted=%v B=%s", e.jobs.deleted, statusOf(e, "B"))
	}
	if notices != 1 {
		t.Errorf("want one notice, got %d", notices)
	}
}

func TestCheckOne_Failed_ForgetsNothing(t *testing.T) {
	e := newRetEnv(t, replyFailed, prunePlanOne, nil,
		row("A", models.BackupJobStatusSucceeded, ""), row("B", models.BackupJobStatusRunning, ""))

	notices := e.finalize(t)

	if len(e.forgot) != 0 || len(e.jobs.deleted) != 0 || notices != 0 {
		t.Errorf("a failed backup must cost no restore point; forgot=%v deleted=%v notices=%d", e.forgot, e.jobs.deleted, notices)
	}
	if statusOf(e, "A") != models.BackupJobStatusSucceeded {
		t.Errorf("A = %s, want succeeded", statusOf(e, "A"))
	}
}

func TestCheckOne_Partial_ForgetsNothing(t *testing.T) {
	e := newRetEnv(t, replyPartial, prunePlanOne, nil,
		row("A", models.BackupJobStatusSucceeded, ""), row("B", models.BackupJobStatusRunning, ""))

	notices := e.finalize(t)

	if len(e.forgot) != 0 || len(e.jobs.deleted) != 0 || notices != 0 {
		t.Errorf("a partial backup is not a replacement; forgot=%v deleted=%v notices=%d", e.forgot, e.jobs.deleted, notices)
	}
}

// A schedule an admin made covers the account: the limit counts its backups
// too, and the oldest goes once the new one succeeded.
func TestCheckOne_Succeeded_AdminScheduleBackup_PruneForgetsTheOldest(t *testing.T) {
	e := newRetEnv(t, replySucceeded, prunePlanOne, []*models.BackupSchedule{sched("adm", false)},
		row("A", models.BackupJobStatusSucceeded, "adm"), row("B", models.BackupJobStatusRunning, "adm"))

	e.finalize(t)

	if len(e.forgot) != 1 || e.forgot[0] != "A" || statusOf(e, "B") != models.BackupJobStatusSucceeded {
		t.Errorf("forgot %v, want [A] with B kept", e.forgot)
	}
}

func TestCheckOne_Succeeded_KeepRuleScheduleUnderReject_ForgetsItsOldest(t *testing.T) {
	e := newRetEnv(t, replySucceeded, rejectPlanOne, []*models.BackupSchedule{sched("s1", true)},
		row("A", models.BackupJobStatusSucceeded, "s1"), row("B", models.BackupJobStatusRunning, "s1"))

	notices := e.finalize(t)

	if len(e.forgot) != 1 || e.forgot[0] != "A" {
		t.Errorf("forgot %v, want the schedule's oldest [A]", e.forgot)
	}
	if notices != 0 {
		t.Errorf("the schedule's own retention sends no notice; got %d", notices)
	}
}

// Never the schedule's last backup, and never another schedule's or a manual one.
func TestCheckOne_Succeeded_KeepRuleScheduleUnderReject_NeverForgetsItsLast(t *testing.T) {
	e := newRetEnv(t, replySucceeded, rejectPlanOne, []*models.BackupSchedule{sched("s1", true)},
		row("M", models.BackupJobStatusSucceeded, ""), row("B", models.BackupJobStatusRunning, "s1"))

	e.finalize(t)

	if len(e.forgot) != 0 || len(e.jobs.deleted) != 0 {
		t.Errorf("the schedule's only backup and a manual one must stay; forgot=%v deleted=%v", e.forgot, e.jobs.deleted)
	}
}

func TestCheckOne_Succeeded_RejectWithoutKeepRule_ForgetsNothing(t *testing.T) {
	e := newRetEnv(t, replySucceeded, rejectPlanOne, []*models.BackupSchedule{sched("s1", false)},
		row("A", models.BackupJobStatusSucceeded, "s1"), row("B", models.BackupJobStatusRunning, "s1"))

	e.finalize(t)

	if len(e.forgot) != 0 || len(e.jobs.deleted) != 0 {
		t.Errorf("nothing removes backups under reject without a keep rule; forgot=%v deleted=%v", e.forgot, e.jobs.deleted)
	}
}

func TestCheckOne_Succeeded_WithinTheLimit_ForgetsNothing(t *testing.T) {
	plan := &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "prune"}
	e := newRetEnv(t, replySucceeded, plan, nil,
		row("A", models.BackupJobStatusSucceeded, ""), row("B", models.BackupJobStatusRunning, ""))

	notices := e.finalize(t)

	if len(e.forgot) != 0 || notices != 0 {
		t.Errorf("forgot=%v notices=%d, want none", e.forgot, notices)
	}
}

func TestCheckOne_Succeeded_MarkError_KeepsTheRowAndSendsNoNotice(t *testing.T) {
	e := newRetEnv(t, replySucceeded, prunePlanOne, nil,
		row("A", models.BackupJobStatusSucceeded, ""), row("B", models.BackupJobStatusRunning, ""))
	e.jobs.markErr = errors.New("db is read-only")

	notices := e.finalize(t)

	if len(e.forgot) != 1 || e.forgot[0] != "A" {
		t.Errorf("want one forget attempt on [A], got %v", e.forgot)
	}
	if len(e.jobs.deleted) != 0 || notices != 0 {
		t.Errorf("a backup that could not be forgotten keeps its row and sends no notice; deleted=%v notices=%d", e.jobs.deleted, notices)
	}
	if statusOf(e, "A") != models.BackupJobStatusSucceeded || statusOf(e, "B") != models.BackupJobStatusSucceeded {
		t.Errorf("A=%s B=%s, want both succeeded", statusOf(e, "A"), statusOf(e, "B"))
	}
}

// An admin account has no plan limit.
func TestCheckOne_Succeeded_AdminAccount_ForgetsNothing(t *testing.T) {
	e := newRetEnv(t, replySucceeded, prunePlanOne, nil,
		row("A", models.BackupJobStatusSucceeded, ""), row("B", models.BackupJobStatusRunning, ""))
	e.f.deps.Users = &retUsers{user: models.User{ID: "u1", IsAdmin: true}}

	e.finalize(t)

	if len(e.forgot) != 0 {
		t.Errorf("forgot %v, want none for an admin account", e.forgot)
	}
}

var prunePlanTwo = &models.HostingPackage{MaxBackups: 2, BackupRetentionPolicy: "prune"}

// Two runs in flight next to two finished backups: each success trims only to
// the limit of finished backups, so the first landing removes one backup and
// the second landing one more.
func TestCheckOne_Succeeded_TwoRunsInFlight_EachLandingTrimsToTheFinishedLimit(t *testing.T) {
	e := newRetEnv(t, replySucceeded, prunePlanTwo, nil,
		row("A", models.BackupJobStatusSucceeded, ""), row("B", models.BackupJobStatusSucceeded, ""),
		row("J1", models.BackupJobStatusRunning, ""), row("J2", models.BackupJobStatusRunning, ""))

	e.finalizeJob(t, "J1")
	if len(e.forgot) != 1 || e.forgot[0] != "A" {
		t.Fatalf("after J1 landed forgot %v, want only [A]", e.forgot)
	}
	e.finalizeJob(t, "J2")
	if len(e.forgot) != 2 || e.forgot[1] != "B" {
		t.Errorf("after J2 landed forgot %v, want [A B]", e.forgot)
	}
}

// Both runs fail: no restore point is lost.
func TestCheckOne_Failed_TwoRunsInFlight_KeepsEveryRestorePoint(t *testing.T) {
	e := newRetEnv(t, replyFailed, prunePlanTwo, nil,
		row("A", models.BackupJobStatusSucceeded, ""), row("B", models.BackupJobStatusSucceeded, ""),
		row("J1", models.BackupJobStatusRunning, ""), row("J2", models.BackupJobStatusRunning, ""))

	e.finalizeJob(t, "J1")
	e.finalizeJob(t, "J2")
	if len(e.forgot) != 0 || len(e.jobs.deleted) != 0 {
		t.Errorf("forgot=%v deleted=%v, want nothing", e.forgot, e.jobs.deleted)
	}
	if statusOf(e, "A") != models.BackupJobStatusSucceeded || statusOf(e, "B") != models.BackupJobStatusSucceeded {
		t.Errorf("A=%s B=%s, want both kept", statusOf(e, "A"), statusOf(e, "B"))
	}
}
