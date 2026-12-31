package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"text/template"
)

// stalwartLocations returns each location of an nginx file (keyword to next
// keyword, comments removed) that proxies to Stalwart on 8446.
func stalwartLocations(conf string) []string {
	var out []string
	for _, loc := range nginxLocationRe.Split(nginxCommentRe.ReplaceAllString(conf, ""), -1) {
		if stalwartProxyRe.MatchString(loc) {
			out = append(out, loc)
		}
	}
	return out
}

// assertStalwartXFF checks every 8446 location overwrites X-Forwarded-For with
// $jabali_stalwart_xff and none appends the client's own header.
func assertStalwartXFF(t *testing.T, name, conf string, wantLocations int) {
	t.Helper()
	locs := stalwartLocations(conf)
	if len(locs) != wantLocations {
		t.Fatalf("%s: %d locations proxy to Stalwart, want %d", name, len(locs), wantLocations)
	}
	for _, loc := range locs {
		head := strings.TrimSpace(strings.SplitN(loc, "\n", 2)[0])
		if !strings.Contains(loc, stalwartXFFHeader) {
			t.Errorf("%s: location %q does not overwrite X-Forwarded-For", name, head)
		}
		if strings.Contains(loc, "$proxy_add_x_forwarded_for") {
			t.Errorf("%s: location %q appends the client's X-Forwarded-For", name, head)
		}
		if strings.Count(loc, "X-Forwarded-For") != 1 {
			t.Errorf("%s: location %q sets X-Forwarded-For more than once", name, head)
		}
	}
}

func TestMailVhost_EveryStalwartLocationOverwritesXFF(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    webmailVhostApplyParams
	}{
		{"webmail", webmailVhostApplyParams{}},
		{"no webmail", webmailVhostApplyParams{NoWebmail: true}},
		{"panel primary", webmailVhostApplyParams{IsPanelPrimary: true, PanelHostname: "panel.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			avail, _ := wireMailVhostPaths(t)
			wireNginxReload(t)
			tc.p.DomainName = "example.com"
			tc.p.SSLCertPath = "/etc/letsencrypt/live/example.com/fullchain.pem"
			tc.p.SSLKeyPath = "/etc/letsencrypt/live/example.com/privkey.pem"
			params, _ := json.Marshal(tc.p)
			if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
				t.Fatalf("apply: %v", err)
			}
			b, err := os.ReadFile(filepath.Join(avail, "example.com-mail.conf"))
			if err != nil {
				t.Fatal(err)
			}
			// Two JMAP routes, two DAV well-knowns, /dav/cal, /dav/card and the named principal.
			assertStalwartXFF(t, tc.name, string(b), 7)
		})
	}
}

// The committed reference template must not drift from the agent's copy on
// this point either.
func TestMailVhostReferenceTemplate_OverwritesXFF(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRootT(t), "install", "nginx", "jabali-mail-vhost.conf.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	assertStalwartXFF(t, "jabali-mail-vhost.conf.tmpl", string(b), 7)
}

// bulwarkXFFRe is the X-Forwarded-For line Bulwark's location may carry: the
// client's header with nginx's $remote_addr appended last, or $remote_addr alone.
var bulwarkXFFRe = regexp.MustCompile(`(?m)^\s*proxy_set_header\s+X-Forwarded-For\s+(\$proxy_add_x_forwarded_for|\$remote_addr)\s*;`)

// assertBulwarkClientAddressLast checks each location proxying to Bulwark ends
// its X-Forwarded-For with the address nginx saw.
func assertBulwarkClientAddressLast(t *testing.T, name, conf string) {
	t.Helper()
	n := 0
	for _, loc := range nginxLocationRe.Split(nginxCommentRe.ReplaceAllString(conf, ""), -1) {
		if !strings.Contains(loc, "http://jabali_bulwark") {
			continue
		}
		n++
		if strings.Count(loc, "X-Forwarded-For") != 1 || !bulwarkXFFRe.MatchString(loc) {
			t.Errorf("%s: Bulwark location %q must set X-Forwarded-For to $proxy_add_x_forwarded_for or $remote_addr, once",
				name, strings.TrimSpace(strings.SplitN(loc, "\n", 2)[0]))
		}
	}
	if n == 0 {
		t.Fatalf("%s: no location proxies to Bulwark", name)
	}
}

// Bulwark forwards the RIGHT-MOST X-Forwarded-For entry to Stalwart as the
// client's address, and Stalwart (xForwardedFor mode) trusts it. That entry is
// the real client only while nginx appends $remote_addr last; a location that
// passed the client's header through, or none, would let a client choose the
// address Stalwart rate-limits and CrowdSec bans.
func TestBulwarkLocation_ClientAddressLast(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    webmailVhostApplyParams
	}{
		{"webmail", webmailVhostApplyParams{}},
		{"panel primary", webmailVhostApplyParams{IsPanelPrimary: true, PanelHostname: "panel.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			avail, _ := wireMailVhostPaths(t)
			wireNginxReload(t)
			tc.p.DomainName = "example.com"
			tc.p.SSLCertPath = "/etc/letsencrypt/live/example.com/fullchain.pem"
			tc.p.SSLKeyPath = "/etc/letsencrypt/live/example.com/privkey.pem"
			params, _ := json.Marshal(tc.p)
			if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
				t.Fatalf("apply: %v", err)
			}
			b, err := os.ReadFile(filepath.Join(avail, "example.com-mail.conf"))
			if err != nil {
				t.Fatal(err)
			}
			assertBulwarkClientAddressLast(t, tc.name, string(b))
		})
	}
	b, err := os.ReadFile(filepath.Join(repoRootT(t), "install", "nginx", "jabali-mail-vhost.conf.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	assertBulwarkClientAddressLast(t, "jabali-mail-vhost.conf.tmpl", string(b))
}

func TestWebadminVhost_OverwritesXFF(t *testing.T) {
	var out bytes.Buffer
	tmpl := template.Must(template.New("w").Parse(stalwartAdminVhostTemplate))
	if err := tmpl.Execute(&out, webadminVhostTemplateData{ServerName: "panel.example.com", Port: 8449,
		SSLCertPath: "/etc/jabali/tls/panel.crt", SSLKeyPath: "/etc/jabali/tls/panel.key"}); err != nil {
		t.Fatal(err)
	}
	assertStalwartXFF(t, "webadmin", out.String(), 1)
}

// The map exists before nginx -t first sees a vhost that names it, and it is
// declared once: in its own conf.d file, never in a vhost.
func TestMailVhost_XFFMapWrittenFirstAndOnce(t *testing.T) {
	avail, _ := wireMailVhostPaths(t)
	_ = os.Remove(stalwartXFFMapConf)
	t.Cleanup(func() { _ = os.Remove(stalwartXFFMapConf) })
	tested := 0
	orig := nginxTestAndReload
	nginxTestAndReload = func(context.Context) error {
		tested++
		if b, err := os.ReadFile(stalwartXFFMapConf); err != nil || string(b) != stalwartXFFMap {
			t.Errorf("nginx -t ran without the X-Forwarded-For map in place (err=%v)", err)
		}
		return nil
	}
	t.Cleanup(func() { nginxTestAndReload = orig })

	for _, d := range []string{"example.com", "example.org"} {
		params, _ := json.Marshal(webmailVhostApplyParams{DomainName: d,
			SSLCertPath: "/etc/ssl/" + d + ".pem", SSLKeyPath: "/etc/ssl/" + d + ".key"})
		if _, err := webmailVhostApplyHandler(context.Background(), params); err != nil {
			t.Fatalf("apply %s: %v", d, err)
		}
	}
	if tested == 0 {
		t.Fatal("nginx -t never ran")
	}
	decl := regexp.MustCompile(`map\s+\$remote_addr\s+\$jabali_stalwart_xff`)
	count := 0
	for _, dir := range []string{avail, filepath.Dir(stalwartXFFMapConf)} {
		files, _ := filepath.Glob(filepath.Join(dir, "*"))
		for _, f := range files {
			b, _ := os.ReadFile(f)
			count += len(decl.FindAll(b, -1))
		}
	}
	if count != 1 {
		t.Fatalf("$jabali_stalwart_xff is declared %d times, want 1", count)
	}
}

// The map leaves out exactly the addresses Stalwart refuses in the header
// (is_loopback_claim: 127.0.0.0/8, ::1, v4-mapped 127/8).
func TestStalwartXFFMap_LoopbackClientsSendNoHeader(t *testing.T) {
	m := regexp.MustCompile(`"~\*([^"]+)" ""`).FindStringSubmatch(stalwartXFFMap)
	if m == nil {
		t.Fatal("no loopback regex in the map")
	}
	if !strings.Contains(stalwartXFFMap, "default $remote_addr;") {
		t.Fatal("the map's default is not $remote_addr")
	}
	re := regexp.MustCompile("(?i)" + m[1])
	for addr, empty := range map[string]bool{
		"127.0.0.1": true, "127.0.1.1": true, "127.255.0.9": true, "::1": true,
		"::ffff:127.0.0.1": true, "::FFFF:127.0.0.2": true, "::127.0.0.1": true,
		"203.0.113.5": false, "10.1.2.3": false, "2001:db8::1": false, "::ffff:203.0.113.5": false,
		"::10": false, "1127.0.0.1": false, "fe80::1": false,
	} {
		if got := re.MatchString(addr); got != empty {
			t.Errorf("%s: header left out = %v, want %v", addr, got, empty)
		}
	}
}

func writeNginxFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	safeStalwartVhost = `server {
  # a comment naming http://127.0.0.1:8446 counts for nothing
  location /jmap {
    proxy_pass http://127.0.0.1:8446;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $jabali_stalwart_xff;
  }
  location / { proxy_pass http://jabali_bulwark/; proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for; }
}
`
	// A vhost an older agent wrote: the client's own header reaches Stalwart.
	oldStalwartVhost = `server {
  location /jmap {
    proxy_pass http://127.0.0.1:8446;
    proxy_set_header Host $host;
  }
}
`
	appendStalwartVhost = `server {
  location / {
    proxy_pass http://127.0.0.1:8446;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
  }
}
`
)

func TestStalwartProxiesWithoutXFF(t *testing.T) {
	_, enabled := wireMailVhostPaths(t)
	confd := filepath.Dir(stalwartXFFMapConf)
	safe := writeNginxFile(t, enabled, "a-mail.conf", safeStalwartVhost)
	if got, err := stalwartProxiesWithoutXFF(); err != nil || len(got) != 0 {
		t.Fatalf("safe vhost reported unsafe: %v %v", got, err)
	}
	old := writeNginxFile(t, enabled, "b-mail.conf", oldStalwartVhost)
	app := writeNginxFile(t, confd, "hand-made.conf", appendStalwartVhost)
	t.Cleanup(func() { _ = os.Remove(app) })
	_ = os.Symlink(filepath.Join(t.TempDir(), "gone.conf"), filepath.Join(enabled, "dangling.conf"))
	got, err := stalwartProxiesWithoutXFF()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{old: true, app: true}
	if len(got) != 2 || !want[got[0]] || !want[got[1]] {
		t.Fatalf("unsafe = %v, want %s and %s (not %s)", got, old, app, safe)
	}
}

// fakeHTTPSingleton serves x:Http/get from *cur and applies x:Http/set to it;
// it counts settings reloads.
func fakeHTTPSingleton(t *testing.T, cur map[string]any, sets *int, reloads *int) {
	t.Helper()
	srv := newJMAPServer(t, map[string]jmapHandler{
		"x:Http/get": func(args json.RawMessage) (any, *jmapFakeError) {
			var p struct {
				IDs []string `json:"ids"`
			}
			_ = json.Unmarshal(args, &p)
			if len(p.IDs) != 1 || p.IDs[0] != "singleton" {
				return nil, &jmapFakeError{Type: "invalidArguments", Description: "not the singleton"}
			}
			return map[string]any{"list": []any{cur}, "notFound": []string{}}, nil
		},
		"x:Http/set": func(args json.RawMessage) (any, *jmapFakeError) {
			var p struct {
				Update map[string]map[string]any `json:"update"`
			}
			_ = json.Unmarshal(args, &p)
			for k, v := range p.Update["singleton"] {
				cur[k] = v
			}
			*sets++
			return map[string]any{"updated": map[string]any{"singleton": nil}}, nil
		},
		"x:Action/set": func(json.RawMessage) (any, *jmapFakeError) {
			*reloads++
			return map[string]any{"created": map[string]any{"reload": nil}}, nil
		},
	})
	t.Cleanup(srv.Close)
	wireJMAP(t, srv)
}

func runClientIPEnsure(t *testing.T) mailClientIPResponse {
	t.Helper()
	out, err := mailClientIPEnsureHandler(context.Background(), nil)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	return out.(mailClientIPResponse)
}

func TestMailClientIPEnsure(t *testing.T) {
	_, enabled := wireMailVhostPaths(t)
	writeNginxFile(t, enabled, "a-mail.conf", safeStalwartVhost)
	cur := map[string]any{"id": "singleton", "clientIpSource": "peer", "forwardedHops": float64(3),
		"rateLimitAnonymous": map[string]any{"count": 100, "period": 60000}}
	var sets, reloads int
	fakeHTTPSingleton(t, cur, &sets, &reloads)

	// Every vhost safe: Stalwart takes the address nginx wrote.
	resp := runClientIPEnsure(t)
	if !resp.Changed || resp.ClientIPSource != "xForwardedFor" || cur["clientIpSource"] != "xForwardedFor" || cur["forwardedHops"] != float64(1) {
		t.Fatalf("not switched to X-Forwarded-For: resp=%+v cur=%v", resp, cur)
	}
	if sets != 1 || reloads != 1 {
		t.Fatalf("sets=%d reloads=%d, want 1 and 1", sets, reloads)
	}

	// Again: nothing to change, no write, no reload.
	if resp := runClientIPEnsure(t); resp.Changed || sets != 1 || reloads != 1 {
		t.Fatalf("second run changed something: resp=%+v sets=%d reloads=%d", resp, sets, reloads)
	}

	// An enabled vhost lets the client's header through: back to peer.
	writeNginxFile(t, enabled, "b-mail.conf", oldStalwartVhost)
	resp = runClientIPEnsure(t)
	if !resp.Changed || resp.ClientIPSource != "peer" || cur["clientIpSource"] != "peer" || len(resp.Unsafe) != 1 {
		t.Fatalf("not back on peer with an unsafe vhost: resp=%+v cur=%v", resp, cur)
	}
	if _, touched := cur["rateLimitAnonymous"]; !touched {
		t.Fatal("the patch dropped other x:Http settings")
	}
}

// While an old vhost is enabled a peer-mode Stalwart is left on peer.
func TestMailClientIPEnsure_StaysPeerWhileUnsafe(t *testing.T) {
	_, enabled := wireMailVhostPaths(t)
	writeNginxFile(t, enabled, "b-mail.conf", oldStalwartVhost)
	cur := map[string]any{"clientIpSource": "peer", "forwardedHops": float64(1)}
	var sets, reloads int
	fakeHTTPSingleton(t, cur, &sets, &reloads)
	if resp := runClientIPEnsure(t); resp.Changed || sets != 0 || resp.ClientIPSource != "peer" {
		t.Fatalf("switched with an unsafe vhost: resp=%+v sets=%d", resp, sets)
	}
}

// Stalwart 0.16 has no clientIpSource: left alone.
func TestMailClientIPEnsure_OldStalwartLeftAlone(t *testing.T) {
	wireMailVhostPaths(t)
	cur := map[string]any{"id": "singleton"}
	var sets, reloads int
	fakeHTTPSingleton(t, cur, &sets, &reloads)
	if resp := runClientIPEnsure(t); !resp.Unsupported || sets != 0 || reloads != 0 {
		t.Fatalf("resp=%+v sets=%d reloads=%d", resp, sets, reloads)
	}
}

func TestMailClientIPEnsure_StalwartDownSkips(t *testing.T) {
	wireMailVhostPaths(t)
	origURL, origTok, origClient := stalwartAdminURLFunc, stalwartAdminTokenFunc, stalwartHTTPClientFunc
	stalwartAdminURLFunc = func() string { return "http://127.0.0.1:1" }
	stalwartAdminTokenFunc = func() (string, error) { return "t", nil }
	t.Cleanup(func() {
		stalwartAdminURLFunc, stalwartAdminTokenFunc, stalwartHTTPClientFunc = origURL, origTok, origClient
	})
	if resp := runClientIPEnsure(t); !resp.Skipped {
		t.Fatalf("expected skipped, got %+v", resp)
	}
}
