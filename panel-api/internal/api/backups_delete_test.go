package api

// GH #2998: every delete entry point marks rows delete_pending and answers
// 202. None of them runs restic or calls the agent inside the request.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/destlock"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const (
	ulidA = "01HZZZZZZZZZZZZZZZZZZZZZ0A"
	ulidB = "01HZZZZZZZZZZZZZZZZZZZZZ0B"
	ulidC = "01HZZZZZZZZZZZZZZZZZZZZZ0C"
	ulidD = "01HZZZZZZZZZZZZZZZZZZZZZ0D"
)

// delJobs is the backup_jobs table with the real marker's rules: a row that is
// queued, running or already pending is not marked.
type delJobs struct {
	repository.BackupJobRepository
	rows    map[string]*models.BackupJob
	deleted []string
}

func newDelJobs(rows ...models.BackupJob) *delJobs {
	f := &delJobs{rows: map[string]*models.BackupJob{}}
	for i := range rows {
		r := rows[i]
		f.rows[r.ID] = &r
	}
	return f
}

func (f *delJobs) Get(_ context.Context, id string) (*models.BackupJob, error) {
	if r, ok := f.rows[id]; ok {
		c := *r
		return &c, nil
	}
	return nil, repository.ErrNotFound
}

func (f *delJobs) ListByIDs(_ context.Context, ids []string) ([]models.BackupJob, error) {
	var out []models.BackupJob
	for _, id := range ids {
		if r, ok := f.rows[id]; ok {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (f *delJobs) ListByRun(_ context.Context, run string) ([]models.BackupJob, error) {
	var out []models.BackupJob
	for _, r := range f.rows {
		if r.RunID != nil && *r.RunID == run {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (f *delJobs) MarkDeletePending(_ context.Context, ids []string, _ string, now time.Time) (int64, error) {
	var n int64
	for _, id := range ids {
		r := f.rows[id]
		if r == nil || r.DeleteRequestedAt != nil || r.Status == models.BackupJobStatusRunning || r.Status == models.BackupJobStatusQueued {
			continue
		}
		t := now
		r.DeleteRequestedAt = &t
		n++
	}
	return n, nil
}

func (f *delJobs) Delete(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	delete(f.rows, id)
	return nil
}

func (f *delJobs) pending() []string {
	var out []string
	for id, r := range f.rows {
		if r.DeleteRequestedAt != nil {
			out = append(out, id)
		}
	}
	return out
}

func okJob(id, user string) models.BackupJob {
	return models.BackupJob{ID: id, UserID: user, Kind: models.BackupJobKindAccountBackup, Status: models.BackupJobStatusSucceeded}
}

func call(t *testing.T, claims *auth.AccessClaims, method, path, body string, params gin.Params, h gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(method, path, bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = params
	ginctx.SetClaims(c, claims)
	h(c)
	return rec
}

var (
	adminClaims  = &auth.AccessClaims{UserID: "admin1", IsAdmin: true}
	tenantClaims = &auth.AccessClaims{UserID: "u1"}
)

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return m
}

func noAgentCalls(t *testing.T, ag *agent.MockClient) {
	t.Helper()
	if n := len(ag.Calls()); n != 0 {
		t.Errorf("a delete must make no agent call during the request; got %d: %v", n, ag.Calls())
	}
}

func TestAdminDelete_MarksPendingAndCallsNoAgent(t *testing.T) {
	jobs := newDelJobs(okJob(ulidA, "u1"))
	ag := agent.NewMockClient()
	h := &backupHandler{cfg: BackupHandlerConfig{Jobs: jobs, Agent: ag}}
	rec := call(t, adminClaims, http.MethodDelete, "/x", "", gin.Params{{Key: "job_id", Value: ulidA}}, h.delete)
	if rec.Code != http.StatusAccepted || decode(t, rec)["status"] != "deleting" {
		t.Fatalf("status %d body %s, want 202 deleting", rec.Code, rec.Body)
	}
	if p := jobs.pending(); len(p) != 1 || p[0] != ulidA {
		t.Errorf("pending %v, want [A]", p)
	}
	if len(jobs.deleted) != 0 {
		t.Errorf("the row stays until the worker forgot it: %v", jobs.deleted)
	}
	noAgentCalls(t, ag)
}

func TestAdminDelete_RunningJobIsRefused(t *testing.T) {
	r := okJob(ulidA, "u1")
	r.Status = models.BackupJobStatusRunning
	jobs := newDelJobs(r)
	h := &backupHandler{cfg: BackupHandlerConfig{Jobs: jobs, Agent: agent.NewMockClient()}}
	rec := call(t, adminClaims, http.MethodDelete, "/x", "", gin.Params{{Key: "job_id", Value: ulidA}}, h.delete)
	if rec.Code != http.StatusConflict || len(jobs.pending()) != 0 {
		t.Fatalf("status %d pending %v, want 409 and nothing marked", rec.Code, jobs.pending())
	}
}

func TestAdminDelete_RestoreRowIsDroppedAtOnce(t *testing.T) {
	r := okJob(ulidA, "u1")
	r.Kind = models.BackupJobKindAccountRestore
	jobs := newDelJobs(r)
	ag := agent.NewMockClient()
	h := &backupHandler{cfg: BackupHandlerConfig{Jobs: jobs, Agent: ag}}
	rec := call(t, adminClaims, http.MethodDelete, "/x", "", gin.Params{{Key: "job_id", Value: ulidA}}, h.delete)
	if rec.Code != http.StatusAccepted || len(jobs.deleted) != 1 || len(jobs.pending()) != 0 {
		t.Fatalf("a restore owns no snapshot: status %d deleted %v pending %v", rec.Code, jobs.deleted, jobs.pending())
	}
	noAgentCalls(t, ag)
}

func TestAdminDeleteRun_MarksAndCountsAndCallsNoAgent(t *testing.T) {
	run := "run1"
	mk := func(id, status string, pending bool) models.BackupJob {
		j := okJob(id, "u1")
		j.RunID = &run
		j.Status = status
		if pending {
			now := time.Now()
			j.DeleteRequestedAt = &now
		}
		return j
	}
	jobs := newDelJobs(mk(ulidA, "succeeded", false), mk(ulidB, "running", false), mk(ulidC, "succeeded", true), mk(ulidD, "partial", false))
	ag := agent.NewMockClient()
	h := &backupHandler{cfg: BackupHandlerConfig{Jobs: jobs, Agent: ag}}
	rec := call(t, adminClaims, http.MethodDelete, "/x", "", gin.Params{{Key: "run_id", Value: run}}, h.deleteRunJobs)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	m := decode(t, rec)
	if m["queued"] != float64(2) || m["skipped_running"] != float64(1) || m["already_pending"] != float64(1) {
		t.Errorf("counts %v, want queued 2 skipped_running 1 already_pending 1", m)
	}
	noAgentCalls(t, ag)
}

func bulkBody(ids ...string) string {
	b, _ := json.Marshal(map[string]any{"job_ids": ids})
	return string(b)
}

func TestAdminBulkDelete_MarksCollapsesDuplicatesAndCallsNoAgent(t *testing.T) {
	running := okJob(ulidB, "u2")
	running.Status = models.BackupJobStatusRunning
	jobs := newDelJobs(okJob(ulidA, "u1"), running)
	ag := agent.NewMockClient()
	h := &backupHandler{cfg: BackupHandlerConfig{Jobs: jobs, Agent: ag}}
	rec := call(t, adminClaims, http.MethodPost, "/x", bulkBody(ulidA, ulidA, ulidB), nil, h.bulkDelete)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	m := decode(t, rec)
	if m["queued"] != float64(1) || m["skipped_running"] != float64(1) || m["already_pending"] != float64(0) {
		t.Errorf("counts %v", m)
	}
	noAgentCalls(t, ag)
}

func TestBulkDelete_RejectsMoreThan500AndBadIDs(t *testing.T) {
	h := &backupHandler{cfg: BackupHandlerConfig{Jobs: newDelJobs(), Agent: agent.NewMockClient()}}
	many := make([]string, 501)
	for i := range many {
		many[i] = ulidA
	}
	if rec := call(t, adminClaims, http.MethodPost, "/x", bulkBody(many...), nil, h.bulkDelete); rec.Code != http.StatusBadRequest {
		t.Errorf("501 ids: status %d, want 400", rec.Code)
	}
	if rec := call(t, adminClaims, http.MethodPost, "/x", bulkBody("not-a-ulid"), nil, h.bulkDelete); rec.Code != http.StatusBadRequest {
		t.Errorf("bad id: status %d, want 400", rec.Code)
	}
	if rec := call(t, adminClaims, http.MethodPost, "/x", bulkBody(), nil, h.bulkDelete); rec.Code != http.StatusBadRequest {
		t.Errorf("no ids: status %d, want 400", rec.Code)
	}
}

func TestTenantBulkDelete_ForeignIDIs404AndNothingIsMarked(t *testing.T) {
	jobs := newDelJobs(okJob(ulidA, "u1"), okJob(ulidB, "someone-else"))
	ag := agent.NewMockClient()
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: jobs, Agent: ag}}
	rec := call(t, tenantClaims, http.MethodPost, "/x", bulkBody(ulidA, ulidB), nil, h.bulkDelete)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404 for the whole request", rec.Code)
	}
	if len(jobs.pending()) != 0 {
		t.Errorf("nothing may be marked, got %v", jobs.pending())
	}
	// A missing id is the same.
	rec = call(t, tenantClaims, http.MethodPost, "/x", bulkBody(ulidA, ulidC), nil, h.bulkDelete)
	if rec.Code != http.StatusNotFound || len(jobs.pending()) != 0 {
		t.Errorf("missing id: status %d pending %v", rec.Code, jobs.pending())
	}
	noAgentCalls(t, ag)
}

func TestTenantBulkDelete_RunningJobIsSkippedAndCounted(t *testing.T) {
	running := okJob(ulidB, "u1")
	running.Status = models.BackupJobStatusQueued
	jobs := newDelJobs(okJob(ulidA, "u1"), running)
	ag := agent.NewMockClient()
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: jobs, Agent: ag}}
	rec := call(t, tenantClaims, http.MethodPost, "/x", bulkBody(ulidA, ulidB), nil, h.bulkDelete)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	m := decode(t, rec)
	if m["queued"] != float64(1) || m["skipped_running"] != float64(1) {
		t.Errorf("counts %v", m)
	}
	if p := jobs.pending(); len(p) != 1 || p[0] != ulidA {
		t.Errorf("pending %v, want only [A]", p)
	}
	noAgentCalls(t, ag)
}

func TestTenantDelete_OtherAccountsBackupIs404(t *testing.T) {
	jobs := newDelJobs(okJob(ulidA, "someone-else"))
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: jobs, Agent: agent.NewMockClient()}}
	rec := call(t, tenantClaims, http.MethodDelete, "/x", "", gin.Params{{Key: "id", Value: ulidA}}, h.delete)
	if rec.Code != http.StatusNotFound || len(jobs.pending()) != 0 {
		t.Fatalf("status %d pending %v", rec.Code, jobs.pending())
	}
}

func pendingJob(id, user string) models.BackupJob {
	j := okJob(id, user)
	j.SnapshotID = "snap"
	now := time.Now()
	j.DeleteRequestedAt = &now
	return j
}

func TestPendingJob_DownloadPrepareAndPackageAre409(t *testing.T) {
	if code, msg := downloadJobPreparable(ptrJob(pendingJob(ulidA, "u1"))); code != http.StatusConflict || msg != errBackupDeleting {
		t.Errorf("download/prepare: %d %q, want 409 backup_deleting", code, msg)
	}
	jobs := newDelJobs(pendingJob(ulidA, "u1"))
	ag := agent.NewMockClient()
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: jobs, Agent: ag}}
	for name, fn := range map[string]gin.HandlerFunc{"download": h.download, "manifest": h.manifest, "restore": h.restoreSelective, "prepare": h.downloadPrepare} {
		rec := call(t, tenantClaims, http.MethodPost, "/x", `{}`, gin.Params{{Key: "id", Value: ulidA}}, fn)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errBackupDeleting) {
			t.Errorf("%s of a pending backup: status %d body %s, want 409 backup_deleting", name, rec.Code, rec.Body)
		}
	}
	noAgentCalls(t, ag)

	run := "run-pending-1"
	pj := pendingJob(ulidB, "system")
	pj.RunID = &run
	ah := &backupHandler{cfg: BackupHandlerConfig{Jobs: newDelJobs(pj), Agent: ag}}
	rec := call(t, adminClaims, http.MethodPost, "/x", "", gin.Params{{Key: "run_id", Value: run}}, ah.fullBackupPackage)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errBackupDeleting) {
		t.Errorf("package of a run with a pending job: status %d body %s, want 409 backup_deleting", rec.Code, rec.Body)
	}
	noAgentCalls(t, ag)
}

func ptrJob(j models.BackupJob) *models.BackupJob { return &j }

func TestAdminDownload_PendingJobIs409(t *testing.T) {
	jobs := newDelJobs(pendingJob(ulidA, "u1"))
	ag := agent.NewMockClient()
	h := &backupHandler{cfg: BackupHandlerConfig{Jobs: jobs, Agent: ag}}
	for name, fn := range map[string]gin.HandlerFunc{"download": h.download, "prepare": h.downloadPrepare} {
		rec := call(t, adminClaims, http.MethodGet, "/x", "", gin.Params{{Key: "job_id", Value: ulidA}}, fn)
		if rec.Code != http.StatusConflict {
			t.Errorf("admin %s of a pending backup: status %d, want 409", name, rec.Code)
		}
	}
	noAgentCalls(t, ag)
}

func TestListAndGetCarryDeletePending(t *testing.T) {
	j := pendingJob(ulidA, "u1")
	msg := "restic: repository is locked"
	j.DeleteLastError = &msg
	j.DeleteAttempts = 3
	adminJSON, _ := json.Marshal(j)
	if !strings.Contains(string(adminJSON), `"delete_pending":true`) || !strings.Contains(string(adminJSON), "repository is locked") {
		t.Errorf("admin view must carry delete_pending and the last error: %s", adminJSON)
	}
	tenantJSON, _ := json.Marshal(tenantBackupJobView(j))
	if !strings.Contains(string(tenantJSON), `"delete_pending":true`) || strings.Contains(string(tenantJSON), "locked") || strings.Contains(string(tenantJSON), "delete_last_error") {
		t.Errorf("tenant view carries only delete_pending: %s", tenantJSON)
	}
	plain, _ := json.Marshal(okJob(ulidB, "u1"))
	if !strings.Contains(string(plain), `"delete_pending":false`) {
		t.Errorf("a normal job says delete_pending false: %s", plain)
	}
}

// A destination being deleted from must not be opened by a new backup, restore,
// download prepare or destination test: each answers 409 backup_deleting.
func TestRestartPaths_AreRefusedWhileTheDestinationIsMarked(t *testing.T) {
	unmark, ok := destlock.Shared.TryMark("d1")
	if !ok {
		t.Fatal("mark")
	}
	defer unmark()
	d := "d1"
	j := okJob(ulidA, "u1")
	j.SnapshotID = "snap"
	j.DestinationID = &d
	jobs := newDelJobs(j)
	ag := agent.NewMockClient()

	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: jobs, Agent: ag}}
	for name, fn := range map[string]gin.HandlerFunc{"manifest": h.manifest, "prepare": h.downloadPrepare, "download": h.download} {
		rec := call(t, tenantClaims, http.MethodGet, "/x", "", gin.Params{{Key: "id", Value: ulidA}}, fn)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errBackupDeleting) {
			t.Errorf("tenant %s on a marked destination: status %d body %s", name, rec.Code, rec.Body)
		}
	}
	ah := &backupHandler{cfg: BackupHandlerConfig{Jobs: jobs, Agent: ag}}
	rec := call(t, adminClaims, http.MethodGet, "/x", "", gin.Params{{Key: "job_id", Value: ulidA}}, ah.downloadPrepare)
	if rec.Code != http.StatusConflict {
		t.Errorf("admin prepare on a marked destination: status %d", rec.Code)
	}
	if _, derr := destlock.Shared.Begin("d1"); derr == nil {
		t.Error("Begin on a marked destination must fail")
	}
	for _, c := range ag.Calls() {
		if c.Command == "backup.materialize" || c.Command == "backup.manifest_read" {
			t.Errorf("restic work started on a marked destination: %s", c.Command)
		}
	}
}

func TestDestinationDelete_WithPendingBackupsIs409(t *testing.T) {
	repo := &destDelRepo{dest: &models.BackupDestination{ID: "d1", Kind: models.BackupDestinationKindLocal}}
	jobs := &pendingCountJobs{n: 2}
	h := &backupDestinationHandler{repo: repo, jobs: jobs}
	rec := call(t, adminClaims, http.MethodDelete, "/x", "", gin.Params{{Key: "id", Value: "d1"}}, h.delete)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errBackupDeleting) {
		t.Fatalf("status %d body %s, want 409 backup_deleting", rec.Code, rec.Body)
	}
	if repo.deleted {
		t.Error("the destination must stay while its backups wait for the worker")
	}
	jobs.n = 0
	rec = call(t, adminClaims, http.MethodDelete, "/x", "", gin.Params{{Key: "id", Value: "d1"}}, h.delete)
	if rec.Code != http.StatusOK || !repo.deleted {
		t.Fatalf("with nothing pending the destination goes: status %d", rec.Code)
	}
}

type destDelRepo struct {
	repository.BackupDestinationRepository
	dest    *models.BackupDestination
	deleted bool
}

func (r *destDelRepo) Get(context.Context, string) (*models.BackupDestination, error) {
	return r.dest, nil
}
func (r *destDelRepo) Delete(context.Context, string) error { r.deleted = true; return nil }

type pendingCountJobs struct {
	repository.BackupJobRepository
	n int64
}

func (p *pendingCountJobs) CountPendingDelete(context.Context, string) (int64, error) {
	return p.n, nil
}

func meCreateHandler(jobs *pruneOrderJobs, ag *forgetAgent, max uint32) *meBackupHandler {
	return &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Jobs: jobs, Agent: ag, Users: pruneOrderUsers{},
		Packages: pruneOrderPackages{pkg: &models.HostingPackage{MaxBackups: max, BackupRetentionPolicy: "reject", AllowedBackupDestinationKinds: "local"}},
	}}
}

// "Backup now" opens the destination's repository, so it answers 409
// backup_deleting while the delete worker holds the destination.
func TestMeCreate_BackupNowIsRefusedWhileTheDestinationIsMarked(t *testing.T) {
	unmark, ok := destlock.Shared.TryMark("")
	if !ok {
		t.Fatal("mark")
	}
	defer unmark()
	jobs := &pruneOrderJobs{forgetFakeJobs: &forgetFakeJobs{}}
	ag := &forgetAgent{}
	rec := pruneOrderCall(t, meCreateHandler(jobs, ag, 5), "prune-order-user")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errBackupDeleting) {
		t.Fatalf("status %d body %s, want 409 backup_deleting", rec.Code, rec.Body)
	}
	if len(jobs.created) != 0 || len(ag.calls) != 0 {
		t.Errorf("nothing may start: created=%d calls=%v", len(jobs.created), ag.calls)
	}
}

// Backups waiting for the delete worker are not counted against the limit, so
// they are bounded: a stuck worker must not let an account pile up storage.
func TestMeCreate_TooManyPendingDeletesIsRefused(t *testing.T) {
	jobs := &pruneOrderJobs{forgetFakeJobs: &forgetFakeJobs{pendingN: 4}}
	rec := pruneOrderCall(t, meCreateHandler(jobs, &forgetAgent{}, 2), "prune-order-user")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), errBackupDeleting) {
		t.Fatalf("status %d body %s, want 409 backup_deleting", rec.Code, rec.Body)
	}
	jobs = &pruneOrderJobs{forgetFakeJobs: &forgetFakeJobs{pendingN: 3}}
	if rec := pruneOrderCall(t, meCreateHandler(jobs, &forgetAgent{}, 2), "prune-order-user"); rec.Code != http.StatusCreated {
		t.Fatalf("below the bound the backup starts: status %d body %s", rec.Code, rec.Body)
	}
}
