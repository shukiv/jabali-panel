package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// reloadCapture counts how many times the nginx reload shim was invoked.
// Tests swap it in for defaultNginxTestAndReload so the agent code paths
// don't need a real nginx binary.
type reloadCapture struct {
	calls int
	fail  error
}

func wireNginxReload(t *testing.T) *reloadCapture {
	t.Helper()
	orig := nginxTestAndReload
	cap := &reloadCapture{}
	nginxTestAndReload = func(_ context.Context) error {
		cap.calls++
		return cap.fail
	}
	t.Cleanup(func() { nginxTestAndReload = orig })
	return cap
}

// wireMailVhostPaths points the sites-available / sites-enabled dirs
// at test temp dirs so the agent writes don't touch the real nginx
// tree. Returns (available, enabled).
func wireMailVhostPaths(t *testing.T) (string, string) {
	t.Helper()
	avail := filepath.Join(t.TempDir(), "sites-available")
	enabl := filepath.Join(t.TempDir(), "sites-enabled")
	if err := os.MkdirAll(avail, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(enabl, 0755); err != nil {
		t.Fatal(err)
	}
	// A server with Bulwark installed: its upstream is declared.
	upstream := filepath.Join(t.TempDir(), "jabali-bulwark-upstream.conf")
	if err := os.WriteFile(upstream, []byte("upstream jabali_bulwark {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	origA, origE, origU := mailVhostSitesAvailable, mailVhostSitesEnabled, bulwarkUpstreamConf
	mailVhostSitesAvailable = avail
	mailVhostSitesEnabled = enabl
	bulwarkUpstreamConf = upstream
	t.Cleanup(func() {
		mailVhostSitesAvailable = origA
		mailVhostSitesEnabled = origE
		bulwarkUpstreamConf = origU
	})
	return avail, enabl
}

// A server without Bulwark has no jabali_bulwark upstream. A vhost naming it
// fails `nginx -t`, and a reload signalled just before is refused with it
// (jtest, 2026-11-08: a changed domain's vhost never went live). The mail-app
// endpoints are still served.
func TestWebmailVhostApply_WithoutBulwarkLeavesWebmailOut(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	bulwarkUpstreamConf = filepath.Join(t.TempDir(), "missing.conf")
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:  "example.com",
		SSLCertPath: "/etc/letsencrypt/live/example.com/fullchain.pem",
		SSLKeyPath:  "/etc/letsencrypt/live/example.com/privkey.pem",
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "example.com-mail.conf"))
	if err != nil {
		t.Fatalf("read vhost: %v", err)
	}
	vhost := string(b)
	if strings.Contains(vhost, "jabali_bulwark") {
		t.Error("vhost names the jabali_bulwark upstream on a server without Bulwark")
	}
	if !strings.Contains(vhost, "proxy_pass http://127.0.0.1:8446") {
		t.Error("vhost lost the Stalwart mail-app endpoints")
	}
	if !strings.Contains(vhost, "return 404;") {
		t.Error("vhost / should answer 404 without webmail")
	}
}

func TestWebmailVhostApply_WritesAndReloads(t *testing.T) {
	avail, enabl := wireMailVhostPaths(t)
	cap := wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:  "example.com",
		SSLCertPath: "/etc/letsencrypt/live/example.com/fullchain.pem",
		SSLKeyPath:  "/etc/letsencrypt/live/example.com/privkey.pem",
	})
	got, err := webmailVhostApplyHandler(context.Background(), params)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	resp := got.(webmailVhostResponse)
	if !resp.Ok || !resp.Changed {
		t.Errorf("expected Ok=true, Changed=true, got %+v", resp)
	}
	// Vhost file exists with expected contents.
	confPath := filepath.Join(avail, "example.com-mail.conf")
	b, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatalf("read vhost: %v", err)
	}
	// GH#132: server_name must cover every mail cert SAN hostname so
	// certbot's HTTP-01 challenge for autodiscover/mta-sts resolves to
	// this vhost (and its ACME webroot) instead of falling to nginx
	// default and 404ing. mail + autoconfig + autodiscover + mta-sts.
	if !strings.Contains(string(b), "server_name mail.example.com autoconfig.example.com autodiscover.example.com mta-sts.example.com;") {
		t.Errorf("vhost missing server_name: %s", string(b))
	}
	if !strings.Contains(string(b), "/etc/letsencrypt/live/example.com/fullchain.pem") {
		t.Errorf("vhost missing cert path substitution: %s", string(b))
	}
	// M25 Step 5: Bulwark moved off TCP 127.0.0.1:3000 onto a Unix
	// socket fronted by the named upstream `jabali_bulwark`.
	if !strings.Contains(string(b), "proxy_pass http://jabali_bulwark/") {
		t.Error("vhost missing Bulwark proxy_pass to jabali_bulwark upstream")
	}
	if !strings.Contains(string(b), "proxy_pass http://127.0.0.1:8446") {
		t.Error("vhost missing Stalwart proxy_pass")
	}
	// Enabled symlink exists and points at sites-available.
	target, err := os.Readlink(filepath.Join(enabl, "example.com-mail.conf"))
	if err != nil {
		t.Fatalf("readlink enabled: %v", err)
	}
	if target != confPath {
		t.Errorf("symlink target = %q, want %q", target, confPath)
	}
	if cap.calls != 1 {
		t.Errorf("nginx reload should fire exactly once, got %d", cap.calls)
	}
}

// TestWebmailVhostApply_EmitsCalDAVCardDAVLocations pins the GH #1039
// follow-up: the mail vhost must route the CalDAV/CardDAV autodiscovery
// endpoints + collections to Stalwart (8446) so Thunderbird / Apple Mail
// can auto-mount calendars and address books.
func TestWebmailVhostApply_EmitsCalDAVCardDAVLocations(t *testing.T) {
	s := renderMailVhost(t, webmailVhostApplyParams{})

	for _, want := range []string{
		"location = /.well-known/caldav {",
		"location = /.well-known/carddav {",
		"location /dav/cal {",
		"location /dav/card {",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("vhost missing DAV location %q:\n%s", want, s)
		}
	}
}

const namedPrincipalLocation = `~ ^/dav/pal/[^/_][^/]*/?$ {`

func TestMailVhost_DAVPrincipalLocations(t *testing.T) {
	conf := renderMailVhost(t, webmailVhostApplyParams{})
	t.Run("deny by default", func(t *testing.T) {
		block := locationBlock(t, conf, "/dav/pal {")
		if !strings.Contains(block, "/dav/pal {\n    return 403;") || strings.Contains(block, "proxy_pass") {
			t.Errorf("expected a 403 without proxying:\n%s", block)
		}
	})
	t.Run("read named principal", func(t *testing.T) {
		block, _, ok := strings.Cut(locationBlock(t, conf, namedPrincipalLocation), "\n  }")
		if !ok {
			t.Fatal("unterminated named principal location")
		}
		for _, want := range []string{
			"limit_except PROPFIND OPTIONS { deny all; }",
			"proxy_pass http://127.0.0.1:8446;",
		} {
			if !strings.Contains(block, want) {
				t.Errorf("principal location lacks %q:\n%s", want, block)
			}
		}
	})
	t.Run("only one principal proxy and no file storage", func(t *testing.T) {
		var proxies []string
		for _, loc := range nginxLocationRe.Split(nginxCommentRe.ReplaceAllString(conf, ""), -1) {
			head, _, _ := strings.Cut(strings.TrimSpace(loc), "\n")
			if strings.Contains(head, "/dav/file") {
				t.Errorf("mail host exposes file storage in %q", head)
			}
			if strings.Contains(head, "/dav/pal") && strings.Contains(loc, "proxy_pass") {
				proxies = append(proxies, head)
			}
		}
		if len(proxies) != 1 || proxies[0] != namedPrincipalLocation {
			t.Errorf("principal proxies = %q, want only %q", proxies, namedPrincipalLocation)
		}
	})
}

func TestMailVhost_DAVPrincipalPaths(t *testing.T) {
	conf := renderMailVhost(t, webmailVhostApplyParams{})
	line := regexp.MustCompile(`(?m)^\s*location ~ (\S*/dav/pal\S*) \{$`).FindStringSubmatch(conf)
	if line == nil {
		t.Fatal("no /dav/pal regex location in rendered mail vhost")
	}
	pattern, err := regexp.Compile(line[1])
	if err != nil {
		t.Fatalf("compile principal pattern %q: %v", line[1], err)
	}
	for path, want := range map[string]bool{
		"/dav/pal/alice/":            true,
		"/dav/pal/alice@example.com": true,
		"/dav/pal/":                  false,
		"/dav/pal":                   false,
		"/dav/pal/_1/":               false,
		"/dav/pal/_12":               false,
		"/dav/pal/alice/x":           false,
		"/dav/pal//":                 false,
	} {
		if got := pattern.MatchString(path); got != want {
			t.Errorf("principal pattern matches %q = %v, want %v", path, got, want)
		}
	}
}

// TestMailVhost_DAVPrincipalRawURI pins the raw-URI check in the named
// principal location. nginx matches the location against the normalized
// path, but proxy_pass (no URI part) forwards the raw request URI, so a raw
// /dav/pal/_1/../alice would match as /dav/pal/alice and reach the mail
// server as written. The pattern is taken from the rendered vhost.
func TestMailVhost_DAVPrincipalRawURI(t *testing.T) {
	conf := renderMailVhost(t, webmailVhostApplyParams{})
	m := regexp.MustCompile(`if \(\$request_uri !~ "([^"]+)"\) \{\n\s*return 403;`).FindStringSubmatch(conf)
	if m == nil {
		t.Fatal("named principal location has no raw request URI check")
	}
	block := locationBlock(t, conf, namedPrincipalLocation)
	if strings.Index(block, "$request_uri") > strings.Index(block, "proxy_pass") {
		t.Error("the raw request URI check must come before proxy_pass")
	}
	pattern, err := regexp.Compile(m[1])
	if err != nil {
		t.Fatalf("compile raw URI pattern %q: %v", m[1], err)
	}
	for raw, want := range map[string]bool{
		"/dav/pal/alice/":               true,
		"/dav/pal/alice":                true,
		"/dav/pal/alice%40example.com/": true,
		"/dav/pal/alice@example.com/":   true,
		"/dav/pal/alice?/_1":            false,
		"/dav/pal/alice?x":              false,
		"/dav/pal/alice/?x=1":           false,
		"/dav/pal/_1/../alice":          false,
		"/dav/pal/./alice":              false,
		"/dav/pal/../pal/alice":         false,
		"/dav/pal/%5F1/":                false,
		"/dav/pal/%2E%2E/alice":         false,
		"/dav/pal/alice/../_1":          false,
		"/dav/pal//alice":               false,
		"//dav/pal/alice/":              false,
		"/dav/pal/alice/x":              false,
	} {
		if got := pattern.MatchString(raw); got != want {
			t.Errorf("raw URI %q allowed = %v, want %v", raw, got, want)
		}
	}
}

func TestMailVhost_DAVMatchesInstallTemplate(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRootT(t), "install", "nginx", "jabali-mail-vhost.conf.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	// The install template's placeholders are all outside the DAV locations.
	dav := regexp.MustCompile(`(?s)location = /\.well-known/caldav \{.*?location ` + regexp.QuoteMeta(namedPrincipalLocation) + `.*?\n  }`)
	got := dav.FindString(renderMailVhost(t, webmailVhostApplyParams{}))
	want := dav.FindString(string(b))
	if got == "" || want == "" {
		t.Fatalf("missing DAV block through named principal (renderer found: %t, install template found: %t)", got != "", want != "")
	}
	if got != want {
		t.Errorf("DAV locations differ:\nrendered:\n%s\ninstall template:\n%s", got, want)
	}
}

// TestWebmailVhostApply_IdempotentSameContent — second apply with
// identical params must not write the file again AND must not reload
// nginx. This is the reconciler's steady-state case, called every tick.
func TestWebmailVhostApply_IdempotentSameContent(t *testing.T) {
	wireMailVhostPaths(t)
	cap := wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:  "example.com",
		SSLCertPath: "/ssl/cert", SSLKeyPath: "/ssl/key",
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if cap.calls != 1 {
		t.Errorf("nginx reload should fire only on the first apply, got %d calls", cap.calls)
	}
}

// TestWebmailVhostApply_ReLinksDanglingSymlink — if a prior vhost_remove
// blew away the symlink but the file is still there, the next apply
// restores the symlink and reloads.
func TestWebmailVhostApply_ReLinksDanglingSymlink(t *testing.T) {
	_, enabl := wireMailVhostPaths(t)
	cap := wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:  "example.com",
		SSLCertPath: "/ssl/cert", SSLKeyPath: "/ssl/key",
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	// Remove the symlink only.
	if err := os.Remove(filepath.Join(enabl, "example.com-mail.conf")); err != nil {
		t.Fatal(err)
	}
	got, err := webmailVhostApplyHandler(context.Background(), params)
	if err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if !got.(webmailVhostResponse).Changed {
		t.Error("second apply should report Changed=true to signal the symlink repair")
	}
	if cap.calls != 2 {
		t.Errorf("nginx reload should fire twice (first write + symlink repair), got %d", cap.calls)
	}
	if _, err := os.Lstat(filepath.Join(enabl, "example.com-mail.conf")); err != nil {
		t.Errorf("symlink should have been re-created: %v", err)
	}
}

// TestWebmailVhostApply_RollbackOnNginxFailure — if nginx -t or reload
// fails, the vhost file AND the symlink must be removed so subsequent
// reloads (by other code paths) don't trip over the bad config.
func TestWebmailVhostApply_RollbackOnNginxFailure(t *testing.T) {
	avail, enabl := wireMailVhostPaths(t)
	cap := wireNginxReload(t)
	cap.fail = errors.New("nginx -t: syntax error")

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:  "example.com",
		SSLCertPath: "/ssl/cert", SSLKeyPath: "/ssl/key",
	})
	_, err := webmailVhostApplyHandler(context.Background(), params)
	if err == nil {
		t.Fatal("expected apply to fail when nginx reload fails")
	}
	if _, err := os.Stat(filepath.Join(avail, "example.com-mail.conf")); !os.IsNotExist(err) {
		t.Error("sites-available file must be removed on rollback")
	}
	if _, err := os.Lstat(filepath.Join(enabl, "example.com-mail.conf")); !os.IsNotExist(err) {
		t.Error("sites-enabled symlink must be removed on rollback")
	}
}

// TestWebmailVhostApply_RejectsShellMetaInDomainName — the domain name
// ends up in `server_name` which nginx parses, but it also forms the
// file path. Must go through validateDomainNameForShell to block
// traversal attempts.
func TestWebmailVhostApply_RejectsShellMetaInDomainName(t *testing.T) {
	wireMailVhostPaths(t)
	wireNginxReload(t)

	cases := []string{
		"example.com;rm",
		"../etc/passwd",
		"foo$(bar)",
		"",
		"foo bar.com",
	}
	for _, name := range cases {
		params, _ := json.Marshal(webmailVhostApplyParams{
			DomainName:  name,
			SSLCertPath: "/ssl/cert", SSLKeyPath: "/ssl/key",
		})
		if _, err := webmailVhostApplyHandler(context.Background(), params); err == nil {
			t.Errorf("expected reject for domain %q, got nil", name)
		}
	}
}

// TestWebmailVhostApply_RejectsMissingSSLPaths — agent must not write
// a vhost that would crash nginx with "ssl_certificate path is empty".
func TestWebmailVhostApply_RejectsMissingSSLPaths(t *testing.T) {
	wireMailVhostPaths(t)
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:  "example.com",
		SSLCertPath: "", SSLKeyPath: "/ssl/key",
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err == nil {
		t.Error("expected reject when ssl_cert_path empty")
	}
}

// TestWebmailVhostRemove_RemovesBothFilesAndReloads — happy path.
func TestWebmailVhostRemove_RemovesBothFilesAndReloads(t *testing.T) {
	avail, enabl := wireMailVhostPaths(t)
	cap := wireNginxReload(t)

	applyParams, _ := json.Marshal(webmailVhostApplyParams{
		DomainName: "example.com", SSLCertPath: "/ssl/cert", SSLKeyPath: "/ssl/key",
	})
	if _, err := webmailVhostApplyHandler(context.Background(), applyParams); err != nil {
		t.Fatalf("setup apply: %v", err)
	}
	cap.calls = 0

	removeParams, _ := json.Marshal(webmailVhostRemoveParams{DomainName: "example.com"})
	got, err := webmailVhostRemoveHandler(context.Background(), removeParams)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !got.(webmailVhostResponse).Changed {
		t.Error("remove should report Changed=true when files existed")
	}
	if _, err := os.Stat(filepath.Join(avail, "example.com-mail.conf")); !os.IsNotExist(err) {
		t.Error("sites-available file must be gone")
	}
	if _, err := os.Lstat(filepath.Join(enabl, "example.com-mail.conf")); !os.IsNotExist(err) {
		t.Error("sites-enabled symlink must be gone")
	}
	if cap.calls != 1 {
		t.Errorf("nginx reload must fire once on real remove, got %d", cap.calls)
	}
}

// TestWebmailVhostRemove_NoopWhenAbsent — calling remove on a never-
// applied domain returns ok+Changed=false without reloading nginx.
// This matters because the reconciler calls remove on every disabled
// domain every tick; cheap no-op is required.
func TestWebmailVhostRemove_NoopWhenAbsent(t *testing.T) {
	wireMailVhostPaths(t)
	cap := wireNginxReload(t)

	removeParams, _ := json.Marshal(webmailVhostRemoveParams{DomainName: "unused.example.com"})
	got, err := webmailVhostRemoveHandler(context.Background(), removeParams)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if got.(webmailVhostResponse).Changed {
		t.Error("remove on absent files should report Changed=false")
	}
	if cap.calls != 0 {
		t.Errorf("nginx reload must NOT fire for no-op remove, got %d", cap.calls)
	}
}

func TestWebmailVhostApply_PanelHostnameEmitsSubFilter(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:    "example.com",
		SSLCertPath:   "/etc/letsencrypt/live/example.com/fullchain.pem",
		SSLKeyPath:    "/etc/letsencrypt/live/example.com/privkey.pem",
		PanelHostname: "mx.jabali-panel.com",
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "example.com-mail.conf"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		`sub_filter "mail.mx.jabali-panel.com" $host;`,
		`sub_filter_types application/json;`,
		`sub_filter_once off;`,
		`proxy_set_header Accept-Encoding "";`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("vhost missing %q\nrendered:\n%s", want, s)
		}
	}
}

func TestWebmailVhostApply_EmptyPanelHostnameOmitsSubFilter(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:  "example.com",
		SSLCertPath: "/etc/letsencrypt/live/example.com/fullchain.pem",
		SSLKeyPath:  "/etc/letsencrypt/live/example.com/privkey.pem",
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "example.com-mail.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "sub_filter ") {
		t.Errorf("sub_filter must NOT be emitted when PanelHostname is empty:\n%s", string(b))
	}
}

// TestWebmailVhostApply_EmptyDocRootSkipsACMELocation verifies the
// panel-primary (mail-only, no docroot) case. With DocRoot="" the
// template must NOT render `root ;` — that's an invalid nginx
// directive that fails nginx -t. Panel-primary mail certs renew via
// the panel-cert reconciler (ssl.panel.issue), not per-domain ACME,
// so dropping the ACME location entirely is safe. Regression test
// for the 60s reconciler error loop on .14 (2026-06-01).
func TestWebmailVhostApply_EmptyDocRootServesPanelACME(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:     "jabali-panel.local",
		SSLCertPath:    "/etc/jabali/tls/panel.crt",
		SSLKeyPath:     "/etc/jabali/tls/panel.key",
		DocRoot:        "", // panel-primary: no docroot
		IsPanelPrimary: true,
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "jabali-panel.local-mail.conf"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	// MUST NOT contain the broken `root ;` directive (no docroot fallback).
	if strings.Contains(s, "root ;") || strings.Contains(s, "root  ;") {
		t.Errorf("vhost emitted invalid `root ;` directive:\n%s", s)
	}
	// GH #268: panel-primary mail vhost MUST serve the panel mail cert's
	// HTTP-01 webroot on :80, or ssl.panel.issue kind=mail 404s on the
	// mail.<panel> challenge and the cert never validates.
	if !strings.Contains(s, "/.well-known/acme-challenge/") {
		t.Errorf("panel-primary vhost must serve ACME challenges:\n%s", s)
	}
	if !strings.Contains(s, "root /var/www/jabali-panel-acme;") {
		t.Errorf("panel-primary ACME location must serve /var/www/jabali-panel-acme:\n%s", s)
	}
	// Must NOT emit the docroot fallback location (there is no docroot).
	if strings.Contains(s, "location @acme_docroot {") {
		t.Errorf("panel-primary vhost must not emit @acme_docroot location:\n%s", s)
	}
	// MUST still emit the :80 → :443 redirect for non-ACME plain-HTTP.
	if !strings.Contains(s, "return 301 https://$host$request_uri;") {
		t.Errorf("vhost missing :80 → :443 redirect:\n%s", s)
	}
}

// TestWebmailVhostApply_MailOnlyTenantServesMailCertWebroot is the GH #2082
// regression guard. A mail-only tenant domain (GH #1449: web off) has no
// docroot either, but it is NOT the panel's own row: its mail certificate is
// the M6.6 per-domain one, which ssl.mail.issue validates with -w
// /var/www/jabali-acme. Before the fix the empty docroot sent it down the
// panel-primary branch (/var/www/jabali-panel-acme), so the challenge 404'd
// and mail.<domain> never got a certificate.
func TestWebmailVhostApply_MailOnlyTenantServesMailCertWebroot(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:  "client.example",
		SSLCertPath: "/etc/ssl/jabali-selfsigned/client.example/fullchain.pem",
		SSLKeyPath:  "/etc/ssl/jabali-selfsigned/client.example/privkey.pem",
		DocRoot:     "", // web off: no docroot
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "client.example-mail.conf"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, "root /var/www/jabali-acme;") {
		t.Errorf("mail-only vhost ACME location must serve the mail certificate's webroot /var/www/jabali-acme:\n%s", s)
	}
	if strings.Contains(s, "root /var/www/jabali-panel-acme;") {
		t.Errorf("mail-only vhost must not serve the panel certificate's webroot:\n%s", s)
	}
	if strings.Contains(s, "location @acme_docroot {") || strings.Contains(s, "root ;") {
		t.Errorf("mail-only vhost has no docroot to fall back to:\n%s", s)
	}
	if !strings.Contains(s, "return 301 https://$host$request_uri;") {
		t.Errorf("vhost missing :80 → :443 redirect:\n%s", s)
	}
}

// A domain with mail but no webmail (its toggle, its package, or server-wide
// off) still needs mail.<domain>:80 to answer Let's Encrypt's check for its
// mail certificate (GH #2082). challenge_only renders that :80 block alone:
// no :443 server, no webmail or DAV proxy, and no certificate needed.
func TestWebmailVhostApply_ChallengeOnly(t *testing.T) {
	cases := []struct {
		name     string
		params   webmailVhostApplyParams
		want     []string
		wantNone []string
	}{
		{
			name:   "mail-only domain",
			params: webmailVhostApplyParams{DomainName: "client.example", ChallengeOnly: true},
			want: []string{
				"listen 80;",
				"listen [::]:80;",
				"server_name mail.client.example autoconfig.client.example autodiscover.client.example mta-sts.client.example;",
				"root /var/www/jabali-acme;",
				"return 301 https://$host$request_uri;",
			},
			wantNone: []string{"location @acme_docroot {", "root /var/www/jabali-panel-acme;"},
		},
		{
			name: "domain with a site keeps the docroot fallback and its listen IPs",
			params: webmailVhostApplyParams{DomainName: "client.example", ChallengeOnly: true,
				DocRoot: "/home/client/public_html", ListenIPv4: "203.0.113.10", ListenIPv6: "2001:db8::10"},
			want: []string{
				"listen 203.0.113.10:80;",
				"listen [2001:db8::10]:80;",
				"root /var/www/jabali-acme;",
				"location @acme_docroot {",
				"root /home/client/public_html;",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			avail, _ := wireMailVhostPaths(t)
			wireNginxReload(t)

			params, _ := json.Marshal(tc.params)
			if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
				t.Fatalf("apply without a certificate: %v", err)
			}
			b, err := os.ReadFile(filepath.Join(avail, "client.example-mail.conf"))
			if err != nil {
				t.Fatal(err)
			}
			s := string(b)
			for _, w := range tc.want {
				if !strings.Contains(s, w) {
					t.Errorf("missing %q:\n%s", w, s)
				}
			}
			for _, w := range append(tc.wantNone, ":443", "ssl_certificate", "proxy_pass", "/dav/", "autodiscover.xml") {
				if strings.Contains(s, w) {
					t.Errorf("challenge-only vhost must not contain %q:\n%s", w, s)
				}
			}
		})
	}
}

// With webmail off, mail.<domain> still serves what mail apps use there —
// autoconfig/autodiscover, CalDAV/CardDAV, JMAP and the ACME challenge — but
// not the Bulwark webmail app or its SSO landing (GH #2082). With the Bulwark
// upstream not referenced, nginx -t no longer depends on it (GH #114).
func TestWebmailVhostApply_NoWebmail(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:    "client.example",
		SSLCertPath:   "/etc/letsencrypt/live/mail.client.example/fullchain.pem",
		SSLKeyPath:    "/etc/letsencrypt/live/mail.client.example/privkey.pem",
		DocRoot:       "/home/client/public_html",
		PanelHostname: "mx.jabali-panel.com",
		NoWebmail:     true,
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "client.example-mail.conf"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, w := range []string{
		"listen 443 ssl",
		"ssl_certificate /etc/letsencrypt/live/mail.client.example/fullchain.pem;",
		"server_name mail.client.example autoconfig.client.example autodiscover.client.example mta-sts.client.example;",
		`sub_filter "mail.mx.jabali-panel.com" $host;`,
		"location /jmap {",
		"location /.well-known/jmap {",
		"location = /.well-known/caldav {",
		"location /dav/cal {",
		"location /dav/card {",
		"location = /mail/config-v1.1.xml {",
		"location = /autodiscover/autodiscover.xml {",
		"location = /Autodiscover/Autodiscover.xml {",
		"location / {\n    return 404;\n  }",
		"root /var/www/jabali-acme;",
		"location @acme_docroot {",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q:\n%s", w, s)
		}
	}
	for _, w := range []string{"proxy_pass http://jabali_bulwark", "/sso/webmail", "/mailbox-password", "proxy_read_timeout 3600s;\n    proxy_send_timeout"} {
		if strings.Contains(s, w) {
			t.Errorf("webmail is off, must not contain %q:\n%s", w, s)
		}
	}
}

// challenge_only wins over no_webmail: the :80 block alone.
func TestWebmailVhostApply_ChallengeOnlyWinsOverNoWebmail(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{DomainName: "client.example", ChallengeOnly: true, NoWebmail: true})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "client.example-mail.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); strings.Contains(s, ":443") || strings.Contains(s, "location /jmap") {
		t.Errorf("challenge-only must render the :80 block alone:\n%s", s)
	}
}

// TestWebmailVhostApply_DocRootServesBothACMEWebroots is the GH #132
// regression guard. When a tenant domain has a docroot, the :80 ACME
// location must serve BOTH the shared panel webroot (/var/www/jabali-
// acme, where the M6.6 mail cert drops its token) AND the docroot
// (where the regular per-domain cert drops its token), via a
// @acme_docroot fallback. Before the fix the location only served the
// docroot, so the M6.6 mail cert HTTP-01 challenge 404'd and the cert
// never issued — Stalwart stayed on its self-signed default on :465.
func TestWebmailVhostApply_DocRootServesBothACMEWebroots(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:  "example.com",
		SSLCertPath: "/etc/letsencrypt/live/example.com/fullchain.pem",
		SSLKeyPath:  "/etc/letsencrypt/live/example.com/privkey.pem",
		DocRoot:     "/home/alice/domains/example.com/public_html",
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "example.com-mail.conf"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	// Primary ACME root is the shared panel webroot (M6.6 + M32).
	if !strings.Contains(s, "root /var/www/jabali-acme;") {
		t.Errorf("vhost ACME location must root at the shared panel webroot:\n%s", s)
	}
	// Fallback to the tenant docroot via a named location.
	if !strings.Contains(s, "try_files $uri @acme_docroot;") {
		t.Errorf("vhost ACME location must fall back to @acme_docroot:\n%s", s)
	}
	if !strings.Contains(s, "location @acme_docroot {") {
		t.Errorf("vhost must define the @acme_docroot fallback location:\n%s", s)
	}
	if !strings.Contains(s, "root /home/alice/domains/example.com/public_html;") {
		t.Errorf("@acme_docroot must root at the tenant docroot:\n%s", s)
	}
}

// With webmail on, mail.<domain> serves the mailbox password page (GH #2543)
// from panel-api, with the client's address forwarded for its rate limit.
func TestWebmailVhostApply_MailboxPasswordPage(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	wireNginxReload(t)

	params, _ := json.Marshal(webmailVhostApplyParams{
		DomainName:    "client.example",
		SSLCertPath:   "/etc/letsencrypt/live/mail.client.example/fullchain.pem",
		SSLKeyPath:    "/etc/letsencrypt/live/mail.client.example/privkey.pem",
		DocRoot:       "/home/client/public_html",
		PanelHostname: "mx.jabali-panel.com",
	})
	if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("apply: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(avail, "client.example-mail.conf"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "location = /mailbox-password {")
	if i < 0 {
		t.Fatalf("no mailbox password location:\n%s", s)
	}
	block := s[i:]
	block = block[:strings.Index(block, "\n  }")]
	for _, w := range []string{
		"proxy_pass http://jabali_panel_api/mailbox-password;",
		"proxy_set_header X-Real-IP $remote_addr;",
		"client_max_body_size 16k;",
	} {
		if !strings.Contains(block, w) {
			t.Errorf("mailbox password location lacks %q:\n%s", w, block)
		}
	}
}

// Bulwark's /api/config gives a host that is not bound to a sign-in server the
// whole server list, so every vhost that reaches Bulwark names the domain's
// alias there, which the branding always binds. The name is a literal, and
// proxy_pass keeps the path: a bare "/" would drop it and webmail would get no
// settings. location / keeps $host, which Bulwark's same-origin check reads.
func TestMailVhost_APIConfigNamesTheBoundAlias(t *testing.T) {
	tmpl, err := os.ReadFile(filepath.Join(repoRootT(t), "install", "nginx", "jabali-mail-vhost.conf.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	install := func(domain, extra string) string {
		return strings.NewReplacer("${DOMAIN}", domain, "${EXTRA_SERVER_NAMES}", extra).Replace(string(tmpl))
	}
	agent := func(p webmailVhostApplyParams) string {
		t.Helper()
		s, err := applyMailVhost(t, p)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	primary := mailVhostParams("mx.example.net")
	primary.PanelHostname, primary.IsPanelPrimary = "mx.example.net", true
	primary.PanelMailHostname, primary.ExtraServerNames = "post.example.net", []string{"post.example.net"}
	noWebmail := mailVhostParams("example.com")
	noWebmail.NoWebmail = true

	for name, tc := range map[string]struct{ conf, domain string }{
		"agent, domain":            {agent(mailVhostParams("example.com")), "example.com"},
		"agent, panel-primary":     {agent(primary), "mx.example.net"},
		"agent, no webmail":        {agent(noWebmail), ""},
		"reference, domain":        {install("example.com", ""), "example.com"},
		"reference, panel-primary": {install("mx.example.net", "post.example.net"), "mx.example.net"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.domain == "" {
				if strings.Contains(tc.conf, "jabali_bulwark") || strings.Contains(tc.conf, "api-config-bound") {
					t.Fatalf("a vhost without webmail reaches Bulwark:\n%s", tc.conf)
				}
				return
			}
			if n := strings.Count(tc.conf, "    # jabali: api-config-bound v1\n"); n != 1 {
				t.Errorf("%d marker lines, want 1", n)
			}
			directives := func(head string) []string {
				t.Helper()
				block, _, ok := strings.Cut(locationBlock(t, tc.conf, head), "\n  }")
				if !ok {
					t.Fatalf("unterminated location %q", head)
				}
				var out []string
				for _, l := range strings.Split(block, "\n")[1:] {
					if l = strings.TrimSpace(l); l != "" {
						out = append(out, l)
					}
				}
				return out
			}
			root, config := directives("/ {\n    proxy_pass http://jabali_bulwark/;"), directives("^~ /api/config {")
			if !slices.Contains(root, "proxy_set_header X-Forwarded-Host $host;") || !slices.Contains(root, `proxy_set_header Accept-Encoding "";`) {
				t.Errorf("location / = %q", root)
			}
			// The same settings as location /, except these two lines.
			want := slices.Clone(root)
			for i, l := range want {
				switch l {
				case "proxy_pass http://jabali_bulwark/;":
					want[i] = "proxy_pass http://jabali_bulwark/api/config;"
				case "proxy_set_header X-Forwarded-Host $host;":
					want[i] = "proxy_set_header X-Forwarded-Host mail." + tc.domain + ".jabali.invalid;"
				}
			}
			if !slices.Equal(config, want) {
				t.Errorf("location ^~ /api/config =\n%q\nwant\n%q", config, want)
			}
		})
	}
}
