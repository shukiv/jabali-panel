package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// GH #2997: ip_access renders as a request-wide geo + map check, never a
// `location`. These tests render the whole vhost template, the same one
// writeVhost executes, from the params the panel sends.

const ipAccessRootDeny = `[{"path":"/","mode":"deny_list","ips":["203.0.113.0/24"]}]`

func ipAccessVhost(t *testing.T, domain, rulesJSON string, mutate func(*vhostData)) (out string, vd vhostData) {
	t.Helper()
	return ipAccessVhostDirectives(t, domain, rulesJSON, "", mutate)
}

// ipAccessVhostDirectives is ipAccessVhost with the params' rule_directives set,
// computing the flags the way domainCreateHandler does.
func ipAccessVhostDirectives(t *testing.T, domain, rulesJSON, ruleDirectives string, mutate func(*vhostData)) (out string, vd vhostData) {
	t.Helper()
	var p domainCreateParams
	body, err := json.Marshal(map[string]any{"domain": domain, "rule_directives": ruleDirectives, "ip_access": json.RawMessage(rulesJSON)})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatal(err)
	}
	pre, chk, pchk := buildIPAccess(p.Domain, p.IPAccess, ipAccessErrorPages(p))
	vd = gh896VhostData(false)
	vd.Domain = domain
	vd.ServeHTTPS = true
	vd.IPAccessPreamble, vd.IPAccessCheck, vd.IPAccessPreviewCheck = pre, chk, pchk
	vd.RuleDirectives = p.RuleDirectives
	vd.RootOverridden = directivesOverrideRoot(p.CustomDirectives, p.RuleDirectives)
	if mutate != nil {
		mutate(&vd)
	}
	return mustRenderVhost(t, vd), vd
}

var ipAccessCheckRE = regexp.MustCompile(`if \(\$(jabali_ipacc_[0-9a-f]{12}_\d+_b)\) \{ return 403; \}`)

func TestIPAccess_RootDenyKeepsPHPAndChecksBothServers(t *testing.T) {
	out, vd := ipAccessVhost(t, "example.com", ipAccessRootDeny, nil)
	if vd.RootOverridden {
		t.Fatal("ip_access must not set RootOverridden")
	}
	if !strings.Contains(out, "fastcgi_pass") || !strings.Contains(out, "location ~ \\.php$") {
		t.Fatal("PHP locations must survive an ip_access rule on /")
	}
	first := strings.Index(out, "server {")
	if g, m := strings.Index(out, "geo $jabali_ipacc_"), strings.Index(out, "map \"$jabali_ipacc_"); g < 0 || m < 0 || g > first || m > first {
		t.Fatalf("geo (%d) and map (%d) must precede the first server { (%d)", g, m, first)
	}
	// ACME and error-page exemptions come before the path line (maps match in order).
	acme := strings.Index(out, `"~^1:80:/\\.well-known/acme-challenge/" 0;`)
	errp := strings.Index(out, `"~^1:\\d+:/jabali-err-(?:403|404|500)\\.html\\z" 0;`)
	path := strings.Index(out, `"~^1:\\d+:/" 1;`)
	if acme < 0 || errp < 0 || path < 0 || !(acme < errp && errp < path) {
		t.Fatalf("exemptions must come before the path line: acme=%d err=%d path=%d", acme, errp, path)
	}
	servers := strings.Split(out[first:], "\nserver {")
	if len(servers) != 2 {
		t.Fatalf("want a :80 and a :443 server, got %d", len(servers))
	}
	for i, s := range servers {
		head := s[:strings.Index(s, "\n    root ")]
		if !ipAccessCheckRE.MatchString(head) {
			t.Errorf("server %d: check missing before root", i)
		}
	}
}

func TestIPAccess_RedirectBlockHasNoCheck(t *testing.T) {
	out, _ := ipAccessVhost(t, "example.com", ipAccessRootDeny, func(vd *vhostData) { vd.RedirectHTTPS = true })
	first := strings.Index(out, "server {")
	redirect := out[first : strings.Index(out[first:], "\nserver {")+first]
	if !strings.Contains(redirect, "return 301 https://") {
		t.Fatal("expected the :80 redirect block first")
	}
	if ipAccessCheckRE.MatchString(redirect) {
		t.Error("the pure-redirect :80 block needs no check")
	}
}

func TestIPAccess_PreviewContentBlockChecked(t *testing.T) {
	out, _ := ipAccessVhost(t, "example.com", ipAccessRootDeny, func(vd *vhostData) {
		vd.PreviewHost = "p.example.net"
		vd.PreviewCertPath, vd.PreviewKeyPath = "/etc/ssl/p.pem", "/etc/ssl/p.key"
		vd.PreviewUpstream = "https://127.0.0.1:443"
	})
	i := strings.Index(out, "server_name p.example.net;\n")
	if i < 0 {
		t.Fatal("no preview server")
	}
	rest := out[i+1:]
	j := strings.Index(rest, "server_name p.example.net;") // the :443 content block
	content := rest[j:]
	if !ipAccessGeoCheckRE.MatchString(content[:strings.Index(content, "location /")]) {
		t.Error("preview content block must carry the geo check before location /")
	}
	redirect := out[i:]
	redirect = redirect[:strings.Index(redirect, "return 301")]
	if ipAccessCheckRE.MatchString(redirect) {
		t.Error("the preview :80 redirect block needs no check")
	}
}

func TestIPAccess_TwoRulesDistinctNames(t *testing.T) {
	rules := `[{"path":"/","mode":"deny_list","ips":["203.0.113.1"]},{"path":"/admin","mode":"allow_list","ips":["198.51.100.0/24"]}]`
	out, _ := ipAccessVhost(t, "example.com", rules, nil)
	if n := strings.Count(out, "geo $jabali_ipacc_"); n != 2 {
		t.Errorf("geo blocks = %d, want 2", n)
	}
	if n := strings.Count(out, "map \"$jabali_ipacc_"); n != 2 { // one _b per rule
		t.Errorf("map blocks = %d, want 2", n)
	}
	checks := ipAccessCheckRE.FindAllStringSubmatch(out[:strings.Index(out, "\n    root ")], -1)
	if len(checks) < 2 || checks[0][1] == checks[1][1] {
		t.Errorf("want two distinct check variables, got %v", checks)
	}
}

func TestIPAccess_HashNeverCollides(t *testing.T) {
	if ipAccessHash("a.b-c.com") == ipAccessHash("a.b.c.com") {
		t.Fatal("a.b-c.com and a.b.c.com must not share a variable name")
	}
	if ipAccessHash("Example.COM") != ipAccessHash("example.com") {
		t.Fatal("the name is lowercased before hashing")
	}
}

// A quote, semicolon, brace or hash in a path is data: the key stays one quoted
// string and the helper reads it back as the literal path.
func TestIPAccess_HostilePathStaysInert(t *testing.T) {
	path := `/a"; deny all; #{`
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: path, Mode: "deny_list", IPs: []string{"203.0.113.1"}}}, true)
	if got := ipAccessMapValue(t, pre, 1, "1:443:"+path+"/x"); got != "1" {
		t.Errorf("hostile path not matched literally: %s", got)
	}
	if got := ipAccessMapValue(t, pre, 1, "1:443:/a"); got != "0" {
		t.Errorf("hostile path matched a shorter URI: %s", got)
	}
	for _, line := range strings.Split(pre, "\n") {
		if strings.Contains(line, "deny all") && !strings.HasPrefix(line, `    "`) {
			t.Errorf("path text escaped its quoted key: %q", line)
		}
	}
}

func TestIPAccess_BadAddressDroppedAndDuplicatesMerged(t *testing.T) {
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: "/", Mode: "allow_list", IPs: []string{"203.0.113.9", "203.0.113.9/32", "x; deny all", "2001:db8::/32"}}}, true)
	if strings.Contains(pre, "deny all") || strings.Count(pre, "203.0.113.9/32 0;") != 1 || !strings.Contains(pre, "2001:db8::/32 0;") {
		t.Errorf("unexpected geo block:\n%s", pre)
	}
}

func TestIPAccess_AllowListZeroIPsBlocksEveryone(t *testing.T) {
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: "/", Mode: "allow_list"}}, true)
	if !strings.Contains(pre, "default 1;") {
		t.Errorf("an allow list with no IPs must block everyone:\n%s", pre)
	}
}

func TestIPAccess_PathIsQuotedRegex(t *testing.T) {
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: "/a.b+c", Mode: "deny_list", IPs: []string{"203.0.113.1"}}}, true)
	if want := `"~^1:\\d+:/a\\.b\\+c" 1;`; !strings.Contains(pre, want) {
		t.Errorf("want %s in:\n%s", want, pre)
	}
}

func TestIPAccess_ACMEAllowAllAndVolatileMaps(t *testing.T) {
	out, _ := ipAccessVhost(t, "example.com", ipAccessRootDeny+"", nil)
	acme := out[strings.Index(out, "location ^~ /.well-known/acme-challenge/"):]
	acme = acme[:strings.Index(acme, "\n    }\n")]
	if !strings.Contains(acme, "allow all;") {
		t.Error("the ACME location must carry allow all;")
	}
	for _, m := range regexp.MustCompile(`(?s)map "[^}]*\}`).FindAllString(out, -1) {
		if !strings.Contains(m, "volatile;") {
			t.Errorf("map without volatile:\n%s", m)
		}
	}
}

func TestIPAccess_EveryFastCGILocationStartsWithChecks(t *testing.T) {
	rules := `[{"path":"/","mode":"deny_list","ips":["203.0.113.1"]},{"path":"/admin","mode":"allow_list","ips":["198.51.100.1"]}]`
	out, vd := ipAccessVhost(t, "example.com", rules, func(vd *vhostData) { vd.EnablePathInfo = true })
	want := strings.Split(strings.TrimSpace(vd.IPAccessCheck), "\n")
	locRE := regexp.MustCompile(`(?m)^\s*location [^\n]*\{\n`)
	seen := 0
	for _, loc := range locRE.FindAllStringIndex(out, -1) {
		body := out[loc[1]:]
		body = body[:strings.Index(body, "\n    }\n")]
		if !strings.Contains(body, "fastcgi_pass") {
			continue
		}
		seen++
		lines := strings.Split(body, "\n")
		for i, w := range want {
			if strings.TrimSpace(lines[i]) != strings.TrimSpace(w) {
				t.Errorf("location %q line %d = %q, want %q", out[loc[0]:loc[1]], i, lines[i], w)
			}
		}
	}
	if seen != 6 { // index.php, .php and PATH_INFO, in both server blocks
		t.Errorf("fastcgi locations = %d, want 6", seen)
	}
}

func TestIPAccess_PreviewAndTwoRulesEveryVariableDefinedOnce(t *testing.T) {
	rules := `[{"path":"/","mode":"deny_list","ips":["203.0.113.1"]},{"path":"/admin","mode":"allow_list","ips":["198.51.100.1"]}]`
	out, _ := ipAccessVhost(t, "example.com", rules, func(vd *vhostData) {
		vd.PreviewHost = "p.example.net"
		vd.PreviewCertPath, vd.PreviewKeyPath = "/etc/ssl/p.pem", "/etc/ssl/p.key"
		vd.PreviewUpstream = "https://127.0.0.1:443"
	})
	defined := map[string]int{}
	for _, m := range regexp.MustCompile(`(?m)^geo \$(jabali_ipacc_\w+) \{`).FindAllStringSubmatch(out, -1) {
		defined[m[1]]++
	}
	for _, m := range regexp.MustCompile(`(?m)^map "[^"]*" \$(jabali_ipacc_\w+) \{`).FindAllStringSubmatch(out, -1) {
		defined[m[1]]++
	}
	if len(defined) != 4 { // geo and _b per rule
		t.Fatalf("want 4 defined variables, got %v", defined)
	}
	for name, n := range defined {
		if n != 1 {
			t.Errorf("%s defined %d times", name, n)
		}
	}
	for _, m := range ipAccessCheckRE.FindAllStringSubmatch(out, -1) {
		if defined[m[1]] != 1 {
			t.Errorf("check names %s, which the preamble does not define", m[1])
		}
	}
}

// Contract: this is the JSON panel-api sends for one rule (pinned on the panel
// side by reconciler TestCreateDomainOnAgent_SendsIPAccess).
func TestIPAccess_PanelJSONContract(t *testing.T) {
	var p domainCreateParams
	if err := json.Unmarshal([]byte(`{"domain":"example.com","ip_access":[{"path":"/","mode":"deny_list","ips":["203.0.113.0/24"]}]}`), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.IPAccess) != 1 || p.IPAccess[0].Path != "/" || p.IPAccess[0].Mode != "deny_list" || len(p.IPAccess[0].IPs) != 1 || p.IPAccess[0].IPs[0] != "203.0.113.0/24" {
		t.Fatalf("decoded %+v", p.IPAccess)
	}
}

// ---- map evaluation helper ----

var ipAccessMapLineRE = regexp.MustCompile(`^    "((?:[^"\\]|\\.)*)" ([01]);$`)

// ipAccessUnquote reads an nginx quoted string: \\ is \ and \" is ".
func ipAccessUnquote(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '\\' || s[i+1] == '"') {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ipAccessMapValue evaluates the map of rule n (1-based) found in out for key
// ("<geo>:<port>:<uri>") the way nginx does: regex lines in order, first match
// wins, default 0. It fails the test when the map is missing or a line is not
// a quoted "~regex" entry.
func ipAccessMapValue(t *testing.T, out string, n int, key string) string {
	t.Helper()
	return ipAccessMapEval(t, out, n, `:\$server_port:\$uri`, key)
}

func ipAccessMapEval(t *testing.T, out string, n int, keySrc, key string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)map "\$jabali_ipacc_[0-9a-f]{12}_` + strconv.Itoa(n) + keySrc + `" \$\S+ \{(.*?)\n\}`)
	m := re.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no map for rule %d with key source %q in:\n%s", n, keySrc, out)
	}
	for _, line := range strings.Split(m[1], "\n") {
		if line == "" || strings.TrimSpace(line) == "volatile;" || strings.TrimSpace(line) == "default 0;" {
			continue
		}
		lm := ipAccessMapLineRE.FindStringSubmatch(line)
		if lm == nil {
			t.Fatalf("map line is not a quoted key: %q", line)
		}
		rx := ipAccessUnquote(lm[1])
		if !strings.HasPrefix(rx, "~") {
			t.Fatalf("map key is not a regex: %q", rx)
		}
		if regexp.MustCompile(rx[1:]).MatchString(key) {
			return lm[2]
		}
	}
	return "0"
}

func ipAccessRootPre(t *testing.T, path string) string {
	t.Helper()
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: path, Mode: "deny_list", IPs: []string{"203.0.113.1"}}}, true)
	return pre
}

// F1: the ACME exemption is for port 80 only. Only the :80 server has the
// static ACME location; on :443 and in the preview block the same URI reaches
// the site, and a .php there would run.
func TestIPAccess_ACMEExemptionOnlyOnPort80(t *testing.T) {
	pre := ipAccessRootPre(t, "/")
	for _, c := range []struct{ key, want string }{
		{"1:443:/.well-known/acme-challenge/x.php", "1"},
		{"1:443:/.well-known/acme-challenge/tok", "1"},
		{"1:80:/.well-known/acme-challenge/tok", "0"},
		{"1:443:/jabali-err-404.html", "0"},
		{"1:443:/jabali-err-1.html", "1"},
		{"1:443:/jabali-err-502.html", "1"},
		{"0:443:/x", "0"},
		{"1:443:/x", "1"},
	} {
		if got := ipAccessMapValue(t, pre, 1, c.key); got != c.want {
			t.Errorf("%s = %s, want %s", c.key, got, c.want)
		}
	}
}

func TestIPAccess_PreviewPort443NotExempt(t *testing.T) {
	out, _ := ipAccessVhost(t, "example.com", ipAccessRootDeny, func(vd *vhostData) {
		vd.PreviewHost = "p.example.net"
		vd.PreviewCertPath, vd.PreviewKeyPath = "/etc/ssl/p.pem", "/etc/ssl/p.key"
		vd.PreviewUpstream = "https://127.0.0.1:443"
	})
	if got := ipAccessMapValue(t, out, 1, "1:443:/.well-known/acme-challenge/tok"); got != "1" {
		t.Errorf("the preview's 443 must not exempt the ACME path, got %s", got)
	}
}

// The port-80 exemption relies on the server holding the static ACME location
// listening on a literal port 80.
func TestIPAccess_ACMEServerListensOnPort80(t *testing.T) {
	listen80 := regexp.MustCompile(`(?m)^\s*listen (?:[0-9.]+:)?80;`)
	for _, ip := range []string{"", "192.0.2.10"} {
		for _, redirect := range []bool{false, true} {
			out, _ := ipAccessVhost(t, "example.com", ipAccessRootDeny, func(vd *vhostData) {
				vd.ListenIPv4 = ip
				vd.RedirectHTTPS = redirect
			})
			found := 0
			for _, block := range strings.Split(out, "\nserver {") {
				if !strings.Contains(block, "location ^~ /.well-known/acme-challenge/") {
					continue
				}
				found++
				if !listen80.MatchString(block) {
					t.Errorf("ListenIPv4=%q redirect=%v: ACME server does not listen on 80:\n%s", ip, redirect, block)
				}
			}
			if found != 1 {
				t.Errorf("ListenIPv4=%q redirect=%v: %d ACME servers, want 1", ip, redirect, found)
			}
		}
	}
}

// F2: every location the template owns that serves site content carries the
// check as its first lines, so a server-scope rewrite into the path is caught
// where it lands, not only where PHP runs.
func TestIPAccess_EveryContentLocationStartsWithChecks(t *testing.T) {
	rules := `[{"path":"/","mode":"deny_list","ips":["203.0.113.1"]},{"path":"/admin","mode":"allow_list","ips":["198.51.100.1"]}]`
	out, vd := ipAccessVhost(t, "example.com", rules, func(vd *vhostData) {
		vd.CacheEnabled = true
		vd.EnablePathInfo = true
		vd.InterceptErrors = true
		vd.DefaultPage = "/var/lib/jabali/default/example.com.html"
		vd.WPSubdirRoutes = []string{"/shop"}
		vd.DirectoryPrivacyDirectives = buildDirectoryPrivacyDirectives([]directoryPrivacyRule{
			{RuleID: "01HZZZ8RMJG3K4P5N6Q7R8S9T0", Path: "/private", Realm: "R"},
		}, vd.IPAccessCheck)
	})
	want := strings.Split(strings.TrimSpace(vd.IPAccessCheck), "\n")
	excluded := []string{"jabali-err-", "jabali-default-page", "@jabali_missing", "woocommerce_uploads", "wc-logs", "wp-content/uploads|sites", "^~ /.well-known/acme-challenge/"}
	locRE := regexp.MustCompile(`(?m)^[ \t]*location ([^\n{]*)\{([^\n]*)\n`)
	checked := 0
	seenExcluded := map[string]bool{}
	for _, loc := range locRE.FindAllStringSubmatchIndex(out, -1) {
		head := out[loc[2]:loc[3]]
		skip := ""
		for _, e := range excluded {
			if strings.Contains(head, e) {
				skip = e
			}
		}
		body := out[loc[1]:]
		if i := strings.Index(body, "\n    }\n"); i >= 0 {
			body = body[:i]
		}
		if skip != "" {
			seenExcluded[skip] = true
			if strings.Contains(out[loc[0]:loc[1]]+body, "jabali_ipacc_") {
				t.Errorf("excluded location %q must not carry the check", head)
			}
			continue
		}
		checked++
		lines := strings.Split(body, "\n")
		for i, w := range want {
			if i >= len(lines) || strings.TrimSpace(lines[i]) != strings.TrimSpace(w) {
				t.Errorf("location %q: line %d is not %q:\n%s", strings.TrimSpace(head), i, w, body)
				break
			}
		}
	}
	// /, /shop/, css/js, html, ^~ /private/, index.php, .php, PATH_INFO: in both servers.
	if checked != 16 {
		t.Errorf("checked %d content locations, want 16", checked)
	}
	for _, e := range excluded {
		if e != "^~ /.well-known/acme-challenge/" && !seenExcluded[e] && e != "wp-content/uploads|sites" {
			t.Errorf("excluded location %q not rendered: the test is not looking at the template it should", e)
		}
	}
}

func TestIPAccess_DisabledSiteHasNoCheck(t *testing.T) {
	out, _ := ipAccessVhost(t, "example.com", ipAccessRootDeny, func(vd *vhostData) { vd.IsEnabled = false })
	if ipAccessCheckRE.MatchString(out) {
		t.Error("a disabled site serves only its static page: no check")
	}
}

// F3: stored rules fail closed and never silently open.
func TestIPAccess_UnknownModeIsAllowList(t *testing.T) {
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: "/", Mode: "bogus", IPs: []string{"203.0.113.1"}}}, true)
	if !strings.Contains(pre, "default 1;") || !strings.Contains(pre, "203.0.113.1/32 0;") {
		t.Errorf("an unknown mode must render as an allow list:\n%s", pre)
	}
}

func TestIPAccess_PathWithSpaceRenders(t *testing.T) {
	pre := ipAccessRootPre(t, "/my folder")
	if got := ipAccessMapValue(t, pre, 1, "1:443:/my folder/x"); got != "1" {
		t.Errorf("1:443:/my folder/x = %s, want 1", got)
	}
	if got := ipAccessMapValue(t, pre, 1, "1:443:/my"); got != "0" {
		t.Errorf("1:443:/my = %s, want 0", got)
	}
}

func TestIPAccess_BackslashPathQuotedOnce(t *testing.T) {
	pre := ipAccessRootPre(t, `/a\b`)
	if !strings.Contains(pre, `/a\\\\b" 1;`) {
		t.Errorf("want the key written with four backslashes in:\n%s", pre)
	}
	if got := ipAccessMapValue(t, pre, 1, `1:443:/a\b`); got != "1" {
		t.Errorf("1:443:/a\\b = %s, want 1", got)
	}
}

// F3: a stored rule the agent cannot render exactly is substituted by a rule
// that blocks, never skipped and never an error that leaves the old vhost.
// Base 86c73241f: buildIPAccess returned an error for these rules, and the
// handler returned CodeInvalidArgument naming ip_access.
func TestIPAccess_ControlCharPathBlocksEveryone(t *testing.T) {
	for _, path := range []string{"/a\x01b", "/a\nb", "/a\x7fb"} {
		pre, chk, pchk := buildIPAccess("example.com", []ipAccessRule{{Path: path, Mode: "deny_list", IPs: []string{"203.0.113.1"}}}, true)
		if chk == "" || pchk == "" {
			t.Fatalf("path %q: want a check, got none", path)
		}
		if strings.Contains(pre, "203.0.113.1") || !strings.Contains(pre, "default 1;") {
			t.Errorf("path %q: want an empty allow list:\n%s", path, pre)
		}
		for _, c := range []struct{ key, want string }{
			{"1:443:/anything", "1"},
			{"1:80:/.well-known/acme-challenge/t", "0"},
			{"1:443:/jabali-err-403.html", "0"},
		} {
			if got := ipAccessMapValue(t, pre, 1, c.key); got != c.want {
				t.Errorf("path %q: %s = %s, want %s", path, c.key, got, c.want)
			}
		}
	}
	params := `{"domain":"example.com","username":"u","ip_access":[{"path":"/a\u0001b","mode":"deny_list","ips":["203.0.113.1"]}]}`
	_, err := domainCreateHandler(context.Background(), json.RawMessage(params))
	if err != nil && strings.Contains(err.Error(), "ip_access") {
		t.Fatalf("a stored rule must not fail domain.create: %v", err)
	}
	var ae *agentwire.AgentError
	if errors.As(err, &ae) && strings.Contains(ae.Message, "ip_access") {
		t.Fatalf("a stored rule must not fail domain.create: %q", ae.Message)
	}
}

// Base 0399ff182: every path without a leading "/" was skipped, so a stored
// "=/p", "^~/a" or "~re" stopped applying; "= /p" etc. must stay skipped.
func TestIPAccess_PathWithoutSlashSkipped(t *testing.T) {
	for _, path := range []string{"admin", "= /p", "=p", "^~p", "^~ /p", "@x"} {
		pre, chk, pchk := buildIPAccess("example.com", []ipAccessRule{{Path: path, Mode: "deny_list", IPs: []string{"203.0.113.1"}}}, true)
		if pre != "" || chk != "" || pchk != "" {
			t.Errorf("path %q: want a skipped rule, got pre=%q chk=%q pchk=%q", path, pre, chk, pchk)
		}
	}
}

// Base 0399ff182: "=/p" was skipped (no map at all).
func TestIPAccess_LegacyExactModifier(t *testing.T) {
	pre := ipAccessRootPre(t, "=/p")
	for _, c := range []struct{ key, want string }{
		{"1:443:/p", "1"}, {"1:443:/p/x", "0"}, {"1:443:/px", "0"},
	} {
		if got := ipAccessMapValue(t, pre, 1, c.key); got != c.want {
			t.Errorf("%s = %s, want %s", c.key, got, c.want)
		}
	}
	if !strings.Contains(pre, `\\z" 1;`) {
		t.Errorf("exact key must end in \\z:\n%s", pre)
	}
}

// Base 0399ff182: "^~/a" was skipped.
func TestIPAccess_LegacyPrefixModifier(t *testing.T) {
	pre := ipAccessRootPre(t, "^~/a")
	for _, c := range []struct{ key, want string }{{"1:443:/a/x", "1"}, {"1:443:/b", "0"}} {
		if got := ipAccessMapValue(t, pre, 1, c.key); got != c.want {
			t.Errorf("%s = %s, want %s", c.key, got, c.want)
		}
	}
}

// Base 0399ff182: a regex path was skipped, so the rule stopped applying.
func TestIPAccess_RegexPathAppliesToWholeSite(t *testing.T) {
	for _, path := range []string{`~\.php$`, "~*x", `~ \.php$`} {
		pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: path, Mode: "allow_list", IPs: []string{"198.51.100.7"}}}, true)
		if !strings.Contains(pre, "default 1;") || !strings.Contains(pre, "198.51.100.7/32 0;") {
			t.Errorf("path %q: allow_list geo wrong:\n%s", path, pre)
		}
		for _, c := range []struct{ key, want string }{
			{"1:443:/anything", "1"},
			{"1:80:/.well-known/acme-challenge/t", "0"},
			{"1:443:/jabali-err-403.html", "0"},
		} {
			if got := ipAccessMapValue(t, pre, 1, c.key); got != c.want {
				t.Errorf("path %q: %s = %s, want %s", path, c.key, got, c.want)
			}
		}
		pre, _, _ = buildIPAccess("example.com", []ipAccessRule{{Path: path, Mode: "deny_list", IPs: []string{"203.0.113.1"}}}, true)
		if !strings.Contains(pre, "default 0;") || !strings.Contains(pre, "203.0.113.1/32 1;") {
			t.Errorf("path %q: deny_list geo wrong:\n%s", path, pre)
		}
		if got := ipAccessMapValue(t, pre, 1, "1:443:/anything"); got != "1" {
			t.Errorf("path %q: deny /anything = %s, want 1", path, got)
		}
	}
}

// Base 0399ff182: the rule was skipped, so no empty allow list existed.
func TestIPAccess_RegexDenyListBadAddressBlocksEveryone(t *testing.T) {
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: `~\.php$`, Mode: "deny_list", IPs: []string{"203.0.113.1", "not-an-ip"}}}, true)
	if !strings.Contains(pre, "default 1;") || strings.Contains(pre, "/32 ") || strings.Contains(pre, "not-an-ip") {
		t.Errorf("want an empty allow list:\n%s", pre)
	}
	if got := ipAccessMapValue(t, pre, 1, "1:443:/anything"); got != "1" {
		t.Errorf("/anything = %s, want 1", got)
	}
}

// Base 0399ff182: the modifier path was skipped instead of refused.
func TestIPAccess_ControlCharWithModifierRefuses(t *testing.T) {
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: "=/a\x01", Mode: "deny_list", IPs: []string{"203.0.113.1"}}}, true)
	if !strings.Contains(pre, "default 1;") || strings.Contains(pre, "203.0.113.1") {
		t.Errorf("want an empty allow list:\n%s", pre)
	}
	if got := ipAccessMapValue(t, pre, 1, "1:443:/anything"); got != "1" {
		t.Errorf("/anything = %s, want 1 (whole site blocked)", got)
	}
}

// Base 86c73241f: the render failed with an error.
func TestIPAccess_DenyListBadAddressBlocksEveryoneOnItsPath(t *testing.T) {
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: "/p", Mode: "deny_list", IPs: []string{"203.0.113.1", "not-an-ip"}}}, true)
	if !strings.Contains(pre, "default 1;") || strings.Contains(pre, "default 0;\n    203") || strings.Contains(pre, "203.0.113.1") || strings.Contains(pre, "not-an-ip") {
		t.Errorf("want an empty allow list (default 1, no address lines):\n%s", pre)
	}
	if strings.Contains(pre, "/32 ") {
		t.Errorf("no address lines expected:\n%s", pre)
	}
	for _, c := range []struct{ key, want string }{
		{"1:443:/p/x", "1"},
		{"1:443:/other", "0"},
		{"1:80:/.well-known/acme-challenge/t", "0"},
	} {
		if got := ipAccessMapValue(t, pre, 1, c.key); got != c.want {
			t.Errorf("%s = %s, want %s", c.key, got, c.want)
		}
	}
}

func TestIPAccess_AllowListBadAddressDropped(t *testing.T) {
	pre, _, _ := buildIPAccess("example.com", []ipAccessRule{{Path: "/", Mode: "allow_list", IPs: []string{"203.0.113.1", "not-an-ip"}}}, true)
	if strings.Contains(pre, "not-an-ip") || !strings.Contains(pre, "203.0.113.1/32 0;") {
		t.Errorf("unexpected geo block:\n%s", pre)
	}
}

// Base 86c73241f: buildIPAccess ran for a disabled domain too, so a bad stored
// rule failed the render of a suspended site.
func TestIPAccess_DisabledDomainWithBadRuleRenders(t *testing.T) {
	_, err := domainCreateHandler(context.Background(), json.RawMessage(
		`{"domain":"example.com","username":"u","is_enabled":false,"ip_access":[{"path":"/a\u0001b","mode":"deny_list","ips":["x"]}]}`))
	if err != nil && strings.Contains(err.Error(), "ip_access") {
		t.Fatalf("disabled domain: %v", err)
	}
	out, _ := ipAccessVhost(t, "example.com", `[{"path":"/","mode":"deny_list","ips":["x"]}]`, func(vd *vhostData) {
		vd.IPAccessPreamble, vd.IPAccessCheck, vd.IPAccessPreviewCheck = "", "", ""
		vd.IsEnabled = false
	})
	if strings.Contains(out, "jabali_ipacc") {
		t.Error("a disabled vhost must carry no ip_access text")
	}
}

// ipAccessPreviewBlocks returns the preview server blocks of out (those naming p.example.net).
func ipAccessPreviewBlocks(out string) []string {
	var blocks []string
	for _, b := range strings.Split(out[strings.Index(out, "server {"):], "\nserver {") {
		if strings.Contains(b, "server_name p.example.net;") {
			blocks = append(blocks, b)
		}
	}
	return blocks
}

var ipAccessGeoCheckRE = regexp.MustCompile(`if \(\$jabali_ipacc_[0-9a-f]{12}_\d+\) \{ return 403; \}`)

var ipAccessAnyCheckRE = regexp.MustCompile(`if \(\$(jabali_ipacc_[0-9a-f]{12}_\d+(?:_b|_p)?)\) \{ return 403; \}`)

// requireGeoChecksOnly: the block's only checks are the geo variables, one per
// rule, with no _b or _p variable at all.
func requireGeoChecksOnly(t *testing.T, block string, rules int) {
	t.Helper()
	all := ipAccessAnyCheckRE.FindAllStringSubmatch(block, -1)
	if len(all) != rules {
		t.Fatalf("checks = %d, want %d:\n%s", len(all), rules, block)
	}
	for _, c := range all {
		if strings.HasSuffix(c[1], "_b") || strings.HasSuffix(c[1], "_p") {
			t.Errorf("preview check uses a map variable: %s", c[0])
		}
	}
	if regexp.MustCompile(`jabali_ipacc_\w+_[bp]\b`).MatchString(block) {
		t.Error("a _b or _p variable appears in the preview server")
	}
}

const ipAccessTwoRules = `[{"path":"/","mode":"deny_list","ips":["203.0.113.1"]},{"path":"/admin","mode":"allow_list","ips":["198.51.100.1"]}]`

func ipAccessPreviewVhost(t *testing.T, cert bool) string {
	out, _ := ipAccessVhost(t, "example.com", ipAccessTwoRules, func(vd *vhostData) {
		vd.PreviewHost = "p.example.net"
		vd.PreviewUpstream = "https://127.0.0.1:443"
		if cert {
			vd.PreviewCertPath, vd.PreviewKeyPath = "/etc/ssl/p.pem", "/etc/ssl/p.key"
		}
	})
	return out
}

// Base 86c73241f: the preview checks were path-keyed `_p` map variables.
func TestIPAccess_PreviewNoCertChecksGeoOnEveryURI(t *testing.T) {
	out := ipAccessPreviewVhost(t, false)
	blocks := ipAccessPreviewBlocks(out)
	if len(blocks) != 1 {
		t.Fatalf("want one preview server, got %d", len(blocks))
	}
	requireGeoChecksOnly(t, blocks[0], 2)
}

func TestIPAccess_PreviewWithCertChecksGeoOnEveryURI(t *testing.T) {
	out := ipAccessPreviewVhost(t, true)
	blocks := ipAccessPreviewBlocks(out)
	if len(blocks) != 2 {
		t.Fatalf("want a :80 and a :443 preview server, got %d", len(blocks))
	}
	requireGeoChecksOnly(t, blocks[1], 2)
	// The cert :80 preview server only redirects: no check.
	if strings.Contains(blocks[0], "jabali_ipacc_") {
		t.Errorf("the cert :80 preview server needs no check:\n%s", blocks[0])
	}
}

func TestIPAccess_NoPreviewMapInPreamble(t *testing.T) {
	out := ipAccessPreviewVhost(t, true)
	if regexp.MustCompile(`_p\b`).MatchString(out) {
		t.Error("a _p variable is left in the output")
	}
	if n := len(regexp.MustCompile(`(?m)^map "[^"]*" \$\S+ \{`).FindAllString(out, -1)); n != 2 {
		t.Errorf("maps = %d, want 2 (one _b per rule)", n)
	}
}

// Main output unchanged by r4: the fixture is built from r3's format strings
// (geo + _b map per rule, minus its _p map); the :80/:443 servers carry the
// same _b checks, in order, in their original places.
func TestIPAccess_MainOutputMatchesR3Fixture(t *testing.T) {
	h := ipAccessHash("example.com")
	var want strings.Builder
	for n, r := range []struct{ def, addr, path string }{
		{"0", "203.0.113.1/32 1", `/`},
		{"1", "198.51.100.1/32 0", `/admin`},
	} {
		geo := "jabali_ipacc_" + h + "_" + strconv.Itoa(n+1)
		want.WriteString("geo $" + geo + " {\n    default " + r.def + ";\n    " + r.addr + ";\n}\n")
		want.WriteString("map \"$" + geo + ":$server_port:$uri\" $" + geo + "_b {\n    volatile;\n    default 0;\n")
		want.WriteString("    \"~^1:80:/\\\\.well-known/acme-challenge/\" 0;\n")
		want.WriteString("    \"~^1:\\\\d+:/jabali-err-(?:403|404|500)\\\\.html\\\\z\" 0;\n")
		want.WriteString("    \"~^1:\\\\d+:" + r.path + "\" 1;\n}\n")
	}
	pre, chk, _ := buildIPAccess("example.com", []ipAccessRule{
		{Path: "/", Mode: "deny_list", IPs: []string{"203.0.113.1"}},
		{Path: "/admin", Mode: "allow_list", IPs: []string{"198.51.100.1"}},
	}, true)
	if pre != want.String() {
		t.Errorf("preamble differs from r3:\n%s\nwant:\n%s", pre, want.String())
	}
	wantChk := "    if ($jabali_ipacc_" + h + "_1_b) { return 403; }\n    if ($jabali_ipacc_" + h + "_2_b) { return 403; }\n"
	if chk != wantChk {
		t.Errorf("check differs from r3:\n%s", chk)
	}
}

// r5: the error-page exemption exists only where the vhost renders the pages.
// Base 281205fc5: buildIPAccess took no flag and always emitted the exemption,
// so these fail to compile there; with the old behaviour the root-override
// case would still map /jabali-err-404.html to 0 (and the admin's `location /`
// would serve it).
func TestIPAccess_RootOverriddenHasNoErrorPageExemption(t *testing.T) {
	out, vd := ipAccessVhostDirectives(t, "example.com", ipAccessRootDeny, "location / { proxy_pass http://127.0.0.1:8080; }", nil)
	if !vd.RootOverridden {
		t.Fatal("rule_directives with location / must set RootOverridden")
	}
	if strings.Contains(out, "jabali-err") {
		t.Errorf("no error page is rendered, the map must not mention them:\n%s", out)
	}
	if got := ipAccessMapValue(t, out, 1, "1:443:/jabali-err-404.html"); got != "1" {
		t.Errorf("blocked client on /jabali-err-404.html = %s, want 1", got)
	}
}

func TestIPAccess_DefaultKeepsErrorPageExemption(t *testing.T) {
	out, _ := ipAccessVhost(t, "example.com", ipAccessRootDeny, nil)
	if got := ipAccessMapValue(t, out, 1, "1:443:/jabali-err-404.html"); got != "0" {
		t.Errorf("= %s, want 0", got)
	}
}

// Go's $ without (?m) matches only at end of text, so a map eval cannot tell
// $ from \z. Assert the key text instead: PCRE's $ also matches before a
// trailing newline, \z does not.
func TestIPAccess_ErrorPageKeyEndsWithAbsoluteEnd(t *testing.T) {
	pre := ipAccessRootPre(t, "/")
	if !strings.Contains(pre, `\\.html\\z" 0;`) {
		t.Errorf("error-page key must end in \\z:\n%s", pre)
	}
	if got := ipAccessMapValue(t, pre, 1, "1:443:/jabali-err-404.html\n"); got != "1" {
		t.Errorf("trailing newline = %s, want 1", got)
	}
}

// The handler must compute the flag with ipAccessErrorPages, from the params
// writeVhost receives. The handler cannot run in tests (doc_root), so check the
// source.
func TestIPAccess_HandlerUsesErrorPagesHelper(t *testing.T) {
	src, err := os.ReadFile("domain_create.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "buildIPAccess(p.Domain, p.IPAccess, ipAccessErrorPages(p))") {
		t.Error("domainCreateHandler must pass ipAccessErrorPages(p) to buildIPAccess")
	}
	if !strings.Contains(string(src), "p.RedirectDirectives, p.RuleDirectives, p.CustomDirectives,") {
		t.Error("writeVhost must still receive p.RuleDirectives and p.CustomDirectives unchanged")
	}
}
