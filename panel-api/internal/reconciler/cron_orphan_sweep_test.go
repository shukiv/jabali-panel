package reconciler

// Until cron.remove looked where cron.apply writes a tenant's units, deleting
// a job left its timer running. The orphan sweep only visited accounts that
// still had cron rows, so an account whose last job was deleted kept every
// leaked timer. The sweep now visits every account, on the first tick after
// the panel starts and then hourly.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// fakeCronRepo returns listed from ListAll (the pass's snapshot) while
// FindByID sees byID (the database now).
type fakeCronRepo struct {
	listed     []*models.CronJob
	byID       map[string]*models.CronJob
	listAllErr error
	// errID makes FindByID fail for that id.
	errID string
}

func (f *fakeCronRepo) Create(context.Context, *models.CronJob) error { return nil }
func (f *fakeCronRepo) FindByID(_ context.Context, id string) (*models.CronJob, error) {
	if id == f.errID {
		return nil, fmt.Errorf("db down")
	}
	if j, ok := f.byID[id]; ok {
		return j, nil
	}
	return nil, repository.ErrNotFound
}
func (f *fakeCronRepo) ListByUserID(context.Context, string) ([]*models.CronJob, error) {
	return nil, nil
}
func (f *fakeCronRepo) ListAll(context.Context) ([]*models.CronJob, error) {
	return f.listed, f.listAllErr
}
func (f *fakeCronRepo) Update(context.Context, *models.CronJob) error { return nil }
func (f *fakeCronRepo) UpdateStatus(context.Context, string, time.Time, int, string) error {
	return nil
}
func (f *fakeCronRepo) Delete(context.Context, string) error { return nil }

// cronDiskAgent holds each account's cron timers on disk and records what the
// reconciler lists and removes.
type cronDiskAgent struct {
	mu           sync.Mutex
	onDisk       map[string][]string
	listFail     map[string]bool
	rootListFail bool
	rootOnDisk   []string
	applyFail    map[string]bool
	listed       []string
	removed      []string
}

func (a *cronDiskAgent) Call(_ context.Context, method string, params interface{}) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, _ := params.(map[string]any)
	username, _ := p["username"].(string)
	switch method {
	case "cron.apply":
		if a.applyFail[username] {
			return nil, fmt.Errorf("apply refused")
		}
	case "cron.list":
		if p["scope"] == "root" {
			a.listed = append(a.listed, "$root")
			if a.rootListFail {
				return nil, fmt.Errorf("root agent down")
			}
			return json.Marshal(map[string][]string{"unit_files": a.rootOnDisk})
		}
		a.listed = append(a.listed, username)
		if a.listFail[username] {
			return nil, fmt.Errorf("agent down")
		}
		return json.Marshal(map[string][]string{"unit_files": a.onDisk[username]})
	case "cron.remove":
		jobID, _ := p["job_id"].(string)
		a.removed = append(a.removed, username+"/"+jobID)
		if p["run_as_root"] == true {
			var kept []string
			for _, id := range a.rootOnDisk {
				if id != jobID {
					kept = append(kept, id)
				}
			}
			a.rootOnDisk = kept
			break
		}
		var kept []string
		for _, id := range a.onDisk[username] {
			if id != jobID {
				kept = append(kept, id)
			}
		}
		a.onDisk[username] = kept
	}
	return nil, nil
}

func TestCronSweep_RemovesOrphanRootTimersAndKeepsRows(t *testing.T) {
	orphan, owned := "01ARZ3NDEKTSV4RRFFQ69G5FAV", "01ARZ3NDEKTSV4RRFFQ69G5FBW"
	cron := &fakeCronRepo{listed: []*models.CronJob{{ID: owned, UserID: "admin", RunAsRoot: true}}, byID: map[string]*models.CronJob{owned: {ID: owned}}}
	ag := &cronDiskAgent{onDisk: map[string][]string{}, rootOnDisk: []string{orphan, owned}}
	r := newCronSweepReconciler(ag, cron)
	r.reconcileCronJobs(context.Background())
	if got := ag.removedSorted(); fmt.Sprint(got) != fmt.Sprint([]string{"root/" + orphan}) {
		t.Fatalf("removed %v", got)
	}
}

func TestCronSweep_DoesNotListOrRemoveRootWhenListAllFails(t *testing.T) {
	cron := &fakeCronRepo{listAllErr: fmt.Errorf("db down")}
	ag := &cronDiskAgent{rootOnDisk: []string{"01ARZ3NDEKTSV4RRFFQ69G5FAV"}}
	r := newCronSweepReconciler(ag, cron)
	r.reconcileCronJobs(context.Background())
	if ag.listedCount("$root") != 0 || len(ag.removedSorted()) != 0 {
		t.Fatalf("root sweep ran after ListAll failure: listed=%v removed=%v", ag.listed, ag.removed)
	}
}

func TestCronSweep_DoesNotRemoveRootWhenRootListFails(t *testing.T) {
	cron := &fakeCronRepo{byID: map[string]*models.CronJob{}}
	ag := &cronDiskAgent{rootListFail: true, rootOnDisk: []string{"01ARZ3NDEKTSV4RRFFQ69G5FAV"}}
	r := newCronSweepReconciler(ag, cron)
	r.reconcileCronJobs(context.Background())
	if len(ag.removedSorted()) != 0 {
		t.Fatalf("removed root timers after failed list: %v", ag.removed)
	}
}

func (a *cronDiskAgent) listedCount(username string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, u := range a.listed {
		if u == username {
			n++
		}
	}
	return n
}

func (a *cronDiskAgent) removedSorted() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := append([]string(nil), a.removed...)
	sort.Strings(out)
	return out
}

func cronSweepUser(id, username string, admin bool) *models.User {
	u := &models.User{ID: id, Email: id + "@example.com", IsAdmin: admin}
	if username != "" {
		u.Username = &username
	}
	return u
}

func newCronSweepReconciler(ag *cronDiskAgent, cron *fakeCronRepo, users ...*models.User) *Reconciler {
	repo := &fakeUserRepo{users: map[string]*models.User{}}
	for _, u := range users {
		repo.users[u.ID] = u
	}
	return New(&fakeDomainRepo{}, repo, ag, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{Interval: time.Second}).
		WithCronJobs(cron)
}

func TestCronSweep_RemovesLeakedTimersOfAccountsWithNoJobsLeft(t *testing.T) {
	aliceJob := &models.CronJob{ID: "01JOBALICE0000000000000000", UserID: "u-alice", Enabled: true}
	// Created after this pass read the cron rows.
	aliceNew := &models.CronJob{ID: "01JOBALICENEW0000000000000", UserID: "u-alice", Enabled: true}
	erinJob := &models.CronJob{ID: "01JOBERINNEW00000000000000", UserID: "u-erin", Enabled: true}
	cron := &fakeCronRepo{
		listed: []*models.CronJob{aliceJob},
		byID:   map[string]*models.CronJob{aliceJob.ID: aliceJob, aliceNew.ID: aliceNew, erinJob.ID: erinJob},
	}
	ag := &cronDiskAgent{onDisk: map[string][]string{
		"alice": {aliceJob.ID, aliceNew.ID, "01JOBALICEGONE000000000000"},
		"bob":   {"01JOBBOBGONE10000000000000", "01JOBBOBGONE20000000000000"},
		"carol": {"01JOBCAROLADMIN00000000000"},
		"erin":  {erinJob.ID},
	}}
	r := newCronSweepReconciler(ag, cron,
		cronSweepUser("u-alice", "alice", false),
		cronSweepUser("u-bob", "bob", false),    // every job deleted
		cronSweepUser("u-carol", "carol", true), // an admin
		cronSweepUser("u-dave", "", false),      // no Linux account
		cronSweepUser("u-erin", "erin", false))

	r.reconcileCronJobs(context.Background())

	want := []string{"alice/01JOBALICEGONE000000000000", "bob/01JOBBOBGONE10000000000000", "bob/01JOBBOBGONE20000000000000"}
	if got := ag.removedSorted(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("removed %v, want %v", got, want)
	}
	if ag.listedCount("carol") != 0 || ag.listedCount("") != 0 {
		t.Errorf("listed an admin or an account without a Linux username: %v", ag.listed)
	}
	if n := ag.listedCount("alice"); n != 1 {
		t.Errorf("alice, who has cron rows, listed %d times in one tick, want once", n)
	}

	// Not again within the hour.
	r.reconcileCronJobs(context.Background())
	if n := ag.listedCount("bob"); n != 1 {
		t.Errorf("bob listed %d times over two ticks, want once", n)
	}
}

func TestCronSweep_RunsAgainOnceTheIntervalHasPassed(t *testing.T) {
	prev := cronOrphanSweepEvery
	t.Cleanup(func() { cronOrphanSweepEvery = prev })
	cronOrphanSweepEvery = 0
	cron := &fakeCronRepo{byID: map[string]*models.CronJob{}}
	ag := &cronDiskAgent{onDisk: map[string][]string{}}
	r := newCronSweepReconciler(ag, cron, cronSweepUser("u-bob", "bob", false))

	r.reconcileCronJobs(context.Background())
	ag.onDisk["bob"] = []string{"01JOBBOBLATER0000000000000"} // leaked after the first sweep
	r.reconcileCronJobs(context.Background())
	if got := ag.removedSorted(); fmt.Sprint(got) != "[bob/01JOBBOBLATER0000000000000]" {
		t.Errorf("removed %v, want the timer leaked after the first sweep", got)
	}
}

// A job whose apply fails this tick still has its row: its running timer is
// not an orphan.
func TestCronReconcile_FailedApplyKeepsTheTimer(t *testing.T) {
	job := &models.CronJob{ID: "01JOBALICE0000000000000000", UserID: "u-alice", Enabled: true}
	cron := &fakeCronRepo{listed: []*models.CronJob{job}, byID: map[string]*models.CronJob{}}
	ag := &cronDiskAgent{
		onDisk:    map[string][]string{"alice": {job.ID}},
		applyFail: map[string]bool{"alice": true},
	}
	r := newCronSweepReconciler(ag, cron, cronSweepUser("u-alice", "alice", false))

	r.reconcileCronJobs(context.Background())
	if got := ag.removedSorted(); len(got) != 0 {
		t.Errorf("removed %v after its apply failed", got)
	}
}

func TestCronReconcile_RejectingStoredScheduleKeepsEnabledJob(t *testing.T) {
	job := &models.CronJob{
		ID:       "01JOBALICE0000000000000000",
		UserID:   "u-alice",
		Enabled:  true,
		Schedule: "0 9 * *\t*",
	}
	cron := &fakeCronRepo{
		listed: []*models.CronJob{job},
		byID:   map[string]*models.CronJob{job.ID: job},
	}
	ag := &cronDiskAgent{
		onDisk:    map[string][]string{"alice": {job.ID}},
		applyFail: map[string]bool{"alice": true},
	}
	r := newCronSweepReconciler(ag, cron, cronSweepUser("u-alice", "alice", false))

	r.reconcileCronJobs(context.Background())
	if !job.Enabled {
		t.Fatal("job was disabled after cron.apply rejected its stored schedule")
	}
	if got := ag.removedSorted(); len(got) != 0 {
		t.Errorf("cron.remove called after cron.apply rejected the stored schedule: %v", got)
	}
}

func TestCronSweep_RetriesUntilAPassSucceeds(t *testing.T) {
	cron := &fakeCronRepo{byID: map[string]*models.CronJob{}}
	ag := &cronDiskAgent{
		onDisk:   map[string][]string{"bob": {"01JOBBOBGONE10000000000000"}},
		listFail: map[string]bool{"bob": true},
	}
	r := newCronSweepReconciler(ag, cron, cronSweepUser("u-bob", "bob", false))

	r.reconcileCronJobs(context.Background())
	if len(ag.removedSorted()) != 0 {
		t.Fatalf("removed %v while cron.list failed", ag.removedSorted())
	}

	ag.listFail["bob"] = false
	r.reconcileCronJobs(context.Background())
	if got := ag.removedSorted(); fmt.Sprint(got) != "[bob/01JOBBOBGONE10000000000000]" {
		t.Fatalf("after the agent came back, removed %v", got)
	}

	r.reconcileCronJobs(context.Background())
	if n := ag.listedCount("bob"); n != 2 {
		t.Errorf("bob listed %d times, want twice (the failed pass, then the clean one)", n)
	}
}

// A job the sweep cannot look up might be live: its timer stays, and the
// sweep runs again next tick.
func TestCronSweep_KeepsATimerItCannotLookUp(t *testing.T) {
	cron := &fakeCronRepo{byID: map[string]*models.CronJob{}, errID: "01JOBBOBUNKNOWN00000000000"}
	ag := &cronDiskAgent{onDisk: map[string][]string{"bob": {"01JOBBOBUNKNOWN00000000000"}}}
	r := newCronSweepReconciler(ag, cron, cronSweepUser("u-bob", "bob", false))

	r.reconcileCronJobs(context.Background())
	if got := ag.removedSorted(); len(got) != 0 {
		t.Errorf("removed %v without knowing whether the job exists", got)
	}
	cron.errID = ""
	r.reconcileCronJobs(context.Background())
	if n := ag.listedCount("bob"); n != 2 {
		t.Errorf("bob listed %d times, want the sweep to run again after the failed lookup", n)
	}
}
