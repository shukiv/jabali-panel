package appseccfg

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeNginxFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestServerBlockNames(t *testing.T) {
	dir := t.TempDir()
	domain := writeNginxFile(t, dir, "example.com.conf", `server {
    listen 80;
    server_name example.com www.example.com alias.net;
}
server {
    listen 443 ssl;
    server_name example.com www.example.com alias.net;
}
`)
	mail := writeNginxFile(t, dir, "mail.conf", `server {
    server_name mail.example.com autoconfig.example.com autodiscover.example.com; # mail
}
`)
	other := writeNginxFile(t, dir, "other.conf", `server { listen 80; }
server {
    server_name docker.example.com;
}
server {
    server_name _;
}
server {
    server_name *.prev.test;
}
server {
    server_name ~^(?<sub>.+)\.regex\.test$;
}
server {
    # server_name evil.test;
    server_name "";
}
server {
    server_name other-a.test shared.test;
}
`)
	second := writeNginxFile(t, dir, "second.conf", `server {
    server_name other-b.test shared.test;
}
`)
	big := writeNginxFile(t, dir, "big.conf", "server_name big.test;\n"+strings.Repeat("#", maxVhostFileBytes))

	got := ServerBlockNames([]string{domain, mail, other, second, big, filepath.Join(dir, "missing.conf")})
	want := map[string][]string{
		"example.com":              {"example.com"},
		"www.example.com":          {"example.com"},
		"alias.net":                {"example.com"},
		"mail.example.com":         {"mail.example.com"},
		"autoconfig.example.com":   {"mail.example.com"},
		"autodiscover.example.com": {"mail.example.com"},
		"docker.example.com":       {"docker.example.com"},
		"shared.test":              {"other-a.test", "other-b.test"},
		"other-a.test":             {"other-a.test"},
		"other-b.test":             {"other-b.test"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ServerBlockNames:\n got %v\nwant %v", got, want)
	}
}

func TestVhostSet(t *testing.T) {
	m := map[string][]string{"alias.net": {"example.com"}, "shared.test": {"b.test", "a.test", "a.test"}, "bad.test": {"x y", "evil\".test"}}
	cases := []struct {
		host string
		m    map[string][]string
		want []string
	}{
		{"alias.net", m, []string{"example.com"}},
		{"shared.test", m, []string{"a.test", "b.test"}},
		{"www.x.test", m, []string{"www.x.test", "x.test"}},
		{"x.test", m, []string{"x.test"}},
		{"www.x.test", nil, []string{"www.x.test", "x.test"}},
		{"bad.test", m, []string{"bad.test"}}, // no valid entry: the default
	}
	for _, c := range cases {
		if got := vhostSet(c.host, c.m); !reflect.DeepEqual(got, c.want) {
			t.Errorf("vhostSet(%q) = %v, want %v", c.host, got, c.want)
		}
	}
}

var testVhostNames = map[string][]string{
	"alias.net":   {"example.com"},
	"example.com": {"example.com"},
	"multi.test":  {"a.test", "b.test"},
}

const (
	vhostHdr = `SecRule REQUEST_HEADERS:X-Jabali-Vhost `
	exprHdr  = `req.Header.Get("X-Jabali-Vhost")`
)

func TestRenderHostModes_VhostChain(t *testing.T) {
	got := RenderHostModes([]HostMode{{Host: "alias.net", Mode: HostModeDetect}}, testVhostNames)
	want := `SecRule REQUEST_HEADERS:Host "@streq alias.net" "id:9598000,phase:1,pass,nolog,chain"
    ` + vhostHdr + `"@streq example.com" "t:none,ctl:ruleRemoveById=949110,ctl:ruleRemoveById=949111,ctl:ruleRemoveById=980170"
`
	if !strings.HasSuffix(got, want) {
		t.Fatalf("host mode:\n%s\nwant suffix:\n%s", got, want)
	}
	if n := strings.Count(got, "ctl:"); n != 3 {
		t.Errorf("ctl actions on %d places, want only the last link (3 ids)", n)
	}
	multi := RenderHostModes([]HostMode{{Host: "multi.test", Mode: HostModeDetect}}, testVhostNames)
	if !strings.Contains(multi, `    `+vhostHdr+`"@rx ^(?:a\.test|b\.test)$" "t:none,ctl:`) {
		t.Errorf("multi-primary host mode:\n%s", multi)
	}
}

func TestRenderExclusions_VhostLink(t *testing.T) {
	sel := restRouteSelector
	plain := RenderExclusions([]Exclusion{{Host: "alias.net", URIPrefix: "/api/", RuleID: "942100"}}, testVhostNames)
	wantPlain := `SecRule REQUEST_HEADERS:Host "@streq alias.net" "id:9597000,phase:1,pass,nolog,chain"
    ` + vhostHdr + `"@streq example.com" "t:none,chain"
    SecRule REQUEST_URI "@beginsWith /api/" "t:none,chain"
    ` + TraversalGuard + `,chain"
    SecRule &ARGS_GET:` + sel + ` "@eq 0" "ctl:ruleRemoveById=942100"
SecRule REQUEST_HEADERS:Host "@streq alias.net" "id:9596000,` + restRouteDenyActions + `"
    SecRule REQUEST_URI "@beginsWith /api/" "t:none,chain"
    SecRule &ARGS_POST:` + sel + ` "@gt 0" "t:none"
`
	if !strings.HasSuffix(plain, wantPlain) {
		t.Fatalf("plain group:\n%s\nwant suffix:\n%s", plain, wantPlain)
	}

	cond := RenderExclusions([]Exclusion{{Host: "multi.test", URIPrefix: "/api/", RuleID: "942100", UserAgent: "Agent/1"}}, testVhostNames)
	wantCond := `SecRule REQUEST_HEADERS:Host "@streq multi.test" "id:9597000,phase:1,pass,nolog,chain"
    ` + vhostHdr + `"@rx ^(?:a\.test|b\.test)$" "t:none,chain"
    SecRule REQUEST_URI "@beginsWith /api/" "t:none,chain"
    ` + TraversalGuard + `,chain"
    SecRule &REQUEST_HEADERS:User-Agent "@eq 1" "chain"
    SecRule REQUEST_HEADERS:User-Agent "@beginsWith Agent/" "t:none,chain"
`
	i := strings.Index(cond, `SecRule REQUEST_HEADERS:Host "@streq multi.test" "id:9597000`)
	j := strings.Index(cond, `    SecRule &REQUEST_HEADERS:User-Agent`)
	if i < 0 || j < i || cond[i:j] != wantCond[:strings.Index(wantCond, "    SecRule &REQUEST_HEADERS")] {
		t.Fatalf("conditioned group links (Host, Vhost, URI, traversal, ...):\n%s", cond)
	}

	// No names known: each host's own name, and a www host also without www.
	www := RenderExclusions([]Exclusion{{Host: "www.x.test", URIPrefix: "/", RuleID: "942100"}}, nil)
	if !strings.Contains(www, "    "+vhostHdr+`"@rx ^(?:www\.x\.test|x\.test)$" "t:none,chain"`) {
		t.Errorf("default set for a www host:\n%s", www)
	}
}

func TestRenderRuleExclusions_VhostClause(t *testing.T) {
	e := Exclusion{Host: "alias.net", URIPrefix: "/api/", RuleID: "crowdsecurity/vpatch-CVE-2025-29927"}
	got := RenderRuleExclusions([]Exclusion{e}, testVhostNames)
	want := ` - filter: 'IsInBand == true && req.Host == "alias.net" && ` + exprHdr + ` in ["example.com"] && req.URL.Host == "" && req.URL.Path startsWith "/api/"`
	if !strings.Contains(got, want) {
		t.Fatalf("rule exclusion line:\n%s\nwant it to contain:\n%s", got, want)
	}
	multi := RenderRuleExclusions([]Exclusion{{Host: "multi.test", URIPrefix: "/api/", RuleID: e.RuleID}}, testVhostNames)
	if !strings.Contains(multi, `req.Host == "multi.test" && `+exprHdr+` in ["a.test", "b.test"] && req.URL.Host`) {
		t.Errorf("multi-primary rule exclusion:\n%s", multi)
	}
	// The body guard of a named exclusion only denies, so it is not narrowed.
	comp := RenderNamedRestRouteCompanions([]Exclusion{e})
	if strings.Contains(comp, "X-Jabali-Vhost") || !strings.Contains(comp, `SecRule REQUEST_HEADERS:Host "@streq alias.net" "id:9595000,`+restRouteDenyActions+`"`) {
		t.Errorf("named rest_route companion changed:\n%s", comp)
	}
}

func TestRenderBotExempt_VhostClauses(t *testing.T) {
	paths := renderBotPathExclusions([]BotPathExclusion{{Host: "alias.net", PathPrefix: "/api/"}}, testVhostNames)
	wantPath := `    - filter: 'req.Host == "alias.net" && ` + exprHdr + ` in ["example.com"] && req.URL.Host == "" && req.URL.Path startsWith "/api/" && !(req.URL.Path contains "..") && !(req.URL.Path contains "%")'` + "\n"
	if !strings.Contains(paths, wantPath) {
		t.Fatalf("path opt-out:\n%s\nwant it to contain:\n%s", paths, wantPath)
	}

	optout := RenderBotExempt(Opts{BotExemptHosts: []string{"alias.net", "www.y.test", "multi.test"}, VhostNames: testVhostNames})
	wantOut := `    - filter: (req.Host == "alias.net" || req.Host == "multi.test" || req.Host == "www.y.test") && ` + exprHdr +
		` in ["a.test", "b.test", "example.com", "www.y.test", "y.test"]` + "\n"
	if !strings.Contains(optout, wantOut) {
		t.Errorf("opt-out filter:\n%s\nwant it to contain:\n%s", optout, wantOut)
	}

	optin := RenderBotExempt(Opts{BotScope: "selected", BotIncludeHosts: []string{"alias.net", "www.y.test"}, VhostNames: testVhostNames})
	wantIn := `    - filter: req.Host not in ["alias.net", "www.y.test"] || ` + exprHdr + ` not in ["example.com", "www.y.test", "y.test"]` + "\n"
	if !strings.Contains(optin, wantIn) {
		t.Errorf("opt-in filter:\n%s\nwant it to contain:\n%s", optin, wantIn)
	}
	none := RenderBotExempt(Opts{BotScope: "selected", VhostNames: testVhostNames})
	if !strings.Contains(none, "    - filter: true\n") {
		t.Errorf("empty opt-in list must stay an unconditional exemption:\n%s", none)
	}
}

// A name that is not a plain host name in the map is never written out.
func TestVhostNames_InvalidValueNeverRendered(t *testing.T) {
	bad := map[string][]string{"alias.net": {`x" || true || "`, "bad one", "*.x.test"}}
	hostmode := RenderHostModes([]HostMode{{Host: "alias.net", Mode: HostModeDetect}}, bad)
	excl := RenderExclusions([]Exclusion{{Host: "alias.net", URIPrefix: "/api/", RuleID: "942100"}}, bad)
	rule := RenderRuleExclusions([]Exclusion{{Host: "alias.net", URIPrefix: "/api/", RuleID: "crowdsecurity/vpatch-CVE-2025-29927"}}, bad)
	bot := RenderBotExempt(Opts{BotExemptHosts: []string{"alias.net"}, VhostNames: bad,
		BotPathExclusions: []BotPathExclusion{{Host: "alias.net", PathPrefix: "/api/"}}})
	for name, out := range map[string]string{"host mode": hostmode, "exclusion": excl, "rule exclusion": rule, "bot exempt": bot} {
		for _, s := range []string{"|| true", "bad one", "*.x.test"} {
			if strings.Contains(out, s) {
				t.Errorf("%s renders an invalid map value %q:\n%s", name, s, out)
			}
		}
		if !strings.Contains(out, "alias.net") {
			t.Errorf("%s lost the host:\n%s", name, out)
		}
		// The invalid entries fall back to the host's own name.
		if !strings.Contains(out, "X-Jabali-Vhost") {
			t.Errorf("%s has no server block condition:\n%s", name, out)
		}
	}
}

func TestFileServerNames(t *testing.T) {
	dir := t.TempDir()
	f := writeNginxFile(t, dir, "example.test.conf", `server {
    server_name Example.Test www.example.test;
}
# server_name commented.test;
server {
    server_name _;
}
server {
    server_name *.example.test;
}
server {
    server_name ~^www\..*$;
}
server {
    server_name example.test alias.test;
}
server {
    server_name extra.test *.example.test _ ~^x\..*$;
}
`)
	want := []string{"example.test", "www.example.test", "alias.test", "extra.test"}
	if got := FileServerNames(f); !reflect.DeepEqual(got, want) {
		t.Fatalf("FileServerNames = %v, want %v", got, want)
	}
	if got := FileServerNames(filepath.Join(dir, "missing.conf")); got != nil {
		t.Fatalf("missing file = %v, want nil", got)
	}
	if got := FileServerNames(dir); got != nil {
		t.Fatalf("directory = %v, want nil", got)
	}
}
