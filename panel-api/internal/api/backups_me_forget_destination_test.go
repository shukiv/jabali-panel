package api

// GH #2998: an account's own Delete, and the "prune" policy at the plan's
// backup limit, only MARK the backup's row for the background delete worker.
// Neither runs restic nor calls the agent inside the request (restic's forget
// takes the repository's exclusive lock and a prune can run for hours). The
// destination-aware forget itself is tested with the worker, in
// panel-api/internal/backupdeleter.
//
// The prune loop also counted every job row, failed and cancelled ones
// included, while the limit counts only retained backups (GH #1045). With
// enough failed rows it deleted every backup the account had.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

// forgetFakeJobs holds the account's retained backups, oldest first, plus a
// number of failed rows that count as rows but are not retained.
type forgetFakeJobs struct {
	repository.BackupJobRepository
	retained []models.BackupJob
	failed   int
	deleted  []string
	marked   []string // ids marked delete_pending
	pendingN int64    // backups of the account waiting for the delete worker
	markErr  error
}

func (f *forgetFakeJobs) CountPendingDeleteForUser(context.Context, string) (int64, error) {
	return f.pendingN, nil
}

// MarkDeletePending takes the rows out of the retained set, as the real
// repository's marker does: a pending row is not counted.
func (f *forgetFakeJobs) MarkDeletePending(_ context.Context, ids []string, _ string, _ time.Time) (int64, error) {
	if f.markErr != nil {
		return 0, f.markErr
	}
	for _, id := range ids {
		f.marked = append(f.marked, id)
		for i, j := range f.retained {
			if j.ID == id {
				f.retained = append(f.retained[:i], f.retained[i+1:]...)
				break
			}
		}
	}
	return int64(len(ids)), nil
}

func (f *forgetFakeJobs) Get(_ context.Context, id string) (*models.BackupJob, error) {
	for _, j := range f.retained {
		if j.ID == id {
			j := j
			return &j, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (f *forgetFakeJobs) ListForUser(context.Context, string, int, int) ([]models.BackupJob, int64, error) {
	return nil, int64(len(f.retained) + f.failed), nil
}

func (f *forgetFakeJobs) CountRetainedForUser(context.Context, string) (int64, error) {
	return int64(len(f.retained)), nil
}

func (f *forgetFakeJobs) CountFinishedForUser(context.Context, string) (int64, error) {
	var n int64
	for _, j := range f.retained {
		if j.Status == "" || j.Status == models.BackupJobStatusSucceeded || j.Status == models.BackupJobStatusPartial {
			n++
		}
	}
	return n, nil
}

// OldestForgettable answers like the repository: finished backups only, never
// the account's newest succeeded one. A row with no status counts as succeeded.
func (f *forgetFakeJobs) OldestForgettable(_ context.Context, _ string, _ string) (*models.BackupJob, error) {
	succeeded := func(j models.BackupJob) bool {
		return j.Status == "" || j.Status == models.BackupJobStatusSucceeded
	}
	newest := -1
	for i, j := range f.retained {
		if succeeded(j) {
			newest = i
		}
	}
	for i, j := range f.retained {
		finished := succeeded(j) || j.Status == models.BackupJobStatusPartial
		if finished && i != newest {
			j := j
			return &j, nil
		}
	}
	return nil, repository.ErrNotFound
}

func (f *forgetFakeJobs) Delete(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	for i, j := range f.retained {
		if j.ID == id {
			f.retained = append(f.retained[:i], f.retained[i+1:]...)
			break
		}
	}
	return nil
}

type forgetFakeDests struct {
	repository.BackupDestinationRepository
	dests map[string]*models.BackupDestination
	err   error
}

func (f *forgetFakeDests) Get(_ context.Context, id string) (*models.BackupDestination, error) {
	if f.err != nil {
		return nil, f.err
	}
	if d, ok := f.dests[id]; ok {
		return d, nil
	}
	return nil, repository.ErrNotFound
}

// forgetAgent records each backup.forget and answers the password tempfile
// write the way the agent does.
type forgetAgent struct {
	forgets   []map[string]any
	forgetErr error
	calls     []string // every command, in order
}

const forgetPasswordFile = "/run/jabali/restic-pw/test"

func (a *forgetAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	a.calls = append(a.calls, command)
	switch command {
	case "backup.repo.password.write_temp":
		return json.RawMessage(`{"path":"` + forgetPasswordFile + `"}`), nil
	case "backup.forget":
		a.forgets = append(a.forgets, params.(map[string]any))
		if a.forgetErr != nil {
			return nil, a.forgetErr
		}
	}
	return json.RawMessage(`{}`), nil
}

// sftpDestWithPassword is a destination with its own sealed restic password.
func sftpDestWithPassword(t *testing.T, key ssokey.Key) *models.BackupDestination {
	t.Helper()
	sealed, err := key.Seal([]byte("destination-password"))
	if err != nil {
		t.Fatal(err)
	}
	return &models.BackupDestination{
		ID: "sftp1", Kind: models.BackupDestinationKindSFTP, Enabled: true,
		URL: "sftp:backup@storage.example:/srv/restic", PasswordEnc: sealed,
	}
}

func onSFTP(id string) models.BackupJob {
	d := "sftp1"
	return models.BackupJob{ID: id, UserID: "u1", Kind: models.BackupJobKindAccountBackup,
		Status: models.BackupJobStatusSucceeded, DestinationID: &d}
}

func TestMeDeleteBackup_MarksPending_AndCallsNoAgent(t *testing.T) {
	jobs := &forgetFakeJobs{retained: []models.BackupJob{onSFTP("j1")}}
	ag := &forgetAgent{}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: jobs, Agent: ag}}

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodDelete, "/api/v1/me/backups/j1", nil)
	c.Params = gin.Params{{Key: "id", Value: "j1"}}
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
	h.delete(c)

	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"deleting"`) {
		t.Fatalf("delete: status %d, body %s, want 202 deleting", rec.Code, rec.Body.String())
	}
	if len(jobs.marked) != 1 || jobs.marked[0] != "j1" {
		t.Errorf("marked %v, want [j1]", jobs.marked)
	}
	if len(ag.calls) != 0 {
		t.Errorf("a delete must make no agent call during the request, got %v", ag.calls)
	}
	if len(jobs.deleted) != 0 {
		t.Errorf("the row stays until the worker forgot it; deleted %v", jobs.deleted)
	}
}

// The plan was lowered below what the account holds: the create forgets the
// oldest backup from its own destination, counting retained backups only
// (failed attempts do not count), then queues the new one.
func TestMeCreate_OverTheLimit_PruneMarksTheOldest_CountsRetainedOnly(t *testing.T) {
	key := ssokey.Key{9}
	dest := sftpDestWithPassword(t, key)
	// Four retained backups and ten failed attempts, at a limit of three.
	jobs := &pruneOrderJobs{forgetFakeJobs: &forgetFakeJobs{
		retained: []models.BackupJob{onSFTP("a"), onSFTP("b"), onSFTP("c"), onSFTP("d")}, failed: 10,
	}}
	ag := &forgetAgent{}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Jobs: jobs, Agent: ag, SSOKey: &key, Users: pruneOrderUsers{},
		Packages:     pruneOrderPackages{pkg: &models.HostingPackage{MaxBackups: 3, BackupRetentionPolicy: "prune", AllowedBackupDestinationKinds: "local"}},
		Destinations: &forgetFakeDests{dests: map[string]*models.BackupDestination{"sftp1": dest}},
	}}

	rec := pruneOrderCall(t, h, "prune-order-user")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body %s, want 201", rec.Code, rec.Body)
	}
	if len(jobs.marked) != 1 || jobs.marked[0] != "a" {
		t.Fatalf("marked %v, want only the oldest [a]: failed attempts don't count toward the limit", jobs.marked)
	}
	if len(ag.forgets) != 0 {
		t.Errorf("the limit must not call backup.forget in the request, got %v", ag.forgets)
	}
}

func TestMeCreate_OverTheLimit_MarkFails_KeepsTheBackupAndRefuses(t *testing.T) {
	jobs := &pruneOrderJobs{forgetFakeJobs: &forgetFakeJobs{retained: []models.BackupJob{onSFTP("a"), onSFTP("b")}, markErr: errors.New("db is read-only")}}
	ag := &forgetAgent{}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Jobs: jobs, Agent: ag, Users: pruneOrderUsers{},
		Packages: pruneOrderPackages{pkg: &models.HostingPackage{MaxBackups: 1, BackupRetentionPolicy: "prune", AllowedBackupDestinationKinds: "local"}},
		Destinations: &forgetFakeDests{dests: map[string]*models.BackupDestination{
			"sftp1": {ID: "sftp1", Kind: models.BackupDestinationKindSFTP, Enabled: true, URL: "sftp:backup@storage.example:/srv/restic"},
		}},
	}}

	rec := pruneOrderCall(t, h, "prune-order-user")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"backup_limit_reached"`) {
		t.Fatalf("status = %d body %s, want 403 backup_limit_reached", rec.Code, rec.Body)
	}
	if len(jobs.deleted) != 0 || len(jobs.created) != 0 {
		t.Errorf("the row of a backup that could not be marked must stay; deleted %v created %d", jobs.deleted, len(jobs.created))
	}
}
