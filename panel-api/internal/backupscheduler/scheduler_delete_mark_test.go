package backupscheduler

// GH #2998: restic's forget takes the repository's EXCLUSIVE lock, so the
// delete worker marks a destination before it counts the running jobs and the
// Begin holders there. The dispatcher Begins before it starts a job and
// releases after the row is running (or finished), without holding the
// mutex across the dispatch. A marked destination's queued jobs stay queued
// and untouched; a backup and a forget never run on one destination together.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupdeleter"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/destlock"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func TestDispatch_QueuedJobIsNotDispatchedWhileItsDestinationIsDeleting(t *testing.T) {
	marks := &destlock.Marks{}
	unmark, _ := marks.TryMark("d1")
	var got []string
	s := &Scheduler{
		deps: Deps{
			Jobs:         &slotFakeJobs{queued: []models.BackupJob{qjob("a", "d1"), qjob("b", "d2")}},
			Destinations: &slotFakeDests{},
			Marks:        marks,
			Log:          slog.Default(),
		},
		dispatch: func(_ context.Context, j models.BackupJob) { got = append(got, j.ID) },
	}
	s.tickDispatch(context.Background())
	if len(got) != 1 || got[0] != "b" {
		t.Fatalf("dispatched %v, want only [b]: a's destination is being deleted from", got)
	}
	unmark()
	got = nil
	s.tickDispatch(context.Background())
	if len(got) != 2 {
		t.Fatalf("once the mark clears both dispatch, got %v", got)
	}
}

// interJobs is one shared view of the backup_jobs table for the scheduler and
// the delete worker.
type interJobs struct {
	repository.BackupJobRepository
	mu      sync.Mutex
	status  map[string]string // job id -> status
	dest    map[string]string
	pending map[string]bool // delete-pending job ids
}

func (f *interJobs) CountByStatus(_ context.Context, st string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, s := range f.status {
		if s == st {
			n++
		}
	}
	return n, nil
}

func (f *interJobs) CountRunningByDestination(context.Context) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for id, s := range f.status {
		if s == models.BackupJobStatusRunning {
			out[f.dest[id]]++
		}
	}
	return out, nil
}

func (f *interJobs) ListQueuedOldest(context.Context, int) ([]models.BackupJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []models.BackupJob
	for id, s := range f.status {
		if s == models.BackupJobStatusQueued {
			d := f.dest[id]
			out = append(out, models.BackupJob{ID: id, Kind: models.BackupJobKindAccountBackup, DestinationID: &d})
		}
	}
	return out, nil
}

func (f *interJobs) setStatus(id, st string) {
	f.mu.Lock()
	f.status[id] = st
	f.mu.Unlock()
}

func (f *interJobs) ListPendingDeleteDestinations(context.Context, time.Time) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for id := range f.pending {
		out = append(out, f.dest[id])
	}
	return out, nil
}

func (f *interJobs) ListPendingDelete(_ context.Context, dest string, _ time.Time, _ int) ([]models.BackupJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []models.BackupJob
	for id := range f.pending {
		if f.dest[id] == dest {
			d := dest
			out = append(out, models.BackupJob{ID: id, UserID: "u1", Kind: models.BackupJobKindAccountBackup, DestinationID: &d})
		}
	}
	return out, nil
}

func (f *interJobs) DeleteForgotten(_ context.Context, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range ids {
		delete(f.pending, id)
	}
	return nil
}

// overlapAgent records whether a forget ran while a backup was running on its
// destination.
type overlapAgent struct {
	mu         sync.Mutex
	forgetting map[string]bool
	violated   bool
	forgets    int
	jobs       *interJobs
}

func (a *overlapAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	if command != "backup.forget" {
		return json.RawMessage(`{}`), nil
	}
	p := params.(map[string]any)
	url, _ := p["repo_url"].(string)
	dest := strings.TrimPrefix(url, "/srv/")
	a.mu.Lock()
	a.forgets++
	// A dispatch that starts a backup while this flag is set is an overlap. The
	// flag stays set for the length of the "prune" with a.mu released, so a
	// dispatch running meanwhile sees it.
	a.forgetting[dest] = true
	// Any running job on the (test's single) destination at this moment is an overlap.
	run, _ := a.jobs.CountRunningByDestination(context.Background())
	if run["d1"] > 0 {
		a.violated = true
	}
	a.mu.Unlock()
	time.Sleep(10 * time.Millisecond) // the prune
	a.mu.Lock()
	a.forgetting[dest] = false
	a.mu.Unlock()
	return json.RawMessage(`{"job_ids":[],"removed":1}`), nil
}

type interDests struct {
	repository.BackupDestinationRepository
}

func (interDests) Get(context.Context, string) (*models.BackupDestination, error) {
	return &models.BackupDestination{ID: "d1", Kind: models.BackupDestinationKindLocal, Enabled: true, URL: "/srv/d1"}, nil
}

func newInter(t *testing.T) (*interJobs, *overlapAgent, *destlock.Marks, *Scheduler, *backupdeleter.Worker, *bool) {
	t.Helper()
	jobs := &interJobs{
		status:  map[string]string{"backup1": models.BackupJobStatusQueued},
		dest:    map[string]string{"backup1": "d1", "old1": "d1"},
		pending: map[string]bool{"old1": true},
	}
	marks := &destlock.Marks{}
	ag := &overlapAgent{jobs: jobs, forgetting: map[string]bool{}}
	dispatchedWhileMarked := false
	s := &Scheduler{
		deps: Deps{Jobs: jobs, Destinations: &slotFakeDests{}, Marks: marks, Log: slog.Default()},
		// dispatch is the start of the backup: the agent starts restic, then the
		// row flips to running. A forget in flight at this instant is the overlap.
		dispatch: func(_ context.Context, j models.BackupJob) {
			ag.mu.Lock()
			if ag.forgetting["d1"] {
				ag.violated = true
			}
			ag.mu.Unlock()
			jobs.setStatus(j.ID, models.BackupJobStatusRunning)
		},
	}
	w := backupdeleter.New(backupdeleter.Deps{
		Jobs: jobs, Destinations: interDests{}, Agent: ag, Marks: marks,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return jobs, ag, marks, s, w, &dispatchedWhileMarked
}

// Order 1: the worker sets its mark first. The scheduler then finds the
// destination marked and leaves the job queued until the forget ended.
func TestInterleave_WorkerMarksFirst_BackupWaitsForTheDeletion(t *testing.T) {
	jobs, ag, marks, s, w, _ := newInter(t)
	hold := make(chan struct{})
	marked := make(chan struct{})
	marks.AfterMark = func(string) { close(marked); <-hold } // between "set mark" and "count running"

	done := make(chan struct{})
	go func() { w.RunPass(context.Background()); close(done) }()
	<-marked
	s.tickDispatch(context.Background()) // the scheduler runs while the worker holds its mark
	if st := jobs.status["backup1"]; st != models.BackupJobStatusQueued {
		t.Fatalf("job is %s; a marked destination's queued job must stay queued", st)
	}
	close(hold)
	<-done
	if ag.forgets != 1 || ag.violated {
		t.Fatalf("forgets=%d violated=%v", ag.forgets, ag.violated)
	}
	marks.AfterMark = nil
	s.tickDispatch(context.Background()) // mark cleared: the backup goes
	if st := jobs.status["backup1"]; st != models.BackupJobStatusRunning {
		t.Fatalf("after the deletion the job must start, got %s", st)
	}
}

// blockDispatch makes the fake dispatch park after Begin and before it flips
// the row to running. began closes when the dispatch is parked; close(hold)
// lets it go on.
func blockDispatch(s *Scheduler) (began chan struct{}, hold chan struct{}) {
	began, hold = make(chan struct{}), make(chan struct{})
	orig := s.dispatch
	s.dispatch = func(ctx context.Context, j models.BackupJob) {
		close(began)
		<-hold
		orig(ctx, j)
	}
	return began, hold
}

// Order 2: the scheduler Begins first and is parked before it flips the job.
// A worker pass that runs to completion meanwhile sees the Begin holder
// (Active) and forgets nothing. Once the job runs the worker still forgets
// nothing; after it has ended a later pass forgets.
func TestInterleave_SchedulerChecksFirst_ForgetWaitsForTheBackup(t *testing.T) {
	jobs, ag, marks, s, w, _ := newInter(t)
	began, hold := blockDispatch(s)

	sdone := make(chan struct{})
	go func() { s.tickDispatch(context.Background()); close(sdone) }()
	<-began
	w.RunPass(context.Background()) // runs to completion while dispatch is parked
	if n := marks.Active("d1"); n != 1 {
		t.Fatalf("Active = %d, want 1 (the parked dispatch)", n)
	}
	if ag.forgets != 0 || ag.violated {
		t.Fatalf("no forget beside a dispatch in flight: forgets=%d violated=%v", ag.forgets, ag.violated)
	}
	close(hold)
	<-sdone
	if st := jobs.status["backup1"]; st != models.BackupJobStatusRunning {
		t.Fatalf("the job must be running, got %s", st)
	}
	if marks.Active("d1") != 0 {
		t.Fatal("the scheduler must release after the dispatch")
	}
	// The worker's TryMark and running count now see the running job.
	w.RunPass(context.Background())
	if ag.forgets != 0 || ag.violated {
		t.Fatalf("a forget must not run beside the running backup: forgets=%d violated=%v", ag.forgets, ag.violated)
	}
	if !jobs.pending["old1"] {
		t.Fatal("the row stays pending for a later pass")
	}
	jobs.setStatus("backup1", models.BackupJobStatusSucceeded)
	w.RunPass(context.Background())
	if ag.forgets != 1 || jobs.pending["old1"] {
		t.Fatalf("once the backup ended the deletion runs: forgets=%d pending=%v", ag.forgets, jobs.pending["old1"])
	}
}

// A slow dispatch on d1 must not hold anything another destination needs.
func TestScheduler_SlowDispatchDoesNotBlockOtherDestinations(t *testing.T) {
	_, _, marks, s, _, _ := newInter(t)
	began, hold := blockDispatch(s)
	sdone := make(chan struct{})
	go func() { s.tickDispatch(context.Background()); close(sdone) }()
	<-began
	defer func() { close(hold); <-sdone }()

	finished := make(chan struct{})
	go func() {
		if rel, err := marks.Begin("d2"); err == nil {
			rel()
		}
		if unmark, ok := marks.TryMark("d3"); ok {
			unmark()
		}
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Begin(d2) and TryMark(d3) must not wait for a dispatch on d1")
	}
}
