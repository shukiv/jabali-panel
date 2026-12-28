package api

// One restore into an account at a time: a restore from an uploaded archive
// is refused while a snapshot restore or another upload restore into the
// account is queued or running, and a snapshot restore is refused while an
// upload restore into the account runs. The refusal is the snapshot
// restore's own 409 restore_in_progress.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// heldRestoreAgent answers an upload restore's agent calls; restore_from_tar
// counts itself and waits for release (nil: no wait).
func heldRestoreAgent(release <-chan struct{}, restores *atomic.Int32) *mockAgent {
	return &mockAgent{callFn: func(ctx context.Context, cmd string, _ any) (json.RawMessage, error) {
		switch cmd {
		case "agent.version":
			return json.RawMessage(`{"version":"x","capabilities":[` + capsNew + `]}`), nil
		case "backup.inspect_uploaded_tar":
			return json.RawMessage(`{"allowlist_supported":true,"preflight_supported":true,"user":{"username":"alice"}}`), nil
		case "backup.restore_from_tar":
			restores.Add(1)
			if release != nil {
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return json.RawMessage(`{"applied":["home"],"upload_confinement_enforced":true,"db_allowlist_enforced":true,"mail_allowlist_enforced":true}`), nil
		}
		return nil, fmt.Errorf("unexpected %s", cmd)
	}}
}

// restoreGateUsers is the account T with a hosting package, and restoreGatePackages the
// package that includes backups: the tenant backup gate needs both resolved.
type restoreGateUsers struct{ ucUsers }

func (g restoreGateUsers) FindByID(ctx context.Context, id string) (*models.User, error) {
	u, err := g.ucUsers.FindByID(ctx, id)
	if err == nil {
		pkg := "pkg-backups"
		u.PackageID = &pkg
	}
	return u, err
}

type restoreGatePackages struct{ repository.PackageRepository }

func (restoreGatePackages) FindByID(_ context.Context, id string) (*models.HostingPackage, error) {
	return &models.HostingPackage{ID: id, MaxBackups: 5}, nil
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("timed out waiting: " + what)
}

func tenantUploadFixture(t *testing.T, userID string, uploadIDs ...string) {
	t.Helper()
	restoreUploadDir = t.TempDir()
	t.Cleanup(func() { restoreUploadDir = "/var/lib/jabali-uploads" })
	for _, id := range uploadIDs {
		if err := os.WriteFile(restoreUploadTenantPath(userID, id), []byte("archive"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func noOutcome(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err == nil {
		t.Errorf("a refused restore wrote its outcome %s", path)
	}
}

func TestTenantUploadRestore_RefusedWhileARestoreJobIsPending(t *testing.T) {
	const me = "GUARDU8"
	tenantUploadFixture(t, me, "upload0001")
	var restores atomic.Int32
	jobs := &guardJobsRepo{active: map[string]bool{models.BackupJobKindAccountRestore + ":" + me: true}}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Agent: heldRestoreAgent(nil, &restores), Users: restoreGateUsers{}, Packages: restoreGatePackages{}, Jobs: jobs}}

	w := keRequest(t, h.restoreUploadApply, me, false, map[string]any{"upload_id": "upload0001", "overwrite": true})

	want409(t, w, "restore_in_progress")
	if restores.Load() != 0 {
		t.Errorf("restore_from_tar ran %d times, want none", restores.Load())
	}
	noOutcome(t, restoreUploadTenantOutcomePath(me, "upload0001"))
}

func TestTenantUploadRestore_OneRestoreIntoTheAccountAtATime(t *testing.T) {
	const me = "GUARDU7"
	tenantUploadFixture(t, me, "upload0001", "upload0002", "upload0003")
	release := make(chan struct{})
	var restores atomic.Int32
	jobs := &guardJobsRepo{run: []models.BackupJob{{ID: "bk7", UserID: me, Status: models.BackupJobStatusSucceeded, SnapshotID: "s7"}}}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Agent: heldRestoreAgent(release, &restores), Users: restoreGateUsers{}, Packages: restoreGatePackages{}, Jobs: jobs}}
	apply := func(id string) *httptest.ResponseRecorder {
		return keRequest(t, h.restoreUploadApply, me, false, map[string]any{"upload_id": id, "overwrite": true})
	}

	if w := apply("upload0001"); w.Code != http.StatusAccepted {
		t.Fatalf("first restore: status %d body %s", w.Code, w.Body)
	}
	waitUntil(t, "the first restore to run", func() bool { return restores.Load() == 1 })

	// Another upload restore while it runs.
	want409(t, apply("upload0002"), "restore_in_progress")
	noOutcome(t, restoreUploadTenantOutcomePath(me, "upload0002"))
	// A snapshot restore while it runs.
	want409(t, guardCallAs(t, me, h.restoreSelective, `{"home":true}`, gin.Params{{Key: "id", Value: "bk7"}}), "restore_in_progress")
	if len(jobs.created) != 0 || restores.Load() != 1 {
		t.Fatalf("created %d jobs and ran %d restores, want none and 1", len(jobs.created), restores.Load())
	}
	if o, err := readRestoreUploadOutcome(restoreUploadTenantOutcomePath(me, "upload0001")); err != nil || o.Status != "restoring" {
		t.Errorf("the running restore's outcome %+v (%v), want restoring", o, err)
	}

	// Once it ends, the account takes a restore again.
	close(release)
	waitTenantRestoreEnds(t, restoreUploadTenantOutcomePath(me, "upload0001"))
	waitUntil(t, "the account's slot", func() bool { return !uploadRestoreRunning(me) })
	if w := apply("upload0003"); w.Code != http.StatusAccepted {
		t.Fatalf("restore after the first ended: status %d body %s", w.Code, w.Body)
	}
	waitTenantRestoreEnds(t, restoreUploadTenantOutcomePath(me, "upload0003"))
	waitUntil(t, "the account's slot", func() bool { return !uploadRestoreRunning(me) })
}

func adminUploadHandler(t *testing.T, ag *mockAgent, jobs *guardJobsRepo) *backupHandler {
	t.Helper()
	restoreUploadDir = t.TempDir()
	t.Cleanup(func() { restoreUploadDir = "/var/lib/jabali-uploads" })
	cfg := ucConfig()
	cfg.Agent = ag
	cfg.Users = ubUsers{}
	cfg.Jobs = jobs
	cfg.Destinations = guardDests{}
	cfg.ServerSettings = &fakeSettingsRepo{s: allFeaturesOn()}
	return &backupHandler{cfg: cfg}
}

// The admin's upload restore into alice (user id T) shares the guard.
func TestAdminUploadRestore_RefusedWhileARestoreJobIsPending(t *testing.T) {
	var restores atomic.Int32
	jobs := &guardJobsRepo{active: map[string]bool{models.BackupJobKindAccountRestore + ":T": true}}
	h := adminUploadHandler(t, heldRestoreAgent(nil, &restores), jobs)
	stage(t, "upload0001")

	w := keRequest(t, h.restoreUploadApply, ubAdmin, true, map[string]any{"upload_id": "upload0001", "target_username": "alice", "overwrite": true})

	want409(t, w, "restore_in_progress")
	if restores.Load() != 0 {
		t.Errorf("restore_from_tar ran %d times, want none", restores.Load())
	}
	noOutcome(t, restoreUploadOutcomePath(ubAdmin, "upload0001"))
}

func TestAdminUploadRestore_OneRestoreIntoTheAccountAtATime(t *testing.T) {
	release := make(chan struct{})
	var restores atomic.Int32
	jobs := &guardJobsRepo{}
	h := adminUploadHandler(t, heldRestoreAgent(release, &restores), jobs)
	stage(t, "upload0001")
	stage(t, "upload0002")
	apply := func(id string) *httptest.ResponseRecorder {
		return keRequest(t, h.restoreUploadApply, ubAdmin, true, map[string]any{"upload_id": id, "target_username": "alice", "overwrite": true})
	}

	if w := apply("upload0001"); w.Code != http.StatusAccepted {
		t.Fatalf("first restore: status %d body %s", w.Code, w.Body)
	}
	waitUntil(t, "the first restore to run", func() bool { return restores.Load() == 1 })

	want409(t, apply("upload0002"), "restore_in_progress")
	want409(t, guardCall(t, h.restore, `{"manifest_snapshot_id":"snap1","target_user_id":"T"}`, nil), "restore_in_progress")
	if len(jobs.created) != 0 || restores.Load() != 1 {
		t.Fatalf("created %d jobs and ran %d restores, want none and 1", len(jobs.created), restores.Load())
	}

	close(release)
	waitUploadOutcome(t, restoreUploadOutcomePath(ubAdmin, "upload0001"))
	if w := apply("upload0002"); w.Code != http.StatusAccepted {
		t.Fatalf("restore after the first ended: status %d body %s", w.Code, w.Body)
	}
	waitUploadOutcome(t, restoreUploadOutcomePath(ubAdmin, "upload0002"))
}

// A kept backup's restore into an account with a restore running is refused
// before the backup is claimed, so the backup's own state stays as it was.
func TestRestoreUploadedBackup_RefusedWhileARestoreRuns(t *testing.T) {
	e := newUBEnv(t, &ubAgent{})
	b := keep(t, e, models.UploadedBackupKeep)
	done, ok := uploadRestores.TryAcquire("T")
	if !ok {
		t.Fatal("alice's slot is taken")
	}
	defer done()

	w := e.do(t, http.MethodPost, "/api/v1/admin/uploaded-backups/"+b.ID+"/restore", map[string]any{"target_username": "alice", "overwrite": true})

	want409(t, w, "restore_in_progress")
	if got := e.repo.get(b.ID); got == nil || got.RestoreStatus != b.RestoreStatus {
		t.Errorf("backup restore status %+v, want it as it was (%q)", got, b.RestoreStatus)
	}
}

// A full server restore leaves out an account with another restore running,
// and says so.
func TestRunFullRestore_LeavesOutAnAccountWithARestoreRunning(t *testing.T) {
	restored := false
	ag := &mockAgent{callFn: func(_ context.Context, cmd string, _ any) (json.RawMessage, error) {
		switch cmd {
		case "system.fullbackup.extract_uploaded":
			return json.RawMessage(`{"stage":"/var/lib/jabali-uploads/fullrestore-X","users":[` +
				`{"username":"alice","inner_path":"/var/lib/jabali-uploads/fullrestore-X/users/alice.tar.zst"}]}`), nil
		case "backup.restore_from_tar":
			restored = true
			return json.RawMessage(`{"applied":["home"]}`), nil
		case "system.fullbackup.cleanup_stage":
			return json.RawMessage(`{"cleaned":"x"}`), nil
		}
		return nil, fmt.Errorf("unexpected agent call %q", cmd)
	}}
	h := &backupHandler{cfg: BackupHandlerConfig{Agent: ag, Users: fullRestoreUsers{}, Jobs: &guardJobsRepo{}}}
	done, ok := uploadRestores.TryAcquire("UA")
	if !ok {
		t.Fatal("alice's slot is taken")
	}
	defer done()
	marker := fullMarker(t)

	h.runFullRestore("/x/container.tar.zst", marker, fullRestoreApplyRequest{})

	o := readFullOutcome(t, marker)
	if restored {
		t.Error("alice was restored while another restore into her account ran")
	}
	if joined := strings.Join(o.Packed, " | "); !strings.Contains(joined, "alice: a restore into this account is already queued or running — skipped") {
		t.Errorf("packed %q, want alice left out with the reason", joined)
	}
}
