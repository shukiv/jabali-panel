package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-agent/internal/certbot"
)

// recordExecLines stands in for every command and records it as "name args...".
func recordExecLines(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var got []string
	orig := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		mu.Lock()
		got = append(got, strings.Join(append([]string{name}, args...), " "))
		mu.Unlock()
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = orig })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

func certResult(skipped bool) *certbot.Result {
	now := time.Now()
	return &certbot.Result{CertPath: "/etc/letsencrypt/live/example.com/fullchain.pem",
		KeyPath: "/etc/letsencrypt/live/example.com/privkey.pem", IssuedAt: now, ExpiresAt: now.Add(90 * 24 * time.Hour), Skipped: skipped}
}

const nginxReloaded = "nginx -t|systemctl reload nginx"

// A cert written into the live/ path the vhost already uses is only served
// after a reload: nothing rewrites the vhost, so the issue itself reloads.
func TestNewCertReloadsNginx(t *testing.T) {
	origIssue, origDNS, origRenew := issueHTTP01, issueDNS01, renewCertbot
	t.Cleanup(func() { issueHTTP01, issueDNS01, renewCertbot = origIssue, origDNS, origRenew })

	home, _ := os.UserHomeDir()
	for _, tc := range []struct {
		name   string
		run    func(skipped bool) error
		needsH bool
	}{
		{"ssl.issue", func(skipped bool) error {
			issueHTTP01 = func(string, string, string, bool, []string) (*certbot.Result, error) { return certResult(skipped), nil }
			raw, _ := json.Marshal(map[string]any{"domain": "example.com", "webroot": home, "email": "a@b.co"})
			_, err := sslIssueHandler(context.Background(), raw)
			return err
		}, true},
		{"ssl.issue_dns01", func(skipped bool) error {
			issueDNS01 = func(string, []string, string, bool, string, string) (*certbot.Result, error) { return certResult(skipped), nil }
			_, err := sslIssueDNS01Handler(context.Background(), json.RawMessage(`{"cert_name":"example.com","sans":["example.com"],"email":"a@b.co"}`))
			return err
		}, false},
		{"ssl.renew", func(skipped bool) error {
			renewCertbot = func(string, bool) (*certbot.Result, error) { return certResult(skipped), nil }
			_, err := sslRenewHandler(context.Background(), json.RawMessage(`{"domain":"example.com"}`))
			return err
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// ssl.issue only accepts a webroot under /home/ or /var/www/.
			if tc.needsH && !strings.HasPrefix(home, "/home/") {
				t.Skipf("home %q is not under /home/", home)
			}
			calls := recordExecLines(t)
			if err := tc.run(false); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(calls(), "|"); got != nginxReloaded {
				t.Fatalf("after a new cert ran %q, want %q", got, nginxReloaded)
			}

			calls = recordExecLines(t)
			if err := tc.run(true); err != nil {
				t.Fatal(err)
			}
			if got := calls(); len(got) != 0 {
				t.Fatalf("certbot kept the existing cert, yet ran %q", got)
			}
		})
	}
}
