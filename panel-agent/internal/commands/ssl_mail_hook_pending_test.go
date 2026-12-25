package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-agent/internal/certbot"
)

const hookTestDomainID = "01HZZZZZZZZZZZZZZZZZZZZZZZ"

type hookHarness struct {
	dir      string
	skipped  bool
	hookErr  error
	hookRuns int
}

func newHookHarness(t *testing.T) *hookHarness {
	t.Helper()
	h := &hookHarness{dir: filepath.Join(t.TempDir(), "pending")}
	origRunner, origHook := newMailIssueRunner, runMailDomainDeployHookFn
	origDir, origUID := mailCertHookPendingDir, mailCertHookPendingUID
	t.Cleanup(func() {
		newMailIssueRunner, runMailDomainDeployHookFn = origRunner, origHook
		mailCertHookPendingDir, mailCertHookPendingUID = origDir, origUID
	})
	mailCertHookPendingDir = h.dir
	mailCertHookPendingUID = os.Getuid()
	now := time.Now().UTC()
	newMailIssueRunner = func() panelCertIssuer {
		return fakeMailIssuer{res: &certbot.Result{
			CertPath:  "/etc/letsencrypt/live/mail.example.test/fullchain.pem",
			IssuedAt:  now,
			ExpiresAt: now.Add(60 * 24 * time.Hour),
			Skipped:   h.skipped,
		}}
	}
	runMailDomainDeployHookFn = func(context.Context, string, string, string) error {
		h.hookRuns++
		return h.hookErr
	}
	return h
}

func (h *hookHarness) run(t *testing.T, skipped bool, hookErr error) sslMailIssueResponse {
	t.Helper()
	h.skipped, h.hookErr = skipped, hookErr
	params, err := json.Marshal(map[string]any{
		"domain": "example.test", "domain_id": hookTestDomainID,
		"email": "admin@example.test", "skip_dns": true, "webroot": t.TempDir(),
	})
	require.NoError(t, err)
	out, err := sslMailIssueHandler(context.Background(), params)
	require.NoError(t, err)
	resp, ok := out.(sslMailIssueResponse)
	require.True(t, ok)
	return resp
}

func (h *hookHarness) markerExists() bool {
	_, err := os.Lstat(filepath.Join(h.dir, hookTestDomainID))
	return err == nil
}

func TestSSLMailIssue_FailedHookSetsMarkerAndSkippedRetriesOnce(t *testing.T) {
	h := newHookHarness(t)

	resp := h.run(t, false, errors.New("boom"))
	assert.Contains(t, resp.Detail, "deploy-hook failed")
	require.True(t, h.markerExists(), "failed hook must leave a marker")
	fi, err := os.Stat(filepath.Join(h.dir, hookTestDomainID))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	di, err := os.Stat(h.dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), di.Mode().Perm())
	assert.Equal(t, 1, h.hookRuns)

	// Skipped + marker: hook runs once, marker cleared, no Detail.
	resp = h.run(t, true, nil)
	assert.Empty(t, resp.Detail)
	assert.Equal(t, 2, h.hookRuns)
	assert.False(t, h.markerExists())

	// Skipped again: no hook.
	h.run(t, true, nil)
	assert.Equal(t, 2, h.hookRuns)
}

func TestSSLMailIssue_SkippedHookFailureKeepsMarkerAndReturnsDetail(t *testing.T) {
	h := newHookHarness(t)
	h.run(t, false, errors.New("boom"))
	resp := h.run(t, true, errors.New("still broken"))
	assert.Contains(t, resp.Detail, "still broken")
	assert.True(t, h.markerExists())
	assert.Equal(t, 2, h.hookRuns)
}

func TestSSLMailIssue_MarkerDirSymlinkIsRefused(t *testing.T) {
	h := newHookHarness(t)
	target := t.TempDir()
	require.NoError(t, os.Symlink(target, h.dir))

	resp := h.run(t, false, errors.New("boom"))
	assert.Contains(t, resp.Detail, "retry marker")
	entries, err := os.ReadDir(target)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing may be written through a symlinked marker dir")
}

func TestSSLMailIssue_MarkerDirWrongOwnerIsRefused(t *testing.T) {
	h := newHookHarness(t)
	mailCertHookPendingUID = os.Getuid() + 1
	resp := h.run(t, false, errors.New("boom"))
	assert.Contains(t, resp.Detail, "retry marker")
	assert.False(t, h.markerExists())
}

func TestSSLMailIssue_NonULIDDomainIDWritesNoMarker(t *testing.T) {
	h := newHookHarness(t)
	require.Error(t, setMailCertHookPending("../etc/passwd"))
	_, err := os.Lstat(h.dir)
	assert.True(t, os.IsNotExist(err))
}
