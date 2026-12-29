package backupdeleter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/destlock"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

var t0 = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func ptr(s string) *string { return &s }

// fakeJobs answers the worker's queries the way the repository does: pending
// rows are those with DeleteRequestedAt set, due when next attempt is unset or
// past, per destination key ("" = NULL).
type fakeJobs struct {
	repository.BackupJobRepository
	mu      sync.Mutex
	rows    map[string]*models.BackupJob
	running map[string]int
	now     func() time.Time
	// afterCount runs inside CountRunningByDestination, after its snapshot.
	afterCount func()
	// deleteErr, when set, makes DeleteForgotten fail.
	deleteErr error
}

func newJobs(now func() time.Time, rows ...models.BackupJob) *fakeJobs {
	f := &fakeJobs{rows: map[string]*models.BackupJob{}, running: map[string]int{}, now: now}
	for i := range rows {
		r := rows[i]
		if r.DeleteRequestedAt == nil {
			ts := t0
			r.DeleteRequestedAt = &ts
		}
		f.rows[r.ID] = &r
	}
	return f
}

func dkey(j *models.BackupJob) string {
	if j.DestinationID == nil {
		return ""
	}
	return *j.DestinationID
}

func (f *fakeJobs) due(j *models.BackupJob, now time.Time) bool {
	return j.DeleteRequestedAt != nil && (j.DeleteNextAttemptAt == nil || !j.DeleteNextAttemptAt.After(now))
}

func (f *fakeJobs) ListPendingDeleteDestinations(_ context.Context, now time.Time) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, j := range f.rows {
		if f.due(j, now) && !seen[dkey(j)] {
			seen[dkey(j)] = true
			out = append(out, dkey(j))
		}
	}
	return out, nil
}

func (f *fakeJobs) ListPendingDelete(_ context.Context, dest string, now time.Time, limit int) ([]models.BackupJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []models.BackupJob
	for _, j := range f.rows {
		if f.due(j, now) && dkey(j) == dest && len(out) < limit {
			out = append(out, *j)
		}
	}
	return out, nil
}

func (f *fakeJobs) DeleteForgotten(_ context.Context, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	for _, id := range ids {
		delete(f.rows, id)
	}
	return nil
}

func (f *fakeJobs) RecordDeleteFailure(_ context.Context, id, msg string, next time.Time) (uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.rows[id]
	if !ok {
		return 0, repository.ErrNotFound
	}
	j.DeleteAttempts++
	j.DeleteLastError = &msg
	n := next
	j.DeleteNextAttemptAt = &n
	return j.DeleteAttempts, nil
}

func (f *fakeJobs) CountRunningByDestination(context.Context) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for k, v := range f.running {
		out[k] = v
	}
	if f.afterCount != nil {
		defer f.afterCount()
	}
	return out, nil
}

func (f *fakeJobs) get(id string) (models.BackupJob, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.rows[id]
	if !ok {
		return models.BackupJob{}, false
	}
	return *j, true
}

type fakeDests struct {
	repository.BackupDestinationRepository
	dests map[string]*models.BackupDestination
	err   error
}

func (f *fakeDests) Get(_ context.Context, id string) (*models.BackupDestination, error) {
	if f.err != nil {
		return nil, f.err
	}
	if d, ok := f.dests[id]; ok {
		return d, nil
	}
	return nil, repository.ErrNotFound
}

const pwFile = "/run/jabali/restic-pw/test"

// fakeAgent records backup.forget calls (params and the context deadline) and
// answers the password tempfile write like the agent does.
type fakeAgent struct {
	mu       sync.Mutex
	forgets  []map[string]any
	deadline []time.Time
	err      error
	removed  int
	// onForget, when set, runs inside the call (it may block on ctx).
	onForget func(ctx context.Context, params map[string]any) error
}

func (a *fakeAgent) Call(ctx context.Context, command string, params any) (json.RawMessage, error) {
	switch command {
	case "backup.repo.password.write_temp":
		return json.RawMessage(`{"path":"` + pwFile + `"}`), nil
	case "backup.forget":
		p := params.(map[string]any)
		a.mu.Lock()
		a.forgets = append(a.forgets, p)
		dl, _ := ctx.Deadline()
		a.deadline = append(a.deadline, dl)
		fn, err, removed := a.onForget, a.err, a.removed
		a.mu.Unlock()
		if fn != nil {
			if ferr := fn(ctx, p); ferr != nil {
				return nil, ferr
			}
		}
		if err != nil {
			return nil, err
		}
		out, _ := json.Marshal(map[string]any{"job_ids": p["job_ids"], "removed": removed})
		return out, nil
	}
	return json.RawMessage(`{}`), nil
}

func (a *fakeAgent) forgetCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.forgets)
}

type env struct {
	w     *Worker
	jobs  *fakeJobs
	ag    *fakeAgent
	marks *destlock.Marks
	now   time.Time
	redis *redis.Client
}

func newEnv(t *testing.T, dests map[string]*models.BackupDestination, rows ...models.BackupJob) *env {
	t.Helper()
	e := &env{ag: &fakeAgent{}, marks: &destlock.Marks{}, now: t0.Add(time.Minute)}
	clock := func() time.Time { return e.now }
	e.jobs = newJobs(clock, rows...)
	mr := miniredis.RunT(t)
	e.redis = redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = e.redis.Close() })
	key := ssokey.Key{7}
	e.w = New(Deps{
		Jobs: e.jobs, Destinations: &fakeDests{dests: dests}, Agent: e.ag, SSOKey: &key,
		Notify: notifications.NewQueue(e.redis), Marks: e.marks, Now: clock,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return e
}

func job(id, user string, dest *string) models.BackupJob {
	return models.BackupJob{ID: id, UserID: user, Kind: models.BackupJobKindAccountBackup,
		Status: models.BackupJobStatusSucceeded, DestinationID: dest}
}

func TestWorker_SendsJobIDsWithTheLongDeadline(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil), job("b", "u1", nil), job("c", "u2", nil))
	before := time.Now()
	e.w.RunPass(context.Background())

	if len(e.ag.forgets) != 1 {
		t.Fatalf("want ONE forget for the destination, got %d", len(e.ag.forgets))
	}
	for i, p := range e.ag.forgets {
		ids, _ := p["job_ids"].([]string)
		if len(ids) != 3 {
			t.Fatalf("forget %d must carry all 3 job_ids: %v", i, p)
		}
		if uid, ok := p["user_id"].(string); !ok || uid != "" {
			t.Errorf("a batched forget sends user_id \"\", got %v", p["user_id"])
		}
		if p["kind"] != models.BackupJobKindAccountBackup {
			t.Errorf("kind = %v, want the first row's", p["kind"])
		}
		if _, old := p["job_id"]; old {
			t.Errorf("the worker must send job_ids, not job_id")
		}
		if got := e.ag.deadline[i].Sub(before); got < backupDeleteTimeout-time.Minute {
			t.Errorf("forget %d deadline %v ahead, want >= %v", i, got, backupDeleteTimeout)
		}
	}
	for _, id := range []string{"a", "b", "c"} {
		if _, ok := e.jobs.get(id); ok {
			t.Errorf("row %s must be dropped after the forget", id)
		}
	}
}

func TestWorker_AFailedBatchGivesEveryRowTheAttempt(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil), job("b", "u2", nil), job("c", "u3", nil))
	e.ag.err = errors.New("repository is already locked")
	e.w.RunPass(context.Background())

	if len(e.ag.forgets) != 1 {
		t.Fatalf("want one forget, got %d", len(e.ag.forgets))
	}
	for _, id := range []string{"a", "b", "c"} {
		g, ok := e.jobs.get(id)
		if !ok || g.DeleteAttempts != 1 {
			t.Errorf("row %s: attempts want 1: %+v ok=%v", id, g, ok)
		}
	}
}

func TestWorker_ZeroRemovedStillDropsTheRows(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil))
	e.ag.removed = 0
	e.w.RunPass(context.Background())
	if _, ok := e.jobs.get("a"); ok {
		t.Fatal("0 snapshots found is a success: the row must go")
	}
}

func TestWorker_FailureKeepsRowsPendingWithBackoff(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil))
	e.ag.err = errors.New("repository is already locked")
	e.w.RunPass(context.Background())

	got, ok := e.jobs.get("a")
	if !ok {
		t.Fatal("a failed forget must keep the row")
	}
	if got.DeleteAttempts != 1 || got.DeleteLastError == nil || !strings.Contains(*got.DeleteLastError, "already locked") {
		t.Errorf("attempts=%d lastErr=%v", got.DeleteAttempts, got.DeleteLastError)
	}
	if got.DeleteNextAttemptAt == nil || !got.DeleteNextAttemptAt.Equal(e.now.Add(time.Minute)) {
		t.Errorf("next attempt %v, want now+1m", got.DeleteNextAttemptAt)
	}
	// Not due yet: the next pass leaves it alone.
	e.w.RunPass(context.Background())
	if e.ag.forgetCount() != 1 {
		t.Errorf("a row inside its backoff must not be retried; forgets=%d", e.ag.forgetCount())
	}
}

func TestWorker_BackoffSteps(t *testing.T) {
	want := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 2 * time.Hour}
	for i, w := range want {
		if got := backoffFor(uint32(i)); got != w {
			t.Errorf("after %d failures: %v, want %v", i, got, w)
		}
	}
}

func TestWorker_LastErrorIsCutAndHidesThePasswordFile(t *testing.T) {
	dest := &models.BackupDestination{ID: "d1", Kind: models.BackupDestinationKindSFTP, Enabled: true, URL: "sftp:x@h:/r"}
	key := ssokey.Key{7}
	sealed, _ := key.Seal([]byte("pw"))
	dest.PasswordEnc = sealed
	e := newEnv(t, map[string]*models.BackupDestination{"d1": dest}, job("a", "u1", ptr("d1")))
	e.ag.err = errors.New(strings.Repeat("x", 3000) + " --password-file " + pwFile)
	e.w.RunPass(context.Background())

	got, _ := e.jobs.get("a")
	if got.DeleteLastError == nil || len(*got.DeleteLastError) > lastErrorLimit {
		t.Fatalf("last error must be cut to %d, got %v", lastErrorLimit, got.DeleteLastError)
	}
	small := newEnv(t, map[string]*models.BackupDestination{"d1": dest}, job("b", "u1", ptr("d1")))
	small.ag.err = errors.New("boom --password-file " + pwFile)
	small.w.RunPass(context.Background())
	g2, _ := small.jobs.get("b")
	if g2.DeleteLastError == nil || strings.Contains(*g2.DeleteLastError, pwFile) {
		t.Errorf("the temp password file path must not be stored: %v", g2.DeleteLastError)
	}
}

func TestWorker_RunningJobSkipsTheDestinationThenPicksItUp(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil))
	e.jobs.running[""] = 1
	e.w.RunPass(context.Background())
	if e.ag.forgetCount() != 0 {
		t.Fatal("a destination with a running job must not be forgotten from")
	}
	if g, ok := e.jobs.get("a"); !ok || g.DeleteAttempts != 0 {
		t.Fatalf("skipping is not a failed attempt: %+v", g)
	}
	if e.marks.Deleting("") {
		t.Fatal("the mark must be cleared after a skipped pass")
	}
	e.jobs.running[""] = 0
	e.w.RunPass(context.Background())
	if _, ok := e.jobs.get("a"); ok {
		t.Fatal("the next pass must delete it")
	}
}

func TestWorker_ActiveRequestUserSkipsTheDestination(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil))
	rel, err := e.marks.Begin("")
	if err != nil {
		t.Fatal(err)
	}
	e.w.RunPass(context.Background())
	if e.ag.forgetCount() != 0 {
		t.Fatal("a download or restore holding the destination must keep the worker away")
	}
	if g, _ := e.jobs.get("a"); g.DeleteAttempts != 0 || g.DeleteLastError != nil {
		t.Fatalf("a busy destination is not a failed attempt: %+v", g)
	}
	rel()
	e.w.RunPass(context.Background())
	if e.ag.forgetCount() != 1 {
		t.Fatal("once it ends the worker deletes")
	}
}

// A dispatch that holds Begin, flips its job to running and releases while the
// worker counts must never let a forget through: the worker reads Active
// before it counts the running jobs.
func TestWorker_BackupStartingDuringTheCountBlocksTheForget(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil))
	rel, err := e.marks.Begin("")
	if err != nil {
		t.Fatal(err)
	}
	e.jobs.afterCount = func() {
		e.jobs.running[""]++ // MarkStarted committed after the snapshot...
		rel()                // ...then the holder released
	}
	e.w.RunPass(context.Background())
	if e.ag.forgetCount() != 0 {
		t.Fatal("no forget while a backup started during the count")
	}
	if g, _ := e.jobs.get("a"); g.DeleteAttempts != 0 {
		t.Fatalf("busy is not a failed attempt: %+v", g)
	}
}

func TestWorker_FifthFailureNotifiesOnce(t *testing.T) {
	d := &models.BackupDestination{ID: "d1", Name: "offsite", Kind: models.BackupDestinationKindLocal, Enabled: true, URL: "/srv/x"}
	e := newEnv(t, map[string]*models.BackupDestination{"d1": d}, job("a", "u1", ptr("d1")), job("b", "u1", ptr("d1")))
	e.ag.err = errors.New("boom")
	notices := func() int64 {
		n, _ := e.redis.XLen(context.Background(), notifications.StreamQueue).Result()
		return n
	}
	for i := 1; i <= 6; i++ {
		e.w.RunPass(context.Background())
		e.now = e.now.Add(3 * time.Hour) // past every backoff
		switch {
		case i < notifyAfterAttempts && notices() != 0:
			t.Fatalf("pass %d: notified too early", i)
		case i == notifyAfterAttempts && notices() != 1:
			t.Fatalf("the 5th failure must publish exactly one notice, got %d", notices())
		}
	}
	if notices() != 1 {
		t.Errorf("later failures must not notify again, got %d", notices())
	}
}

func TestWorker_CancellingTheContextCancelsTheCall(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil))
	started := make(chan struct{})
	var marked atomic.Bool
	e.ag.onForget = func(ctx context.Context, _ map[string]any) error {
		marked.Store(agent.CancelsOnDone(ctx))
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.w.RunPass(ctx); close(done) }()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling the worker context must end the in-flight call")
	}
	if !marked.Load() {
		t.Error("the forget call's ctx must carry agent.WithCancelOnDone")
	}
	g, ok := e.jobs.get("a")
	if !ok || g.DeleteAttempts != 0 {
		t.Errorf("a cancelled call is not a failed attempt: %+v ok=%v", g, ok)
	}
	if e.marks.Deleting("") {
		t.Error("the mark must be cleared")
	}
}

func TestWorker_AtMostTwoDestinationsAtOnce(t *testing.T) {
	dests := map[string]*models.BackupDestination{}
	var rows []models.BackupJob
	for _, id := range []string{"d1", "d2", "d3"} {
		dests[id] = &models.BackupDestination{ID: id, Kind: models.BackupDestinationKindLocal, Enabled: true, URL: "/srv/" + id}
		rows = append(rows, job("job-"+id, "u1", ptr(id)))
	}
	e := newEnv(t, dests, rows...)
	var mu sync.Mutex
	cur, peak := 0, 0
	release := make(chan struct{})
	entered := make(chan struct{}, 8)
	e.ag.onForget = func(ctx context.Context, _ map[string]any) error {
		mu.Lock()
		cur++
		if cur > peak {
			peak = cur
		}
		mu.Unlock()
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		mu.Lock()
		cur--
		mu.Unlock()
		return nil
	}
	e.w.pass(context.Background(), false) // does not wait: two are in flight
	<-entered
	<-entered
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if cur != 2 || peak != 2 {
		t.Fatalf("with 3 destinations pending, exactly 2 run at once; cur=%d peak=%d", cur, peak)
	}
	mu.Unlock()
	close(release)
	e.w.wg.Wait()
	e.w.RunPass(context.Background()) // the third
	if e.ag.forgetCount() != 3 {
		t.Fatalf("the third destination must be deleted on a later pass; forgets=%d", e.ag.forgetCount())
	}
	if peak > 2 {
		t.Fatalf("peak %d", peak)
	}
}

func TestWorker_SkipsADestinationAlreadyBeingDeleted(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil))
	unmark, ok := e.marks.TryMark("")
	if !ok {
		t.Fatal("mark")
	}
	e.w.RunPass(context.Background())
	if e.ag.forgetCount() != 0 {
		t.Fatal("a marked destination is in flight already; a second pass must not start another forget")
	}
	unmark()
}

// The destination's own repo, credentials and password file go with the call
// (ported from the request path the worker replaces).
func TestWorker_ForgetsFromTheJobsDestination(t *testing.T) {
	key := ssokey.Key{7}
	sealed, _ := key.Seal([]byte("destination-password"))
	dest := &models.BackupDestination{ID: "sftp1", Kind: models.BackupDestinationKindSFTP, Enabled: true,
		URL: "sftp:backup@storage.example:/srv/restic", PasswordEnc: sealed}
	e := newEnv(t, map[string]*models.BackupDestination{"sftp1": dest}, job("old", "u1", ptr("sftp1")))
	e.w.RunPass(context.Background())
	if len(e.ag.forgets) != 1 {
		t.Fatalf("want one backup.forget, got %d", len(e.ag.forgets))
	}
	p := e.ag.forgets[0]
	if p["repo_url"] != dest.URL || p["password_file"] != pwFile {
		t.Errorf("params %v: want the job's destination %q and its own password file", p, dest.URL)
	}
}

func TestWorker_DestinationLookupFailsKeepsRowsAndCallsNoAgent(t *testing.T) {
	e := newEnv(t, nil, job("old", "u1", ptr("sftp1")))
	e.w.deps.Destinations = &fakeDests{err: errors.New("db down")}
	e.w.RunPass(context.Background())
	if e.ag.forgetCount() != 0 {
		t.Fatal("no forget may run against a guessed repository")
	}
	if g, ok := e.jobs.get("old"); !ok || g.DeleteAttempts != 1 {
		t.Errorf("the row stays pending with an attempt: %+v ok=%v", g, ok)
	}
}

func TestWorker_NoDestinationUsesTheDefaultRepository(t *testing.T) {
	e := newEnv(t, map[string]*models.BackupDestination{}, job("gone", "u1", ptr("deleted-dest")), job("legacy", "u1", nil))
	e.w.RunPass(context.Background())
	if len(e.ag.forgets) != 2 {
		t.Fatalf("want two forgets, got %d", len(e.ag.forgets))
	}
	for _, p := range e.ag.forgets {
		if _, ok := p["repo_url"]; ok {
			t.Errorf("forget %v named a repository; the agent's default is expected", p["job_ids"])
		}
	}
}

// The rows of a deleted account are still forgotten: the worker reads nothing
// but the rows (no user lookup), so a missing user cannot strand them.
func TestWorker_ForgetsTheRowsOfAnAccountThatNoLongerExists(t *testing.T) {
	e := newEnv(t, nil, job("a", "01HDELETEDUSER0000000000", nil))
	e.w.RunPass(context.Background())
	if _, ok := e.jobs.get("a"); ok {
		t.Fatal("the pending row of a deleted account must still be forgotten and dropped")
	}
}

func TestWorker_InertOnStandby(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil))
	e.w.deps.Settings = standbySettings{}
	e.w.RunPass(context.Background())
	if e.ag.forgetCount() != 0 {
		t.Fatal("a DR standby must forget nothing")
	}
}

type standbySettings struct {
	repository.ServerSettingsRepository
}

func (standbySettings) Get(context.Context) (*models.ServerSettings, error) {
	return &models.ServerSettings{ServerRole: models.ServerRoleStandby}, nil
}

// One finished batch writes one INFO line: destination, jobs, removed. It names
// no job id and no repository URL.
func TestWorker_BatchDoneLogsOneLine(t *testing.T) {
	const url = "sftp:backup@storage.example:/srv/secret-repo"
	d := &models.BackupDestination{ID: "d1", Kind: models.BackupDestinationKindLocal, Enabled: true, URL: url}
	e := newEnv(t, map[string]*models.BackupDestination{"d1": d},
		job("jobone", "u1", ptr("d1")), job("jobtwo", "u2", ptr("d1")))
	var buf bytes.Buffer
	e.w.deps.Log = slog.New(slog.NewTextHandler(&buf, nil))
	e.ag.removed = 6
	e.w.RunPass(context.Background())

	out := buf.String()
	if n := strings.Count(out, "backup delete: batch done"); n != 1 {
		t.Fatalf("want exactly one batch done line, got %d:\n%s", n, out)
	}
	for _, want := range []string{"jobs=2", "removed=6", "destination_id=d1", "level=INFO"} {
		if !strings.Contains(out, want) {
			t.Errorf("log line misses %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"jobone", "jobtwo", "job-id", url, "secret-repo"} {
		if strings.Contains(out, bad) {
			t.Errorf("log must not contain %q:\n%s", bad, out)
		}
	}
}

// A batch whose rows could not be dropped is no finished batch: Error line,
// no "batch done".
func TestWorker_DeleteForgottenFailureLogsNoBatchDone(t *testing.T) {
	e := newEnv(t, nil, job("a", "u1", nil))
	var buf bytes.Buffer
	e.w.deps.Log = slog.New(slog.NewTextHandler(&buf, nil))
	e.jobs.deleteErr = errors.New("db down")
	e.w.RunPass(context.Background())

	out := buf.String()
	if strings.Contains(out, "batch done") {
		t.Errorf("no batch done line when DeleteForgotten fails:\n%s", out)
	}
	if !strings.Contains(out, "drop forgotten rows failed") {
		t.Errorf("the Error line must stay:\n%s", out)
	}
}
