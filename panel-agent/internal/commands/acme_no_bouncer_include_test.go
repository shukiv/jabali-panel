package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GH #2982: a location that only serves challenge files from disk skips the
// nginx bouncer through one glob include (a mask matching no file is accepted
// by nginx, so hosts without the bouncer are unaffected).
const acmeNoBouncerInclude = "include /etc/nginx/snippets/jabali-acme-no-bouncer*.conf;"

// acmeLocationBlocks returns the body of every static challenge location in
// a rendered vhost: the ^~ challenge location and the @acme_docroot fallback
// it hands over to.
func acmeLocationBlocks(conf string) []string {
	var blocks []string
	lines := strings.Split(conf, "\n")
	for i := 0; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t != "location ^~ /.well-known/acme-challenge/ {" && t != "location @acme_docroot {" {
			continue
		}
		j := i + 1
		for j < len(lines) && strings.TrimSpace(lines[j]) != "}" {
			j++
		}
		blocks = append(blocks, strings.Join(lines[i:j], "\n"))
		i = j
	}
	return blocks
}

// requireChallengeIncludes fails unless the vhost has want challenge
// locations and each carries the include exactly once, and no other location
// does.
func requireChallengeIncludes(t *testing.T, name, conf string, want int) {
	t.Helper()
	blocks := acmeLocationBlocks(conf)
	if len(blocks) != want {
		t.Fatalf("%s: %d challenge locations, want %d\n%s", name, len(blocks), want, conf)
	}
	for _, b := range blocks {
		if n := strings.Count(b, acmeNoBouncerInclude); n != 1 {
			t.Errorf("%s: challenge location has the include %d times, want 1:\n%s", name, n, b)
		}
		if strings.Contains(b, "fastcgi_pass") || strings.Contains(b, "proxy_pass") {
			t.Errorf("%s: challenge location runs code; it must not skip the bouncer:\n%s", name, b)
		}
	}
	if n := strings.Count(conf, acmeNoBouncerInclude); n != want {
		t.Errorf("%s: include appears %d times in the vhost, want %d (challenge locations only)", name, n, want)
	}
}

func TestAcmeNoBouncerInclude_DomainVhost(t *testing.T) {
	requireChallengeIncludes(t, "domain", mustRenderVhost(t, gh896VhostData(false)), 1)
	requireChallengeIncludes(t, "domain+redirect", mustRenderVhost(t, gh896VhostData(true)), 1)
}

func TestAcmeNoBouncerInclude_DockerAppVhost(t *testing.T) {
	av, _ := withDockerAppVhostTestDirs(t)
	params, _ := json.Marshal(dockerAppVhostApplyParams{
		DomainName: "app.example.com", Upstream: "http://127.0.0.1:10001",
		SSLCertPath: "/c", SSLKeyPath: "/k",
	})
	if _, err := dockerAppVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(av, "app.example.com-dockerapp.conf"))
	if err != nil {
		t.Fatal(err)
	}
	requireChallengeIncludes(t, "docker app", string(b), 1)
}

func TestAcmeNoBouncerInclude_MailVhosts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		p      webmailVhostApplyParams
		blocks int
	}{
		{"docroot", webmailVhostApplyParams{DomainName: "example.com", SSLCertPath: "/c", SSLKeyPath: "/k", DocRoot: "/home/u/domains/example.com/public_html"}, 2},
		{"panel primary", webmailVhostApplyParams{DomainName: "panel.example.com", SSLCertPath: "/c", SSLKeyPath: "/k", IsPanelPrimary: true}, 1},
		{"mail only", webmailVhostApplyParams{DomainName: "example.net", SSLCertPath: "/c", SSLKeyPath: "/k"}, 1},
		{"challenge only", webmailVhostApplyParams{DomainName: "example.org", ChallengeOnly: true}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			avail, _ := wireMailVhostPaths(t)
			wireNginxReload(t)
			params, _ := json.Marshal(tc.p)
			if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
				t.Fatalf("apply: %v", err)
			}
			b, err := os.ReadFile(filepath.Join(avail, tc.p.DomainName+"-mail.conf"))
			if err != nil {
				t.Fatal(err)
			}
			requireChallengeIncludes(t, tc.name, string(b), tc.blocks)
		})
	}
}

// The committed copy of the mail vhost template must agree with the agent's.
func TestAcmeNoBouncerInclude_MailTemplateFile(t *testing.T) {
	b, err := os.ReadFile("../../../install/nginx/jabali-mail-vhost.conf.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	requireChallengeIncludes(t, "install/nginx mail template", string(b), 2)
}
