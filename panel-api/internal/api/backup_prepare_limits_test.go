package api

// Preparing a download restores a whole backup to disk, so one account has one
// running at a time, the same job is never started twice, and a prepared
// download that nobody fetches is removed after a while.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const (
	prepJobA = "01HZ0000000000000000000AAA"
	prepJobB = "01HZ0000000000000000000BBB"
	prepJobC = "01HZ0000000000000000000CCC"
)

// prepAgent answers the three materialize commands. materialize blocks until
// release is closed, as a long restore does.
type prepAgent struct {
	mu      sync.Mutex
	started chan string
	release chan struct{}
	list    string
	cleaned []string
	mats    []string
}

func newPrepAgent() *prepAgent {
	return &prepAgent{started: make(chan string, 8), release: make(chan struct{})}
}

func (a *prepAgent) Call(_ context.Context, cmd string, params any) (json.RawMessage, error) {
	switch cmd {
	case "backup.materialize":
		id := params.(map[string]any)["job_id"].(string)
		a.mu.Lock()
		a.mats = append(a.mats, id)
		a.mu.Unlock()
		a.started <- id
		<-a.release
		return json.RawMessage(`{"path":"` + downloadsRoot + "/" + id + `"}`), nil
	case "backup.materialize_list":
		return json.RawMessage(a.list), nil
	case "backup.materialize_cleanup":
		a.mu.Lock()
		defer a.mu.Unlock()
		a.cleaned = append(a.cleaned, params.(map[string]string)["job_id"])
		return json.RawMessage(`{"status":"ok"}`), nil
	}
	return nil, fmt.Errorf("unexpected command %s", cmd)
}

func (a *prepAgent) cleanedIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.cleaned...)
}

func (a *prepAgent) materializeCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.mats)
}

func prepJobs(ids ...string) *guardJobsRepo {
	r := &guardJobsRepo{}
	for _, id := range ids {
		r.run = append(r.run, models.BackupJob{ID: id, UserID: "u1", Status: models.BackupJobStatusSucceeded, SnapshotID: "snap-" + id})
	}
	return r
}

// prepEnv points the marker folder at a temp dir and, when the test ends,
// lets every running prepare finish and waits for its slots to be free.
func prepEnv(t *testing.T, ag *prepAgent, jobIDs ...string) {
	t.Helper()
	prev := downloadPrepMarkerDir
	downloadPrepMarkerDir = t.TempDir()
	t.Cleanup(func() {
		select {
		case <-ag.release:
		default:
			close(ag.release)
		}
		deadline := time.Now().Add(3 * time.Second)
		for _, id := range jobIDs {
			for {
				if rel, ok := prepareJobs.TryAcquire(id); ok {
					rel()
					break
				}
				if time.Now().After(deadline) {
					t.Errorf("the prepare of %s never ended", id)
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		downloadPrepMarkerDir = prev
	})
}

func prepCall(t *testing.T, handler gin.HandlerFunc, param gin.Param) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
	c.Params = gin.Params{param}
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
	handler(c)
	return w
}

func waitStarted(t *testing.T, ag *prepAgent) {
	t.Helper()
	select {
	case <-ag.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the agent was never asked to materialize")
	}
}

// While one prepare runs, a second one of the same account is refused, and the
// agent is not asked again. Once the first ends, the account can prepare again.
func TestMeDownloadPrepare_OneRunningPerAccount(t *testing.T) {
	ag := newPrepAgent()
	prepEnv(t, ag, prepJobA, prepJobB)
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: prepJobs(prepJobA, prepJobB), Agent: ag}}

	if w := prepCall(t, h.downloadPrepare, gin.Param{Key: "id", Value: prepJobA}); w.Code != http.StatusAccepted {
		t.Fatalf("first prepare: want 202, got %d %s", w.Code, w.Body)
	}
	waitStarted(t, ag)

	w := prepCall(t, h.downloadPrepare, gin.Param{Key: "id", Value: prepJobB})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"prepare_running"`) {
		t.Fatalf("second prepare: want 409 prepare_running, got %d %s", w.Code, w.Body)
	}
	if n := ag.materializeCount(); n != 1 {
		t.Fatalf("the agent restored %d times, want 1", n)
	}

	close(ag.release)
	deadline := time.Now().Add(3 * time.Second)
	for {
		w = prepCall(t, h.downloadPrepare, gin.Param{Key: "id", Value: prepJobB})
		if w.Code == http.StatusAccepted {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the first ended, the account still cannot prepare: %d %s", w.Code, w.Body)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The same job is not started twice, from the tenant or the admin surface, and
// the running one is not restarted.
func TestDownloadPrepare_SameJobWhilePreparingRefused(t *testing.T) {
	ag := newPrepAgent()
	prepEnv(t, ag, prepJobA)
	jobs := prepJobs(prepJobA)
	me := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: jobs, Agent: ag}}
	admin := &backupHandler{cfg: BackupHandlerConfig{Jobs: jobs, Agent: ag}}

	if w := prepCall(t, me.downloadPrepare, gin.Param{Key: "id", Value: prepJobA}); w.Code != http.StatusAccepted {
		t.Fatalf("first prepare: want 202, got %d %s", w.Code, w.Body)
	}
	waitStarted(t, ag)

	for name, w := range map[string]*httptest.ResponseRecorder{
		"tenant again": prepCall(t, me.downloadPrepare, gin.Param{Key: "id", Value: prepJobA}),
		"admin":        prepCall(t, admin.downloadPrepare, gin.Param{Key: "job_id", Value: prepJobA}),
	} {
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"prepare_running"`) {
			t.Errorf("%s: want 409 prepare_running, got %d %s", name, w.Code, w.Body)
		}
	}
	if n := ag.materializeCount(); n != 1 {
		t.Fatalf("the agent restored %d times, want 1", n)
	}
}

// The host runs at most two prepares at once, whoever asks.
func TestDownloadPrepare_HostLimit(t *testing.T) {
	ag := newPrepAgent()
	prepEnv(t, ag, prepJobA, prepJobB, prepJobC)
	jobs := prepJobs(prepJobA, prepJobB, prepJobC)
	admin := &backupHandler{cfg: BackupHandlerConfig{Jobs: jobs, Agent: ag}}

	for _, id := range []string{prepJobA, prepJobB} {
		if w := prepCall(t, admin.downloadPrepare, gin.Param{Key: "job_id", Value: id}); w.Code != http.StatusAccepted {
			t.Fatalf("prepare %s: want 202, got %d %s", id, w.Code, w.Body)
		}
	}
	if w := prepCall(t, admin.downloadPrepare, gin.Param{Key: "job_id", Value: prepJobC}); w.Code != http.StatusConflict {
		t.Fatalf("third prepare: want 409, got %d %s", w.Code, w.Body)
	}
}

// The agent reply the reaper reads is the one the agent test decodes too.
func TestContract_MaterializeListReply(t *testing.T) {
	raw, err := os.ReadFile("../agent/testdata/backup_materialize_list_response.json")
	if err != nil {
		t.Fatal(err)
	}
	var got materializeListReply
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Trees) != 2 || got.Trees[0].JobID != "01HZ0000000000000000000ABC" || got.Trees[0].Modified != 1790000000 {
		t.Fatalf("decoded %+v", got)
	}
}

type reapJobs struct {
	repository.BackupJobRepository
	exists map[string]bool
	err    error
}

func (r reapJobs) Get(_ context.Context, id string) (*models.BackupJob, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.exists[id] {
		return &models.BackupJob{ID: id}, nil
	}
	return nil, repository.ErrNotFound
}

func treesJSON(now time.Time, ages map[string]time.Duration) string {
	type tree struct {
		JobID    string `json:"job_id"`
		Modified int64  `json:"modified"`
	}
	var trees []tree
	for id, age := range ages {
		trees = append(trees, tree{id, now.Add(-age).Unix()})
	}
	b, _ := json.Marshal(map[string]any{"trees": trees})
	return string(b)
}

func writeMarker(jobID, status string) {
	writeDownloadPrepOutcome(downloadPrepMarkerPath(jobID), downloadPrepOutcome{Status: status, Path: downloadsRoot + "/" + jobID})
}

func markerStatus(t *testing.T, jobID string) string {
	t.Helper()
	b, err := os.ReadFile(downloadPrepMarkerPath(jobID))
	if err != nil {
		t.Fatal(err)
	}
	var o downloadPrepOutcome
	if err := json.Unmarshal(b, &o); err != nil {
		t.Fatal(err)
	}
	return o.Status
}

// A prepared download older than the TTL is removed and its marker says
// expired, so the page prepares it again; a fresh one is kept, and so is one
// being prepared right now.
func TestReapPreparedDownloads_RemovesOldKeepsFresh(t *testing.T) {
	now := time.Now()
	ag := newPrepAgent()
	prepEnv(t, ag, prepJobA, prepJobB, prepJobC)
	ag.list = treesJSON(now, map[string]time.Duration{
		prepJobA: downloadPrepareTTL + time.Hour, // old
		prepJobB: time.Hour,                      // fresh
		prepJobC: downloadPrepareTTL + time.Hour, // old, but being prepared
	})
	writeMarker(prepJobA, "ready")
	writeMarker(prepJobB, "ready")
	writeMarker(prepJobC, "preparing")
	release, ok := prepareJobs.TryAcquire(prepJobC)
	if !ok {
		t.Fatal("could not hold the slot")
	}
	defer release()
	jobs := reapJobs{exists: map[string]bool{prepJobA: true, prepJobB: true, prepJobC: true}}

	n := reapPreparedDownloads(context.Background(), ag, jobs, downloadPrepareTTL, now, slog.Default())

	if n != 1 {
		t.Errorf("removed %d, want 1", n)
	}
	if got := ag.cleanedIDs(); len(got) != 1 || got[0] != prepJobA {
		t.Errorf("removed %v, want only %s", got, prepJobA)
	}
	if got := markerStatus(t, prepJobA); got != "expired" {
		t.Errorf("old job's marker = %q, want expired", got)
	}
	if got := markerStatus(t, prepJobB); got != "ready" {
		t.Errorf("fresh job's marker = %q, want ready", got)
	}
	if got := markerStatus(t, prepJobC); got != "preparing" {
		t.Errorf("running job's marker = %q, want preparing", got)
	}
}

// A fresh tree whose backup no longer exists is removed too; a database error
// removes nothing.
func TestReapPreparedDownloads_OrphanRemovedErrorKeeps(t *testing.T) {
	now := time.Now()
	ag := newPrepAgent()
	prepEnv(t, ag, prepJobA)
	ag.list = treesJSON(now, map[string]time.Duration{prepJobA: time.Minute})

	reapPreparedDownloads(context.Background(), ag, reapJobs{err: errors.New("database is down")}, downloadPrepareTTL, now, slog.Default())
	if got := ag.cleanedIDs(); len(got) != 0 {
		t.Fatalf("a database error removed %v", got)
	}

	reapPreparedDownloads(context.Background(), ag, reapJobs{exists: map[string]bool{}}, downloadPrepareTTL, now, slog.Default())
	if got := ag.cleanedIDs(); len(got) != 1 || got[0] != prepJobA {
		t.Fatalf("an orphan was not removed: %v", got)
	}
}

// After the expiry the same job can be prepared again, and the expired marker
// never serves a download folder.
func TestReapPreparedDownloads_ThenPrepareAgain(t *testing.T) {
	now := time.Now()
	ag := newPrepAgent()
	prepEnv(t, ag, prepJobA)
	ag.list = treesJSON(now, map[string]time.Duration{prepJobA: downloadPrepareTTL + time.Hour})
	writeMarker(prepJobA, "ready")
	reapPreparedDownloads(context.Background(), ag, reapJobs{exists: map[string]bool{prepJobA: true}}, downloadPrepareTTL, now, slog.Default())
	if got := consumePreparedDir(prepJobA); got != "" {
		t.Fatalf("an expired marker served a download folder %q", got)
	}

	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: prepJobs(prepJobA), Agent: ag}}
	if w := prepCall(t, h.downloadPrepare, gin.Param{Key: "id", Value: prepJobA}); w.Code != http.StatusAccepted {
		t.Fatalf("prepare after expiry: want 202, got %d %s", w.Code, w.Body)
	}
	if got := markerStatus(t, prepJobA); got != "preparing" {
		t.Fatalf("marker = %q, want preparing", got)
	}
}
