package api

import (
	"net/http"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// JAB-301: a terminal migration job must reject new secret uploads — accepting
// them would write credentials for a job that will never run.
func TestTenantMigration_UploadSecretsToTerminalJob_409(t *testing.T) {
	for _, state := range []string{"done", "failed", "cancelled"} {
		h, jobs, ag := newTMHandler()
		uid := "USERA"
		owner := uid
		jobs.jobs["JOBA"] = &models.MigrationJob{ID: "JOBA", TargetUserID: &owner, State: state}

		c, w := ctxAs(uid, `{"ssh_password":"hunter2"}`, "JOBA")
		h.uploadSecrets(c)

		if w.Code != http.StatusConflict {
			t.Errorf("state %q: code=%d, want 409", state, w.Code)
		}
		if ag.last != nil {
			t.Errorf("state %q: terminal job must not write secrets to the agent", state)
		}
	}
}

// A live job still accepts secrets (guard doesn't over-reject).
func TestTenantMigration_UploadSecretsToLiveJob_OK(t *testing.T) {
	h, jobs, ag := newTMHandler()
	uid := "USERA"
	owner := uid
	jobs.jobs["JOBA"] = &models.MigrationJob{ID: "JOBA", TargetUserID: &owner, State: "validating"}

	c, w := ctxAs(uid, `{"ssh_password":"hunter2"}`, "JOBA")
	h.uploadSecrets(c)

	if w.Code != http.StatusOK {
		t.Fatalf("live job upload: code=%d (%s)", w.Code, w.Body.String())
	}
	if ag.last == nil {
		t.Error("a live job must write secrets to the agent")
	}
}

// A credential with a line break or NUL is refused before the agent is called.
func TestTenantMigration_UploadSecretsRefusesControlChars(t *testing.T) {
	for _, body := range []string{
		`{"ssh_password":"a\nb"}`, `{"ssh_password":"a\rb"}`, `{"ssh_password":"a\u0000b"}`,
		`{"plugin_token":"a\nb"}`, `{"plugin_token":"a\rb"}`, `{"plugin_token":"a\u0000b"}`,
	} {
		h, jobs, ag := newTMHandler()
		owner := "USERA"
		jobs.jobs["JOBA"] = &models.MigrationJob{ID: "JOBA", TargetUserID: &owner, State: "validating"}

		c, w := ctxAs("USERA", body, "JOBA")
		h.uploadSecrets(c)

		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: code=%d, want 400", body, w.Code)
		}
		if ag.last != nil {
			t.Errorf("%s: agent was called", body)
		}
	}
}

// plugin_token is written trimmed: a trailing newline reaches the agent, an
// inner one is refused. ssh_password is checked raw.
func TestTenantMigration_UploadSecretsPluginTokenTrimmed(t *testing.T) {
	for body, want := range map[string]int{
		`{"plugin_token":"tok\n"}`:   http.StatusOK,
		`{"plugin_token":"t\nok"}`:   http.StatusBadRequest,
		`{"ssh_password":"pw\n"}`:    http.StatusBadRequest,
		`{"plugin_token":"tok\r\n"}`: http.StatusOK,
	} {
		h, jobs, ag := newTMHandler()
		owner := "USERA"
		jobs.jobs["JOBA"] = &models.MigrationJob{ID: "JOBA", TargetUserID: &owner, State: "validating"}

		c, w := ctxAs("USERA", body, "JOBA")
		h.uploadSecrets(c)

		if w.Code != want {
			t.Errorf("%s: code=%d, want %d", body, w.Code, want)
		}
		if (want == http.StatusOK) != (ag.last != nil) {
			t.Errorf("%s: agent called = %v", body, ag.last != nil)
		}
	}
}
