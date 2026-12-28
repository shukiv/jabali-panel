package backupscheduler

// Deleting the last account an admin account schedule lists must disable the
// schedule: the delete cascades the account out of the list, and an empty list
// means "every account", so the next tick would back up every tenant.

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

// lastAcctStore is one in-memory world shared by the schedule, user and job
// fakes, so deleting a user cascades out of the schedule's list like the FK.
type lastAcctStore struct {
	mu        sync.Mutex
	schedules map[string]*models.BackupSchedule
	members   map[string][]string
	users     map[string]*models.User
	jobs      []models.BackupJob
	notes     []notifications.Envelope
}

func newLastAcctStore(users ...string) *lastAcctStore {
	st := &lastAcctStore{
		schedules: map[string]*models.BackupSchedule{},
		members:   map[string][]string{},
		users:     map[string]*models.User{},
	}
	for _, id := range users {
		st.users[id] = &models.User{ID: id}
	}
	return st
}

func (st *lastAcctStore) addSchedule(id string, members ...string) {
	past := time.Now().UTC().Add(-time.Minute)
	st.schedules[id] = &models.BackupSchedule{
		ID: id, Kind: models.BackupScheduleKindAccount, CronExpr: "0 2 * * *",
		Enabled: true, NextRunAt: &past,
	}
	st.members[id] = slices.Clone(members)
}

type lastAcctSchedules struct {
	repository.BackupScheduleRepository
	st *lastAcctStore
}

func (r lastAcctSchedules) ListDue(context.Context, time.Time, int) ([]models.BackupSchedule, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	var out []models.BackupSchedule
	for _, s := range r.st.schedules {
		if s.Enabled && s.NextRunAt != nil {
			out = append(out, *s)
		}
	}
	return out, nil
}

// List is read by the clock sync; returning nothing leaves every next run alone.
func (r lastAcctSchedules) List(context.Context) ([]models.BackupSchedule, error) { return nil, nil }

func (r lastAcctSchedules) GetDestinations(context.Context, string) ([]models.BackupDestination, error) {
	return []models.BackupDestination{{ID: "local1", Kind: models.BackupDestinationKindLocal, Enabled: true, URL: "/var/backups/jabali/local1"}}, nil
}

func (r lastAcctSchedules) GetUserIDs(_ context.Context, id string) ([]string, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	return slices.Clone(r.st.members[id]), nil
}

func (r lastAcctSchedules) MarkRan(context.Context, string, time.Time, time.Time) error { return nil }

func (r lastAcctSchedules) UpdateNextRun(context.Context, string, time.Time) error { return nil }

// DisableAccountSchedulesOfLastUser mirrors the SQL: enabled admin account
// schedules whose only listed account is userID.
func (r lastAcctSchedules) DisableAccountSchedulesOfLastUser(_ context.Context, userID string) ([]models.BackupSchedule, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	var out []models.BackupSchedule
	for id, s := range r.st.schedules {
		if s.Enabled && s.UserID == nil && len(r.st.members[id]) == 1 && r.st.members[id][0] == userID {
			s.Enabled = false
			out = append(out, *s)
		}
	}
	return out, nil
}

type lastAcctUsers struct {
	repository.UserRepository
	st *lastAcctStore
}

func (r lastAcctUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	if u, ok := r.st.users[id]; ok {
		c := *u
		return &c, nil
	}
	return nil, repository.ErrNotFound
}

func (r lastAcctUsers) List(context.Context, repository.ListOptions) ([]models.User, int64, error) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	var out []models.User
	for _, u := range r.st.users {
		out = append(out, *u)
	}
	return out, int64(len(out)), nil
}

// Delete is the users row delete: backup_schedule_users cascades.
func (r lastAcctUsers) Delete(_ context.Context, id string) error {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	delete(r.st.users, id)
	for sid, m := range r.st.members {
		r.st.members[sid] = slices.DeleteFunc(m, func(u string) bool { return u == id })
	}
	return nil
}

type lastAcctJobs struct {
	repository.BackupJobRepository
	st *lastAcctStore
}

func (r lastAcctJobs) HasPendingForTarget(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (r lastAcctJobs) Create(_ context.Context, j *models.BackupJob) error {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	r.st.jobs = append(r.st.jobs, *j)
	return nil
}

type lastAcctNotify struct{ st *lastAcctStore }

func (n lastAcctNotify) Publish(_ context.Context, env notifications.Envelope) (string, error) {
	n.st.mu.Lock()
	defer n.st.mu.Unlock()
	n.st.notes = append(n.st.notes, env)
	return "id", nil
}

func (st *lastAcctStore) deleteUser(t *testing.T, id string) {
	t.Helper()
	repo := lastAcctSchedules{st: st}
	err := userops.DeleteCascade(context.Background(),
		userops.Deps{Users: lastAcctUsers{st: st}, Log: slog.Default()},
		userops.DeleteDeps{BackupSchedules: repo, Notify: lastAcctNotify{st}},
		st.users[id], "test")
	if err != nil {
		t.Fatalf("delete %s: %v", id, err)
	}
}

// tick runs one scheduler enqueue pass and returns the users that got a job.
func (st *lastAcctStore) tick() []string {
	s := &Scheduler{deps: Deps{
		Schedules: lastAcctSchedules{st: st}, Jobs: lastAcctJobs{st: st},
		Users: lastAcctUsers{st: st}, Log: slog.Default(),
	}}
	s.tickEnqueue(context.Background())
	var out []string
	for _, j := range st.jobs {
		out = append(out, j.UserID)
	}
	slices.Sort(out)
	return out
}

func TestDeleteLastAccountOfSchedule_DisablesItAndQueuesNothing(t *testing.T) {
	st := newLastAcctStore("u1", "u2", "u3")
	st.addSchedule("s1", "u1")

	st.deleteUser(t, "u1")

	if st.schedules["s1"].Enabled {
		t.Error("the schedule must be disabled once its last account is deleted")
	}
	if len(st.notes) != 1 || st.notes[0].EventKind != "backup.fail" {
		t.Fatalf("want one backup.fail notification, got %+v", st.notes)
	}
	if got := st.tick(); len(got) != 0 {
		t.Errorf("a tick queued backups for %v, want none", got)
	}
}

func TestDeleteOneOfTwoScheduleAccounts_KeepsTheOtherRunning(t *testing.T) {
	st := newLastAcctStore("u1", "u2", "u3")
	st.addSchedule("s1", "u1", "u2")

	st.deleteUser(t, "u1")

	if !st.schedules["s1"].Enabled {
		t.Error("a schedule with an account left must stay enabled")
	}
	if len(st.notes) != 0 {
		t.Errorf("no notification expected, got %+v", st.notes)
	}
	if got := st.tick(); !slices.Equal(got, []string{"u2"}) {
		t.Errorf("tick queued %v, want only [u2]", got)
	}
}

func TestDeleteAccount_EveryAccountScheduleIsUnchanged(t *testing.T) {
	st := newLastAcctStore("u1", "u2", "u3")
	st.addSchedule("s1") // empty list: created as "every account"

	st.deleteUser(t, "u1")

	if !st.schedules["s1"].Enabled || len(st.notes) != 0 {
		t.Errorf("an every-account schedule must be untouched (enabled=%v notes=%d)", st.schedules["s1"].Enabled, len(st.notes))
	}
	if got := st.tick(); !slices.Equal(got, []string{"u2", "u3"}) {
		t.Errorf("tick queued %v, want [u2 u3]", got)
	}
}
