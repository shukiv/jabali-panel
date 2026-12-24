package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const rawResticErr = "restic restore: exit 1 (stderr: Fatal: unable to open repository at sftp:backup@storage.example:/srv/restic)"

func tenantDownload(t *testing.T, err error, tenant bool) *httptest.ResponseRecorder {
	t.Helper()
	c, w := newGateCtx()
	ag := agent.NewMockClient().OnError("backup.materialize", err)
	job := &models.BackupJob{ID: "job-done", Status: models.BackupJobStatusSucceeded, SnapshotID: "snap1"}
	streamBackupArtifact(c, ag, job, "", nil, tenant, noopLogErr)
	return w
}

func TestStreamBackupArtifact_WholeHomeRefusalIs409(t *testing.T) {
	err := &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: backupWholeHomeText}
	for _, tenant := range []bool{true, false} {
		w := tenantDownload(t, err, tenant)
		if w.Code != http.StatusConflict {
			t.Fatalf("tenant=%v: want 409, got %d %s", tenant, w.Code, w.Body)
		}
		var b map[string]string
		_ = json.Unmarshal(w.Body.Bytes(), &b)
		if b["error"] != "backup_needs_remake" || b["detail"] != backupWholeHomeText {
			t.Fatalf("tenant=%v: body %s", tenant, w.Body)
		}
	}
}

func TestStreamBackupArtifact_TenantErrorIsFixedText(t *testing.T) {
	w := tenantDownload(t, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: rawResticErr}, true)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("want 500, got %d", w.Code)
	}
	body := w.Body.String()
	for _, bad := range []string{"storage.example", "stderr", "restic "} {
		if strings.Contains(body, bad) {
			t.Errorf("tenant body leaks %q: %s", bad, body)
		}
	}
	if !strings.Contains(body, tenantBackupReadText) || !strings.Contains(body, "restic_restore_failed") {
		t.Errorf("body: %s", body)
	}
}

func TestStreamBackupArtifact_AdminErrorStaysRaw(t *testing.T) {
	w := tenantDownload(t, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: rawResticErr}, false)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "storage.example") {
		t.Fatalf("admin must keep the raw text: %d %s", w.Code, w.Body)
	}
}

type listJobsStub struct {
	repository.BackupJobRepository
	rows []models.BackupJob
}

func (s listJobsStub) ListForUser(context.Context, string, int, int) ([]models.BackupJob, int64, error) {
	return s.rows, int64(len(s.rows)), nil
}

func TestMeBackupList_ErrorsAndWarningsAreFixed(t *testing.T) {
	busy := "backup: the backup repository is busy (another backup, restore, or cleanup is running) — try again in a few minutes"
	rows := []models.BackupJob{
		{ID: "raw", ErrorText: "restic backup: exit 1 (stderr: Fatal: sftp:backup@storage.example:/srv/restic)",
			WarningsJSON: json.RawMessage(`["could not read /home/u/x","restic backup: exit 3 (stderr: storage.example)"]`)},
		{ID: "busy", ErrorText: busy},
		{ID: "home", ErrorText: "agent: failed_precondition: " + backupWholeHomeText},
	}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{Jobs: listJobsStub{rows: rows}}}
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/me/backups", nil)
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
	h.list(c)

	var out struct {
		Data []models.BackupJob `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Data) != 3 {
		t.Fatalf("body %s err %v", w.Body, err)
	}
	if out.Data[0].ErrorText != tenantBackupFailedText {
		t.Errorf("raw error: %q", out.Data[0].ErrorText)
	}
	if string(out.Data[0].WarningsJSON) != `["could not read /home/u/x"]` {
		t.Errorf("warnings: %s", out.Data[0].WarningsJSON)
	}
	if out.Data[1].ErrorText != backupRepoBusyText {
		t.Errorf("busy: %q", out.Data[1].ErrorText)
	}
	if out.Data[2].ErrorText != backupWholeHomeText {
		t.Errorf("whole home: %q", out.Data[2].ErrorText)
	}
	if strings.Contains(w.Body.String(), "storage.example") {
		t.Errorf("list leaks the repository: %s", w.Body)
	}
	if rows[0].ErrorText == tenantBackupFailedText {
		t.Error("stored row was mutated")
	}
}

func TestMeBackupPrepareStatus_ErrorIsFixedText(t *testing.T) {
	old := downloadPrepMarkerDir
	downloadPrepMarkerDir = t.TempDir()
	t.Cleanup(func() { downloadPrepMarkerDir = old })
	writeDownloadPrepOutcome(downloadPrepMarkerPath("j1"), downloadPrepOutcome{Status: "failed", Error: rawResticErr})
	writeDownloadPrepOutcome(downloadPrepMarkerPath("j2"), downloadPrepOutcome{Status: "failed", Error: "agent: failed_precondition: " + backupWholeHomeText})

	get := func(id string, tenant bool) string {
		c, w := newGateCtx()
		serveDownloadPrepStatus(c, id, tenant)
		return w.Body.String()
	}
	if b := get("j1", true); strings.Contains(b, "storage.example") || !strings.Contains(b, tenantBackupFailedText) {
		t.Errorf("tenant prepare-status: %s", b)
	}
	if b := get("j2", true); !strings.Contains(b, backupWholeHomeText) {
		t.Errorf("whole-home text must stay: %s", b)
	}
	if b := get("j1", false); !strings.Contains(b, "storage.example") {
		t.Errorf("admin prepare-status must stay raw: %s", b)
	}
}

func TestTenantManifestJSON_TopLevelWarningsAndNeverRaw(t *testing.T) {
	got := tenantManifestJSON(json.RawMessage(`{"warnings":["could not read /home/u/x","restic backup: exit 3 (stderr: Fatal: unable to open repository at sftp:backup@storage.example:/srv/restic)"],"stages":[{"name":"home","error":"restic x (stderr: storage.example)","warnings":"bad"}]}`))
	var m struct {
		Warnings []string `json:"warnings"`
		Stages   []map[string]json.RawMessage
	}
	if err := json.Unmarshal(got, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Warnings) != 1 || m.Warnings[0] != "could not read /home/u/x" {
		t.Errorf("top-level warnings: %s", got)
	}
	if _, ok := m.Stages[0]["warnings"]; ok {
		t.Errorf("wrong-typed stage warnings must be dropped: %s", got)
	}
	if strings.Contains(string(got), "storage.example") {
		t.Errorf("leak: %s", got)
	}
	if got := tenantManifestJSON(json.RawMessage(`not json`)); string(got) != "" {
		t.Errorf("non-JSON must not pass through: %q", got)
	}
	got = tenantManifestJSON(json.RawMessage(`{"stages":"x","warnings":["restic ..."]}`))
	if string(got) != `{"warnings":[]}` {
		t.Errorf("bad stages: %s", got)
	}
}
