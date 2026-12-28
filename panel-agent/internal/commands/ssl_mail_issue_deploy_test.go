package commands

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-agent/internal/certbot"
)

type fakeMailIssuer struct{ res *certbot.Result }

func (f fakeMailIssuer) Issue(string, string, string, bool, []string) (*certbot.Result, error) {
	return f.res, nil
}

func runMailIssueWithFakes(t *testing.T, skipped bool) (hookCalls int, resp sslMailIssueResponse) {
	t.Helper()
	origRunner, origHook := newMailIssueRunner, runMailDomainDeployHookFn
	t.Cleanup(func() { newMailIssueRunner, runMailDomainDeployHookFn = origRunner, origHook })
	now := time.Now().UTC()
	newMailIssueRunner = func() panelCertIssuer {
		return fakeMailIssuer{res: &certbot.Result{
			CertPath:  "/etc/letsencrypt/live/mail.example.test/fullchain.pem",
			IssuedAt:  now,
			ExpiresAt: now.Add(60 * 24 * time.Hour),
			Skipped:   skipped,
		}}
	}
	runMailDomainDeployHookFn = func(context.Context, string, string, string) error {
		hookCalls++
		return nil
	}
	params, err := json.Marshal(map[string]any{
		"domain":    "example.test",
		"domain_id": "01TESTDOMAINID",
		"email":     "admin@example.test",
		"skip_dns":  true,
		"webroot":   t.TempDir(),
	})
	require.NoError(t, err)
	out, err := sslMailIssueHandler(context.Background(), params)
	require.NoError(t, err)
	resp, ok := out.(sslMailIssueResponse)
	require.True(t, ok)
	return hookCalls, resp
}

func TestSSLMailIssue_SkippedResultDoesNotRunDeployHook(t *testing.T) {
	calls, resp := runMailIssueWithFakes(t, true)
	assert.Equal(t, 0, calls, "a kept certificate must not restart the mail server")
	assert.Equal(t, "issued", resp.Outcome)
	assert.Equal(t, "/etc/letsencrypt/live/mail.example.test", resp.LineagePath)
	assert.NotEmpty(t, resp.IssuedAt)
	assert.NotEmpty(t, resp.ExpiresAt)
}

func TestSSLMailIssue_FreshIssueRunsDeployHookOnce(t *testing.T) {
	calls, resp := runMailIssueWithFakes(t, false)
	assert.Equal(t, 1, calls)
	assert.Equal(t, "issued", resp.Outcome)
}
