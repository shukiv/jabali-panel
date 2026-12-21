package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// This file characterizes the exact SSH agent wire the REST PATCH dispatches:
// system.set_ssh_config (sshd port + password-auth, touched-based re-sync) and
// system.set_ssh_sandbox_mode (shell-sandbox mode + default image + syslog,
// value-diff). Config re-syncs on every touch, while sandbox dispatches on a
// real change to any of its fields.

// --- system.set_ssh_config: touched-based re-sync ---

func TestServerSettingsPatch_SSHConfig_Wire(t *testing.T) {
	t.Run("port change fires with full param set", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHPasswordAuth: false, SSHUserPasswordAuth: false}
		m := patchSettings(t, existing, map[string]any{"ssh_port": 2222}, "system.set_ssh_config")
		require.Equal(t, map[string]any{
			"port":               float64(2222),
			"password_auth":      false,
			"user_password_auth": false,
		}, moduleCallParams(t, m, "system.set_ssh_config"))
	})
	t.Run("password_auth change fires", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHPasswordAuth: false, SSHUserPasswordAuth: false}
		m := patchSettings(t, existing, map[string]any{"ssh_password_auth": true}, "system.set_ssh_config")
		require.Equal(t, map[string]any{
			"port":               float64(22),
			"password_auth":      true,
			"user_password_auth": false,
		}, moduleCallParams(t, m, "system.set_ssh_config"))
	})
	t.Run("user_password_auth change fires", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHPasswordAuth: false, SSHUserPasswordAuth: false}
		m := patchSettings(t, existing, map[string]any{"ssh_user_password_auth": true}, "system.set_ssh_config")
		require.Equal(t, map[string]any{
			"port":               float64(22),
			"password_auth":      false,
			"user_password_auth": true,
		}, moduleCallParams(t, m, "system.set_ssh_config"))
	})
	// The re-sync semantic: an operator re-saving an unchanged ssh field still
	// re-applies the file, so a drifted sshd_config can be healed by re-submitting.
	t.Run("touched but unchanged still re-syncs", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHPasswordAuth: false, SSHUserPasswordAuth: false}
		m := patchSettings(t, existing, map[string]any{"ssh_port": 22}, "system.set_ssh_config")
		require.Equal(t, map[string]any{
			"port":               float64(22),
			"password_auth":      false,
			"user_password_auth": false,
		}, moduleCallParams(t, m, "system.set_ssh_config"))
	})
	t.Run("untouched patch does not fire", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHPasswordAuth: false, SSHUserPasswordAuth: false}
		m := patchSettings(t, existing, map[string]any{"postgres_enabled": false})
		requireNoCommand(t, m, "system.set_ssh_config")
	})
}

// --- system.set_ssh_sandbox_mode: value-diff, no re-sync ---

func TestServerSettingsPatch_SSHSandboxMode_RejectsNspawn(t *testing.T) {
	existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHSandboxMode: "bubblewrap"}
	m := agent.NewMockClient().On("system.set_ssh_sandbox_mode", map[string]any{"status": "ok"})
	rec, repo := patchSettingsRaw(t, existing, m, map[string]any{"ssh_sandbox_mode": "nspawn"})

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	code, detail := settingsErrorBody(t, rec)
	require.Equal(t, "ssh_sandbox_mode_unavailable", code)
	require.Contains(t, detail, "use bubblewrap")
	require.Equal(t, "bubblewrap", repo.getResult.SSHSandboxMode)
	requireNoCommand(t, m, "system.set_ssh_sandbox_mode")
}

func TestServerSettingsPatch_SSHSandbox_Wire(t *testing.T) {
	t.Run("switching from nspawn to bubblewrap persists and dispatches", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHSandboxMode: "nspawn", DefaultNspawnImageVersion: "debian-12"}
		m := agent.NewMockClient().On("system.set_ssh_sandbox_mode", map[string]any{"status": "ok"})
		rec, repo := patchSettingsRaw(t, existing, m, map[string]any{"ssh_sandbox_mode": "bubblewrap"})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, "bubblewrap", repo.getResult.SSHSandboxMode)
		require.Equal(t, map[string]any{
			"mode":          "bubblewrap",
			"default_image": "debian-12",
			"syslog":        false,
		}, moduleCallParams(t, m, "system.set_ssh_sandbox_mode"))
	})
	t.Run("image change alone fires", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHSandboxMode: "nspawn", DefaultNspawnImageVersion: "debian-12"}
		m := patchSettings(t, existing, map[string]any{"default_nspawn_image_version": "debian-13"}, "system.set_ssh_sandbox_mode")
		require.Equal(t, map[string]any{
			"mode":          "nspawn",
			"default_image": "debian-13",
			"syslog":        false,
		}, moduleCallParams(t, m, "system.set_ssh_sandbox_mode"))
	})
	// ADR-0177: the log-socket opt-in alone fires the sandbox verb with it on.
	t.Run("syslog opt-in alone fires", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHSandboxMode: "nspawn", DefaultNspawnImageVersion: "debian-12"}
		m := agent.NewMockClient().On("system.set_ssh_sandbox_mode", map[string]any{"status": "ok"})
		rec, repo := patchSettingsRaw(t, existing, m, map[string]any{"ssh_sandbox_syslog": true})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.True(t, repo.getResult.SSHSandboxSyslog)
		require.Equal(t, "nspawn", repo.getResult.SSHSandboxMode)
		require.Equal(t, map[string]any{
			"mode":          "nspawn",
			"default_image": "debian-12",
			"syslog":        true,
		}, moduleCallParams(t, m, "system.set_ssh_sandbox_mode"))
	})
	// The value-diff semantic: re-submitting the same sandbox mode does NOT fire
	// (unlike ssh_config, which re-syncs on any touch).
	t.Run("same value re-submitted does not fire", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHSandboxMode: "nspawn", DefaultNspawnImageVersion: "debian-12"}
		m := patchSettings(t, existing, map[string]any{"ssh_sandbox_mode": "nspawn"})
		requireNoCommand(t, m, "system.set_ssh_sandbox_mode")
	})
	t.Run("untouched patch does not fire", func(t *testing.T) {
		existing := &models.ServerSettings{ID: 1, SSHPort: 22, SSHSandboxMode: "nspawn", DefaultNspawnImageVersion: "debian-12"}
		m := patchSettings(t, existing, map[string]any{"postgres_enabled": false})
		requireNoCommand(t, m, "system.set_ssh_sandbox_mode")
	})
}
