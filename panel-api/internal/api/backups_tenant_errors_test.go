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
	if string(out.Data[0].WarningsJSON) != `["could not read /home/u/x","`+tenantWarningsDroppedText+`"]` {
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
	if len(m.Warnings) != 2 || m.Warnings[0] != "could not read /home/u/x" || m.Warnings[1] != tenantWarningsDroppedText {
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
	if string(got) != `{"warnings":["`+tenantWarningsDroppedText+`"]}` {
		t.Errorf("bad stages: %s", got)
	}
}

func TestFilterTenantWarnings_KeepsNotesAndSummarisesDropped(t *testing.T) {
	keep := []string{
		`database "x" is not in this backup — skipped`,
		"mail is not in this backup — skipped",
		"mail a@b.test: not found in this backup — skipped",
		"domain d.test: not in this backup — skipped",
		"the home stage (which holds domain files) is not in this backup — skipped",
		"nothing selected matched the backup — nothing to do",
		"restore failed — the panel log has the detail",
		"overwrite=false: nothing applied. Restore overwrites live data; re-send with overwrite=true to apply.",
		"overwrite=false: DNS not applied. re-send with overwrite=true",
		"dns d.test: A record — skipped",
		"db app (postgres): no database user is granted on it, grant one",
		`db "x": not one of your databases — skipped (create it first, then restore)`,
		"database x not present — skipped (component not installed)",
		"mail: no mailboxes for your domains in this archive — skip",
		"could not read /home/u/x",
	}
	if got := filterTenantWarnings(keep); strings.Join(got, "|") != strings.Join(keep, "|") {
		t.Errorf("allowlisted notes changed or note added: %q", got)
	}
	raw := "restic dump: exit 1 (stderr: Fatal: sftp:backup@storage.example:/srv)"
	got := filterTenantWarnings([]string{keep[0], raw})
	if len(got) != 2 || got[0] != keep[0] || got[1] != tenantWarningsDroppedText {
		t.Errorf("dropped item: %q", got)
	}
	got = filterTenantWarnings([]string{raw, "mail import: boom", keep[0]})
	if n := strings.Count(strings.Join(got, "|"), tenantWarningsDroppedText); n != 1 {
		t.Errorf("note must appear once, got %d: %q", n, got)
	}
	if got := filterTenantWarnings([]string{keep[0]}); len(got) != 1 {
		t.Errorf("no dropped item, no note: %q", got)
	}
	// the refusal runs first: a skipped note carrying restic output is dropped
	got = filterTenantWarnings([]string{"db x — skipped (stderr: storage.example)", "mail — skip restic y"})
	if len(got) != 1 || got[0] != tenantWarningsDroppedText {
		t.Errorf("stderr/restic must be refused first: %q", got)
	}
}

func TestFilterTenantWarnings_FixedTextNotWrapper(t *testing.T) {
	for _, c := range []string{backupWholeHomeText, backupRepoBusyText} {
		got := filterTenantWarnings([]string{"home: /srv/restic/repo " + c + " (wrapped)"})
		if len(got) != 1 || got[0] != c {
			t.Errorf("want exactly the fixed text, got %q", got)
		}
	}
}

func TestTenantWarningsJSON_SelectiveRestoreObject(t *testing.T) {
	got := tenantWarningsJSON(json.RawMessage(`{"applied":["a"],"skipped":["b"],"warnings":["mail is not in this backup — skipped","restic x (stderr: y)"]}`))
	var o struct {
		Applied, Skipped, Warnings []string
	}
	if err := json.Unmarshal(got, &o); err != nil {
		t.Fatal(err)
	}
	if len(o.Applied) != 1 || o.Applied[0] != "a" || len(o.Skipped) != 1 || o.Skipped[0] != "b" {
		t.Errorf("applied/skipped changed: %s", got)
	}
	if len(o.Warnings) != 2 || o.Warnings[0] != "mail is not in this backup — skipped" || o.Warnings[1] != tenantWarningsDroppedText {
		t.Errorf("warnings: %s", got)
	}
}

// Mail warnings name mailboxes and carry mail-server errors: a tenant gets one
// fixed text, whole, however many mailboxes failed.
func TestFilterTenantWarnings_MailWarningsBecomeOneFixedText(t *testing.T) {
	in := []string{
		"mail: mailbox_export_failed: bob@example.org: export folder \"Receipts\": jmap serverFail",
		"mail: mailbox_export_failed: carol@example.org: boom",
		"mail: mailbox_export_skipped:stalwart_down",
	}
	got := filterTenantWarnings(in)
	if len(got) != 1 || got[0] != tenantMailPartialText {
		t.Fatalf("got %q, want exactly [%q]", got, tenantMailPartialText)
	}
}

// An account with no mailboxes is a normal skip, not a mail problem: its
// warning must not become the "mail could not be fully backed up" note. It
// keeps its earlier handling (not on the allowlist, so it is dropped).
func TestFilterTenantWarnings_NoMailboxesIsNotMailPartial(t *testing.T) {
	got := filterTenantWarnings([]string{"mail: mailbox_export_skipped:no mailboxes"})
	for _, w := range got {
		if w == tenantMailPartialText {
			t.Fatalf("no-mailboxes skip became the mail partial text: %q", got)
		}
	}
	if len(got) != 1 || got[0] != tenantWarningsDroppedText {
		t.Fatalf("got %q, want [%q]", got, tenantWarningsDroppedText)
	}
}
