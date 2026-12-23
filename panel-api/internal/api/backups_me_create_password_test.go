package api

// A tenant's on-demand backup (POST /me/backups) sent no per-destination repo
// password, so the agent used the shared legacy one: it could not open a repo
// that has its own password, or initialised a new one with the wrong password.
// It now sends the destination's own password the way the admin path does.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

const meCreatePasswordFile = "/run/jabali/restic-pw/me-create"

type meCreateCall struct {
	method string
	params map[string]any
}

type meCreateAgent struct {
	mu           sync.Mutex
	calls        []meCreateCall
	writeTempErr error
}

func (a *meCreateAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, _ := params.(map[string]any)
	a.calls = append(a.calls, meCreateCall{method, p})
	if method == "backup.repo.password.write_temp" {
		if a.writeTempErr != nil {
			return nil, a.writeTempErr
		}
		return json.RawMessage(`{"path":"` + meCreatePasswordFile + `"}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (a *meCreateAgent) find(method string) *meCreateCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.calls {
		if a.calls[i].method == method {
			return &a.calls[i]
		}
	}
	return nil
}

type meCreateJobs struct {
	stubBackupJobs
	failed []string
}

func (j *meCreateJobs) MarkFinished(_ context.Context, id, status, _, _ string, _, _ uint64, _, _ json.RawMessage, _ string) error {
	if status == models.BackupJobStatusFailed {
		j.failed = append(j.failed, id)
	}
	return nil
}

func runMeCreate(t *testing.T, dest *models.BackupDestination, ag *meCreateAgent, key *ssokey.Key) (*httptest.ResponseRecorder, *meCreateJobs) {
	t.Helper()
	jobs := &meCreateJobs{}
	h := &meBackupHandler{cfg: MeBackupsHandlerConfig{
		Users:        stubBackupUsers{u: &models.User{ID: "u1", IsAdmin: true, Email: "a@x.tld"}},
		Destinations: stubBackupDests{d: dest},
		Jobs:         jobs,
		Agent:        ag,
		SSOKey:       key,
	}}
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := `{"content":"full","compression":"off"}`
	if dest != nil {
		body = `{"destination_id":"` + dest.ID + `","content":"full","compression":"off"}`
	}
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/me/backups", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
	h.create(c)
	return rec, jobs
}

func TestMeCreateBackup_SendsDestinationPassword(t *testing.T) {
	key := ssokey.Key{9}
	sealed, err := key.Seal([]byte("destination-password"))
	if err != nil {
		t.Fatal(err)
	}
	dest := &models.BackupDestination{ID: "d1", Enabled: true, Kind: models.BackupDestinationKindSFTP,
		URL: "sftp:backup@storage.example:/srv/restic", PasswordEnc: sealed}
	ag := &meCreateAgent{}
	rec, _ := runMeCreate(t, dest, ag, &key)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	wt := ag.find("backup.repo.password.write_temp")
	if wt == nil {
		t.Fatal("the destination's password was not written to a tempfile")
	}
	if wt.params["password"] != "destination-password" {
		t.Errorf("write_temp got the wrong password: %v", wt.params)
	}
	bc := ag.find("backup.create")
	if bc == nil {
		t.Fatal("backup.create not called")
	}
	if bc.params["password_file"] != meCreatePasswordFile {
		t.Errorf("backup.create password_file = %v, want %q", bc.params["password_file"], meCreatePasswordFile)
	}
	if ag.find("backup.repo.password.cleanup_temp") != nil {
		t.Error("backup.create is async: the agent owns the tempfile, the panel must not clean it up")
	}
}

func TestMeCreateBackup_DestinationWithoutPassword_NoPasswordFile(t *testing.T) {
	key := ssokey.Key{9}
	dest := &models.BackupDestination{ID: "d1", Enabled: true, Kind: models.BackupDestinationKindSFTP,
		URL: "sftp:backup@storage.example:/srv/restic"}
	ag := &meCreateAgent{}
	rec, _ := runMeCreate(t, dest, ag, &key)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if ag.find("backup.repo.password.write_temp") != nil {
		t.Error("no write_temp expected for a destination without its own password")
	}
	bc := ag.find("backup.create")
	if bc == nil {
		t.Fatal("backup.create not called")
	}
	if _, ok := bc.params["password_file"]; ok {
		t.Errorf("password_file must be absent, got %v", bc.params["password_file"])
	}
}

func TestMeCreateBackup_LocalRepo_Unchanged(t *testing.T) {
	key := ssokey.Key{9}
	ag := &meCreateAgent{}
	rec, _ := runMeCreate(t, nil, ag, &key)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	if ag.find("backup.repo.password.write_temp") != nil {
		t.Error("no write_temp expected for the local repo")
	}
	bc := ag.find("backup.create")
	if bc == nil {
		t.Fatal("backup.create not called")
	}
	for _, k := range []string{"password_file", "repo_url"} {
		if _, ok := bc.params[k]; ok {
			t.Errorf("local backup must not carry %s", k)
		}
	}
}

func TestMeCreateBackup_WriteTempFails_JobFailed502(t *testing.T) {
	key := ssokey.Key{9}
	sealed, err := key.Seal([]byte("destination-password"))
	if err != nil {
		t.Fatal(err)
	}
	dest := &models.BackupDestination{ID: "d1", Enabled: true, Kind: models.BackupDestinationKindSFTP,
		URL: "sftp:backup@storage.example:/srv/restic", PasswordEnc: sealed}
	ag := &meCreateAgent{writeTempErr: errors.New("disk full")}
	rec, jobs := runMeCreate(t, dest, ag, &key)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502; body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "agent_call_failed") {
		t.Errorf("body %s lacks agent_call_failed", rec.Body.String())
	}
	if len(jobs.failed) != 1 {
		t.Errorf("job must be marked failed once, got %v", jobs.failed)
	}
	if ag.find("backup.create") != nil {
		t.Error("backup.create must not run when the password tempfile failed")
	}
}

var _ repository.BackupJobRepository = (*meCreateJobs)(nil)
