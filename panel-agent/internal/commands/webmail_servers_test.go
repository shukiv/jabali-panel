package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const (
	testPanelMailHost = "mail.panel.example"
	testTenantHost    = "mail.customer-a.com"
)

// webmailServersBox is a server where every condition for listing the
// domains' mail hosts holds: private addresses only, one webmail vhost as the
// agent renders it, no config saved in Bulwark's admin pages.
type webmailServersBox struct {
	adminConfig string // Bulwark's config.json, not there yet
}

func wireWebmailServers(t *testing.T) webmailServersBox {
	t.Helper()
	tmp := t.TempDir()
	origPublic, origPanel, origBranding, origJMAP, origEditor := webmailPublicBranding, panelBrandingDir, webmailBrandingEnvFile, webmailJMAPEnvFile, webmailEditorEnvFile
	origKey, origAddrs, origCtl := webmailServerIDsKeyFile, webmailInterfaceAddrs, runSystemctl
	t.Cleanup(func() {
		webmailPublicBranding, panelBrandingDir, webmailBrandingEnvFile, webmailJMAPEnvFile, webmailEditorEnvFile = origPublic, origPanel, origBranding, origJMAP, origEditor
		webmailServerIDsKeyFile, webmailInterfaceAddrs, runSystemctl = origKey, origAddrs, origCtl
	})
	webmailPublicBranding = filepath.Join(tmp, "public")
	panelBrandingDir = filepath.Join(tmp, "panel")
	webmailBrandingEnvFile = filepath.Join(tmp, "bulwark-branding.env")
	webmailJMAPEnvFile = filepath.Join(tmp, "bulwark.env")
	webmailEditorEnvFile = filepath.Join(tmp, "bulwark-editor.env")
	webmailServerIDsKeyFile = filepath.Join(tmp, "bulwark-server-ids.key")
	webmailInterfaceAddrs = testInterfaceAddrs("127.0.0.1/8", "10.0.0.5/24", "172.17.0.1/16", "192.168.1.5/24", "100.64.3.4/10", "169.254.1.1/16", "2001:db8::5/64")
	runSystemctl = func(context.Context, ...string) ([]byte, error) { return nil, nil }

	box := webmailServersBox{adminConfig: filepath.Join(tmp, "admin-config", "config.json")}
	for _, dir := range []string{webmailPublicBranding, filepath.Dir(box.adminConfig)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, webmailJMAPEnvFile, "HOSTNAME=127.0.0.1\nJMAP_SERVER_URL=https://"+testPanelMailHost+"\n"+
		jmapServersLine(testPanelMailHost)+"\nADMIN_CONFIG_DIR="+filepath.Dir(box.adminConfig)+"\n")

	// The vhost is the agent's own render, so the marker the check looks for
	// is the one the template has.
	if _, err := applyMailVhost(t, mailVhostParams("customer-a.com")); err != nil {
		t.Fatal(err)
	}
	return box
}

func testInterfaceAddrs(cidrs ...string) func() ([]net.Addr, error) {
	return func() ([]net.Addr, error) {
		var out []net.Addr
		for _, c := range cidrs {
			ip, n, err := net.ParseCIDR(c)
			if err != nil {
				return nil, err
			}
			out = append(out, &net.IPNet{IP: ip, Mask: n.Mask})
		}
		return out, nil
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// applyBrandingServers sends the branding with mailHosts and returns the
// JMAP_SERVERS line written, and the file's values.
func applyBrandingServers(t *testing.T, mailHosts ...string) (string, map[string]string) {
	t.Helper()
	raw, _ := json.Marshal(webmailBrandingApplyParams{BrandText: "Acme", MailHosts: mailHosts})
	if _, err := webmailBrandingApplyHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(webmailBrandingEnvFile)
	if err != nil {
		t.Fatal(err)
	}
	line := ""
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, jmapServersKey) {
			line = l
		}
	}
	return line, envValues(t, string(b))
}

func serverEntries(t *testing.T, values map[string]string) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := json.Unmarshal([]byte(values["JMAP_SERVERS"]), &out); err != nil {
		t.Fatalf("JMAP_SERVERS %q: %v", values["JMAP_SERVERS"], err)
	}
	return out
}

func assertJabaliAlone(t *testing.T, what, line string) {
	t.Helper()
	if want := jmapServersLine(testPanelMailHost); line != want {
		t.Errorf("%s: JMAP_SERVERS line =\n%s\nwant this server alone, as bulwark.env has it:\n%s", what, line, want)
	}
}

// Without a public IPv4 address each domain's mail host is trusted, and
// Bulwark's own requests to it, and to the panel's, go to Stalwart on the
// loopback. The entries carry nothing else: no admin access, no OAuth.
func TestWebmailServers_PrivateServerListsTheMailHosts(t *testing.T) {
	wireWebmailServers(t)
	_, values := applyBrandingServers(t, testTenantHost, "mail.b.example", testPanelMailHost)
	got := serverEntries(t, values)
	if len(got) != 3 {
		t.Fatalf("%d entries, want this server and the two other mail hosts: %v", len(got), got)
	}
	for i, host := range []string{testPanelMailHost, testTenantHost, "mail.b.example"} {
		e := got[i]
		if e["url"] != "https://"+host || e["internalUrl"] != "http://127.0.0.1:8446" || e["label"] != "Mail" || len(e) != 4 {
			t.Errorf("entry %d = %v, want %s with only an id, label, url and internalUrl", i, e, host)
		}
	}
	if got[0]["id"] != "jabali" {
		t.Errorf("the first entry's id = %v, want jabali, which DOMAIN_BRANDING binds every host to", got[0]["id"])
	}
}

func TestWebmailServers_PublicIPv4ListsThisServerAlone(t *testing.T) {
	wireWebmailServers(t)
	for name, addrs := range map[string]func() ([]net.Addr, error){
		"public":              testInterfaceAddrs("127.0.0.1/8", "10.0.0.5/24", "203.0.113.7/24"),
		"public, IPv4-mapped": testInterfaceAddrs("::ffff:203.0.113.7/120"),
		"just past CGNAT":     testInterfaceAddrs("100.128.0.1/10"),
		"unreadable":          func() ([]net.Addr, error) { return nil, errors.New("netlink") },
	} {
		webmailInterfaceAddrs = addrs
		line, _ := applyBrandingServers(t, testTenantHost)
		assertJabaliAlone(t, name, line)
	}
	if _, err := os.Stat(webmailServerIDsKeyFile); !os.IsNotExist(err) {
		t.Errorf("an id key was created although no domain is listed (%v)", err)
	}
}

// One enabled site that reaches Bulwark without the bound /api/config would
// show the whole list.
func TestWebmailServers_OldVhostListsThisServerAlone(t *testing.T) {
	wireWebmailServers(t)
	site := filepath.Join(mailVhostSitesEnabled, "other.conf")

	for name, conf := range map[string]string{
		"old vhost":     "server {\n  location / {\n    proxy_pass http://jabali_bulwark/;\n  }\n}\n",
		"by a variable": "server {\n  set $up jabali_bulwark;\n  location / { proxy_pass http://$up; }\n}\n",
	} {
		writeTestFile(t, site, conf)
		line, _ := applyBrandingServers(t, testTenantHost)
		assertJabaliAlone(t, name, line)
	}

	for name, conf := range map[string]string{
		"another site":         "server {\n  # not jabali_bulwark\n  location / { proxy_pass http://127.0.0.1:9000; }\n}\n",
		"upstream declaration": "upstream jabali_bulwark {\n  server unix:/run/jabali-bulwark/bulwark.sock;\n}\n",
	} {
		writeTestFile(t, site, conf)
		if _, values := applyBrandingServers(t, testTenantHost); len(serverEntries(t, values)) != 2 {
			t.Errorf("%s: kept the mail hosts from being listed", name)
		}
	}

	if err := os.Remove(site); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone.conf"), site); err != nil {
		t.Fatal(err)
	}
	line, _ := applyBrandingServers(t, testTenantHost)
	assertJabaliAlone(t, "unreadable site", line)
}

// In no-third-party mode Bulwark names every server in each page's CSP
// header. A word Bulwark doesn't know counts as on.
func TestWebmailServers_NoThirdPartyModeInTheEnvironment(t *testing.T) {
	values := map[string]bool{ // value as written in the file -> on
		"true": true, `"1"`: true, "yes": true, "On": true, "maybe": true, `"false # really"`: true,
		"": false, `""`: false, "false": false, "'False'": false, "0": false, "no": false, `"OFF"`: false,
	}
	for name, file := range map[string]*string{
		"bulwark.env": &webmailJMAPEnvFile, "bulwark-branding.env": &webmailBrandingEnvFile, "bulwark-editor.env": &webmailEditorEnvFile,
	} {
		t.Run(name, func(t *testing.T) {
			wireWebmailServers(t)
			before, err := os.ReadFile(*file)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			for v, on := range values {
				writeTestFile(t, *file, string(before)+"NO_THIRD_PARTY_TRAFFIC="+v+"\n")
				line, got := applyBrandingServers(t, testTenantHost)
				if on {
					assertJabaliAlone(t, v, line)
				} else if len(serverEntries(t, got)) != 2 {
					t.Errorf("%q counts as on", v)
				}
			}
		})
	}
}

// What Bulwark's admin pages saved wins over the environment.
func TestWebmailServers_AdminConfig(t *testing.T) {
	box := wireWebmailServers(t)
	for name, tc := range map[string]struct {
		config string
		listed bool
	}{
		"other settings":             {`{"appName":"Mail"}`, true},
		"own branding":               {`{"domainBranding":[]}`, false},
		"own server list":            {`{"jmapServers":null}`, false},
		"no-third-party mode":        {`{"noThirdPartyTraffic":true}`, false},
		"no-third-party mode, word":  {`{"noThirdPartyTraffic":"maybe"}`, false},
		"no-third-party mode, 1":     {`{"noThirdPartyTraffic":1}`, false},
		"no-third-party mode off":    {`{"noThirdPartyTraffic":false}`, true},
		"no-third-party mode, no":    {`{"noThirdPartyTraffic":"No"}`, true},
		"no-third-party mode, empty": {`{"noThirdPartyTraffic":""}`, true},
		"not JSON":                   {`{"appName":`, false},
		"empty file":                 {``, false},
		"not an object":              {`null`, false},
	} {
		writeTestFile(t, box.adminConfig, tc.config)
		line, values := applyBrandingServers(t, testTenantHost)
		if !tc.listed {
			assertJabaliAlone(t, name, line)
		} else if len(serverEntries(t, values)) != 2 {
			t.Errorf("%s: kept the mail hosts from being listed", name)
		}
	}

	replace := func(mk func(path string) error) {
		t.Helper()
		if err := os.Remove(box.adminConfig); err != nil {
			t.Fatal(err)
		}
		if err := mk(box.adminConfig); err != nil {
			t.Fatal(err)
		}
	}
	// Unreadable, whoever runs the test: a directory, a link, a FIFO (which
	// must not hold the agent up either).
	replace(func(p string) error { return os.Mkdir(p, 0o755) })
	line, _ := applyBrandingServers(t, testTenantHost)
	assertJabaliAlone(t, "directory", line)
	replace(func(p string) error { return os.Symlink(webmailJMAPEnvFile, p) })
	line, _ = applyBrandingServers(t, testTenantHost)
	assertJabaliAlone(t, "link", line)
	replace(func(p string) error { return syscall.Mkfifo(p, 0o600) })
	line, _ = applyBrandingServers(t, testTenantHost)
	assertJabaliAlone(t, "FIFO", line)

	replace(func(string) error { return nil })
	if _, values := applyBrandingServers(t, testTenantHost); len(serverEntries(t, values)) != 2 {
		t.Error("a missing config.json kept the mail hosts from being listed")
	}

	// Without ADMIN_CONFIG_DIR Bulwark keeps its config somewhere else.
	writeTestFile(t, webmailJMAPEnvFile, "JMAP_SERVER_URL=https://"+testPanelMailHost+"\n")
	line, _ = applyBrandingServers(t, testTenantHost)
	assertJabaliAlone(t, "no ADMIN_CONFIG_DIR", line)
}

// Without a usable JMAP_SERVER_URL no line is written: bulwark.env's applies.
func TestWebmailServers_NoServerURLWritesNoLine(t *testing.T) {
	wireWebmailServers(t)
	for _, env := range []string{"HOSTNAME=127.0.0.1\n", "JMAP_SERVER_URL=http://127.0.0.1:8446\n"} {
		writeTestFile(t, webmailJMAPEnvFile, env)
		if line, _ := applyBrandingServers(t, testTenantHost); line != "" {
			t.Errorf("%q: wrote %s", env, line)
		}
	}
}

// A list over the size of one environment string would keep webmail from
// starting. The domains' entries go, this server's and the wildcard stay.
func TestWebmailServers_OverBudgetListsThisServerAlone(t *testing.T) {
	wireWebmailServers(t)
	var hosts []string
	for i := 0; i < 1500; i++ {
		hosts = append(hosts, fmt.Sprintf("mail.customer-%d.example", i))
	}
	line, values := applyBrandingServers(t, hosts...)
	assertJabaliAlone(t, "1500 domains", line)
	if !strings.Contains(values["DOMAIN_BRANDING"], `{"host":"*.jabali.invalid","loginServerId":"jabali"}`) {
		t.Errorf("DOMAIN_BRANDING lost the wildcard: %s", values["DOMAIN_BRANDING"])
	}
	line, _ = applyBrandingServers(t, hosts[:500]...)
	if n := strings.Count(line, "internalUrl"); n != 501 || len(line) > agentwire.WebmailBrandingEnvBudget {
		t.Errorf("500 domains: %d entries in %d bytes, want 501 within the budget", n, len(line))
	}
}

// Bulwark takes an id from requests without a sign-in, so it must not tell
// the domain; it stays the same as long as the key does.
func TestWebmailServers_IDs(t *testing.T) {
	wireWebmailServers(t)
	id := func() string {
		t.Helper()
		_, values := applyBrandingServers(t, testTenantHost)
		return serverEntries(t, values)[1]["id"].(string)
	}
	first := id()
	if !regexp.MustCompile(`^d[0-9a-f]{20}$`).MatchString(first) || !regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`).MatchString(first) {
		t.Errorf("id %q is not one Bulwark takes, or not opaque", first)
	}
	if strings.Contains(first, "customer") {
		t.Errorf("id %q names the domain", first)
	}
	key, err := os.ReadFile(webmailServerIDsKeyFile)
	if err != nil || len(key) != 32 {
		t.Fatalf("key = %d bytes, %v", len(key), err)
	}
	if fi, err := os.Stat(webmailServerIDsKeyFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("key file = %v, %v, want mode 0600", fi, err)
	}
	if again := id(); again != first {
		t.Errorf("id changed between two renders: %s, %s", first, again)
	}
	if now, _ := os.ReadFile(webmailServerIDsKeyFile); !bytes.Equal(now, key) {
		t.Error("the key was replaced")
	}

	writeTestFile(t, webmailServerIDsKeyFile, strings.Repeat("k", 32))
	if other := id(); other == first {
		t.Error("the id doesn't depend on the key")
	}

	// A damaged key is reported, not replaced.
	writeTestFile(t, webmailServerIDsKeyFile, "short")
	line, _ := applyBrandingServers(t, testTenantHost)
	assertJabaliAlone(t, "short key", line)
	if b, _ := os.ReadFile(webmailServerIDsKeyFile); string(b) != "short" {
		t.Error("a damaged key was replaced")
	}
}

func TestWebmailServers_RefusesBadMailHosts(t *testing.T) {
	for _, h := range []string{"", "customer-a.com", "mail.Customer-A.com", "mail.a.com\nX=1", `mail.a.com"`, "mail.a.com/x"} {
		p := webmailBrandingApplyParams{MailHosts: []string{h}}
		if err := p.validate(); err == nil {
			t.Errorf("%q accepted", h)
		}
	}
}

// At a switchover no JMAP_SERVERS line may keep the old mail hostname:
// bulwark-branding.env's wins over the one in bulwark.env. Called again with
// the hostname unchanged, as the panel does all the time, it keeps the line.
func TestWebmailJMAPURLApply_DropsTheOldServerList(t *testing.T) {
	wireWebmailServers(t)
	restarts := 0
	runSystemctl = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "restart" {
			restarts++
		}
		return nil, nil
	}
	serversLines := func() string {
		t.Helper()
		var out []string
		for _, f := range []string{webmailJMAPEnvFile, webmailBrandingEnvFile} {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(l, jmapServersKey) {
					out = append(out, l)
				}
			}
		}
		return strings.Join(out, "\n")
	}
	const moved = "mx.example.net"

	applyBrandingServers(t, testTenantHost)
	if resp, err := applyJMAPURL(t, testPanelMailHost); err != nil || resp.Changed || restarts != 0 {
		t.Fatalf("same hostname: %+v, %v, %d restarts, want nothing done", resp, err, restarts)
	}
	if !strings.Contains(serversLines(), testTenantHost) {
		t.Fatal("same hostname: the domains' entries were dropped")
	}

	if resp, err := applyJMAPURL(t, moved); err != nil || !resp.Changed || restarts != 1 {
		t.Fatalf("switchover: %+v, %v, %d restarts", resp, err, restarts)
	}
	if got := serversLines(); got != jmapServersLine(moved) {
		t.Fatalf("after the switchover:\n%s\nwant only bulwark.env's line at %s", got, moved)
	}
	b, _ := os.ReadFile(webmailBrandingEnvFile)
	if fi, err := os.Stat(webmailBrandingEnvFile); err != nil || fi.Mode().Perm() != 0o600 || !strings.Contains(string(b), "DOMAIN_BRANDING=") {
		t.Errorf("the rest of bulwark-branding.env changed: %v, %v\n%s", fi, err, b)
	}

	// An update that rendered bulwark.env at the new name first: the old line
	// still goes, and webmail is restarted for it.
	applyBrandingServers(t, testTenantHost)
	env, _ := os.ReadFile(webmailJMAPEnvFile)
	writeTestFile(t, webmailJMAPEnvFile, strings.ReplaceAll(string(env), moved, "mx2.example.net"))
	if resp, err := applyJMAPURL(t, "mx2.example.net"); err != nil || !resp.Changed || restarts != 2 {
		t.Fatalf("bulwark.env already new: %+v, %v, %d restarts", resp, err, restarts)
	}
	if got := serversLines(); strings.Contains(got, moved) {
		t.Fatalf("bulwark.env already new: the old hostname stayed:\n%s", got)
	}
}

// A switchover in the middle of a branding call waits for it, then removes
// what it wrote.
func TestWebmailServers_SwitchoverDuringBrandingLeavesNoOldHost(t *testing.T) {
	wireWebmailServers(t)
	const moved = "mx.example.net"
	done := make(chan error, 1)
	private := webmailInterfaceAddrs
	// Called after JMAP_SERVER_URL is read and before the file is written.
	webmailInterfaceAddrs = func() ([]net.Addr, error) {
		go func() {
			raw, _ := json.Marshal(webmailJMAPURLApplyParams{MailHostname: moved})
			_, err := webmailJMAPURLApplyHandler(context.Background(), raw)
			done <- err
		}()
		select {
		case err := <-done: // it didn't wait
			done <- err
		case <-time.After(200 * time.Millisecond):
		}
		return private()
	}
	raw, _ := json.Marshal(webmailBrandingApplyParams{BrandText: "Acme", MailHosts: []string{testTenantHost}})
	if _, err := webmailBrandingApplyHandler(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{webmailJMAPEnvFile, webmailBrandingEnvFile} {
		if b, err := os.ReadFile(f); err != nil || strings.Contains(string(b), testPanelMailHost) {
			t.Errorf("%s still has the old mail hostname (%v):\n%s", filepath.Base(f), err, b)
		}
	}
}
