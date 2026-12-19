package appseccfg

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// CRSPluginBefore must stay SURGICAL: every rule drop is scoped to a narrow
// path. A broadening to a path-allow would silently open a WAF hole.
func TestCRSPluginBefore_Surgical(t *testing.T) {
	body := CRSPluginBefore()

	mustContain := []string{
		// WooCommerce checkout: order-attribution field name contains
		// "user_agent" (a php-config-directives.data entry) — 933120 FP on
		// every checkout. Target-scoped drop on wc-ajax endpoints only.
		`SecRule REQUEST_URI "@contains wc-ajax="`,
		`id:9599300`,
		// These target-scoped drops were removed after the August 2026 test found
		// them ineffective on the then-tested CrowdSec version. The reason the
		// August result differed from 1.8.2/1.8.3 is unknown.
		`ctl:ruleRemoveById=933120`,
		// DokuWiki sprintdoc icons (GH #1641): svg.php?svg=format-list-* matches
		// the "Format-List" cmdlet in windows-powershell-commands.data → 932120
		// RCE FP. Built-in default (Jabali installs DokuWiki); optional leading
		// segment covers root + the default /wiki/ subdir install.
		`SecRule REQUEST_URI "@rx ^(/[^/?]+)?/lib/tpl/sprintdoc/svg\.php"`,
		`id:9599310`,
		`ctl:ruleRemoveById=932120`,
		// text/plain must be an allowed request content type (sendBeacon
		// default; jQuery contentType habit) — pre-seeded WITH the full CRS
		// default list, not as a lone value, or 901162 skips its defaults and
		// every normal form post gets blocked instead.
		`id:9599001`,
		`|application/x-www-form-urlencoded| |multipart/form-data| |multipart/related| |text/xml| |application/xml| |application/soap+xml| |application/json| |application/cloudevents+json| |application/cloudevents-batch+json| |text/plain|`,
	}
	for _, sub := range mustContain {
		if !strings.Contains(body, sub) {
			t.Errorf("CRSPluginBefore missing %q", sub)
		}
	}

	// Must NOT broaden: no path-allow / blanket allow.
	mustNotContain := []string{
		"SetRemediation", // path-allow / blanket allow
		"CancelEvent",
	}
	for _, sub := range mustNotContain {
		if strings.Contains(body, sub) {
			t.Errorf("CRSPluginBefore must not contain %q (too broad)", sub)
		}
	}

	// GH #404 (revised): ruleRemoveById IS allowed, but ONLY for the three
	// builder false-positive rules and ONLY on a SecRule that is path-scoped
	// by REQUEST_URI. A bare/global ruleRemoveById, or one targeting any
	// other rule ID, is a WAF hole.
	// GH #404 allowed three builder rules. JAB-227 adds two more, because the
	// target-scoped construct that used to express these narrowly turned out to
	// be a silent no-op — see CRSPluginBefore's header. Anything outside the
	// original trio must be CONTAINED by a tight URI match.
	allowedDrops := map[string]bool{
		"911100": true, "942550": true, "932370": true,
		"933120": true, // WooCommerce checkout FP
		"932120": true, // DokuWiki sprintdoc svg.php icons (GH #1641): Windows-PowerShell RCE FP on a Linux static-icon path
	}
	// Rules whose ctl sits on a chain's second line are URI-scoped by the
	// chain's FIRST line; track that so the scoping check below stays honest.
	chained := map[int]bool{}
	{
		lines := strings.Split(body, "\n")
		for i, l := range lines {
			if strings.HasPrefix(strings.TrimSpace(l), "SecRule REQUEST_URI") && strings.Contains(l, ",chain") {
				if i+1 < len(lines) {
					chained[i+1] = true
				}
			}
		}
	}
	for i, line := range strings.Split(body, "\n") {
		if !strings.Contains(line, "ruleRemoveById=") {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(line), "SecRule REQUEST_URI") && !chained[i] {
			t.Errorf("ruleRemoveById on a rule scoped by neither REQUEST_URI nor a URI-scoped chain: %q", line)
		}
		// Every ruleRemoveById=<id> on the line must be an allowed builder rule.
		for _, tok := range strings.Split(line, "ctl:ruleRemoveById=") {
			id := ""
			for _, c := range tok {
				if c >= '0' && c <= '9' {
					id += string(c)
				} else {
					break
				}
			}
			if id != "" && !allowedDrops[id] {
				t.Errorf("ruleRemoveById drops non-builder rule %q (WAF hole): %q", id, line)
			}
		}
	}

	// id stays in the reserved jabali CRS-plugin range 9,599,000–9,599,999.
	if !strings.Contains(body, "id:95990") && !strings.Contains(body, "id:95991") &&
		!strings.Contains(body, "id:95992") && !strings.Contains(body, "id:9599") {
		t.Error("CRSPluginBefore id outside reserved 9,599,000–9,599,999 range")
	}
}

func TestCRSPluginBefore_FieldScopedDrops(t *testing.T) {
	if err := validateFieldScopedDrops(CRSPluginBefore()); err != nil {
		t.Fatal(err)
	}
}

func TestCRSPluginBefore_FieldScopedDropMutationsFailGuard(t *testing.T) {
	body := CRSPluginBefore()
	mutations := []struct {
		name string
		from string
		to   string
	}{
		{"drop exact action count", `SecRule &ARGS:action "@eq 1" "chain"`, `SecRule &ARGS:action "@eq 0" "chain"`},
		{"use combined action instead of POST", `SecRule ARGS_POST:action "@streq elementor_ajax" "chain"`, `SecRule ARGS:action "@streq elementor_ajax" "chain"`},
		{"drop GET actions guard", "    SecRule &ARGS_GET:actions \"@eq 0\" \"chain\"\n", ""},
		{"drop traversal guard", "SecRule REQUEST_URI \"@rx ^(?:/[^/?#]+)*/wp-admin/admin-ajax\\.php(?:[?#]|$)\" \"id:9599400,phase:2,pass,nolog,chain\"\n    SecRule REQUEST_URI \"!@rx (?:^|/)\\.\\.(?:[/;?#]|$)\" \"t:none,t:urlDecodeUni,t:urlDecodeUni,chain\"\n", "SecRule REQUEST_URI \"@rx ^(?:/[^/?#]+)*/wp-admin/admin-ajax\\.php(?:[?#]|$)\" \"id:9599400,phase:2,pass,nolog,chain\"\n"},
		{"add unapproved SQLi rule", `ctl:ruleRemoveTargetById=942170;ARGS:actions`, `ctl:ruleRemoveTargetById=942100;ARGS:actions`},
		{"add ID outside constants", `ctl:ruleRemoveTargetById=942170;ARGS:actions`, `ctl:ruleRemoveTargetById=942171;ARGS:actions`},
		{"bare ARGS target", `ctl:ruleRemoveTargetById=942170;ARGS:actions`, `ctl:ruleRemoveTargetById=942170;ARGS`},
		{"tag drop", `ctl:ruleRemoveTargetById=942170;ARGS:actions`, `ctl:ruleRemoveTargetByTag=attack-sqli;ARGS:actions`},
		{"whole-request drop", `ctl:ruleRemoveTargetById=942170;ARGS:actions`, `ctl:ruleRemoveById=942170`},
		{"Google whole-request drop", `ctl:ruleRemoveTargetById=930120;ARGS:scope`, `ctl:ruleRemoveById=930120`},
		{"Google bare ARGS target", `ctl:ruleRemoveTargetById=930120;ARGS:scope`, `ctl:ruleRemoveTargetById=930120;ARGS`},
		{"Google drop exactly-one chain", `SecRule &ARGS:scope "@eq 1" "id:9599410,phase:2,pass,nolog,chain"`, `SecRule &ARGS:scope "@eq 1" "id:9599410,phase:2,pass,nolog"`},
		{"Google missing start anchor", googleOAuthScopeRx, strings.TrimPrefix(googleOAuthScopeRx, "^")},
		{"Google missing end anchor", googleOAuthScopeRx, strings.TrimSuffix(googleOAuthScopeRx, "$")},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			if !strings.Contains(body, mutation.from) {
				t.Fatalf("mutation source not found: %q", mutation.from)
			}
			mutated := strings.Replace(body, mutation.from, mutation.to, 1)
			if err := validateFieldScopedDrops(mutated); err == nil {
				t.Fatal("guard accepted mutation")
			}
		})
	}
}

func validateFieldScopedDrops(body string) error {
	fields := strings.Fields(elementorSaveFieldIDs + " " + elementorSaveSQLiIDs)
	controls := make([]string, 0, len(fields))
	for _, id := range fields {
		controls = append(controls, "ctl:ruleRemoveTargetById="+id+";ARGS:actions")
	}
	elementorChain := strings.Join([]string{
		`SecRule REQUEST_URI "@rx ^(?:/[^/?#]+)*/wp-admin/admin-ajax\.php(?:[?#]|$)" "id:9599400,phase:2,pass,nolog,chain"`,
		`    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"`,
		`    SecRule &ARGS:action "@eq 1" "chain"`,
		`    SecRule &ARGS_NAMES:/^action\[/ "@eq 0" "chain"`,
		`    SecRule ARGS_POST:action "@streq elementor_ajax" "chain"`,
		`    SecRule &ARGS_GET:actions "@eq 0" "chain"`,
		`    SecRule ARGS_POST:actions "@contains \"save_builder\"" "` + strings.Join(controls, ",") + `"`,
	}, "\n")
	termChain := strings.Join([]string{
		`SecRule REQUEST_URI "@rx ^(?:/[^/?#]+)*/wp-admin/edit-tags\.php(?:[?#]|$)" "id:9599401,phase:2,pass,nolog,chain"`,
		`    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"`,
		`    SecRule &ARGS:action "@eq 1" "chain"`,
		`    SecRule &ARGS_NAMES:/^action\[/ "@eq 0" "chain"`,
		`    SecRule ARGS_POST:action "@streq editedtag" "chain"`,
		`    SecRule &ARGS_GET:description "@eq 0" "chain"`,
		`    SecRule ARGS_POST:description "@rx .+" "ctl:ruleRemoveTargetById=941310;ARGS:description"`,
	}, "\n")
	googleChain := strings.Join([]string{
		`SecRule &ARGS:scope "@eq 1" "id:9599410,phase:2,pass,nolog,chain"`,
		`    SecRule ARGS:scope "@rx ` + googleOAuthScopeRx + `" "t:none,t:utf8toUnicode,t:urlDecodeUni,t:normalizePathWin,ctl:ruleRemoveTargetById=930120;ARGS:scope"`,
	}, "\n")
	if got := chainForID(body, "9599400"); got != elementorChain {
		return fmt.Errorf("Elementor chain differs from approved shape: %q", got)
	}
	if got := chainForID(body, "9599401"); got != termChain {
		return fmt.Errorf("term-edit chain differs from approved shape: %q", got)
	}
	if got := chainForID(body, "9599410"); got != googleChain {
		return fmt.Errorf("Google scope chain differs from approved shape: %q", got)
	}
	if got, want := strings.Count(body, "ctl:ruleRemoveTargetById="), len(fields)+2; got != want {
		return fmt.Errorf("found %d target removals, want exactly %d", got, want)
	}
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "SecRule") && !strings.HasPrefix(trimmed, "SecAction") {
			continue
		}
		for _, banned := range []string{"ctl:ruleRemoveTargetByTag", "SecRuleUpdateTargetById", "SecRuleUpdateTargetByTag"} {
			if strings.Contains(line, banned) {
				return fmt.Errorf("banned removal construct %s in %q", banned, line)
			}
		}
		if strings.Contains(line, "ctl:ruleRemoveTargetById") &&
			(!strings.Contains(line, ";ARGS:") || strings.Contains(line, ";ARGS,") || strings.Contains(line, ";ARGS_POST") || strings.Contains(line, ";ARGS:/")) {
			return fmt.Errorf("target removal must use literal ;ARGS:<field> key: %q", line)
		}
	}
	return nil
}

func TestCRSPluginBefore_GoogleScopeRenderedRule(t *testing.T) {
	body := CRSPluginBefore()
	for _, exact := range []string{
		`SecRule &ARGS:scope "@eq 1" "id:9599410,phase:2,pass,nolog,chain"`,
		`SecRule ARGS:scope "@rx ` + googleOAuthScopeRx + `" "t:none,t:utf8toUnicode,t:urlDecodeUni,t:normalizePathWin,ctl:ruleRemoveTargetById=930120;ARGS:scope"`,
		`ctl:ruleRemoveTargetById=930120;ARGS:scope`,
	} {
		if !strings.Contains(body, exact) {
			t.Errorf("rendered CRS plugin missing exact Google scope rule text %q", exact)
		}
	}
	for _, banned := range []string{"ruleRemoveById=930120", "ruleRemoveTargetByTag", "930120;ARGS\""} {
		if strings.Contains(body, banned) {
			t.Errorf("rendered CRS plugin contains banned Google scope construct %q", banned)
		}
	}
}

func TestGoogleOAuthScopeRx(t *testing.T) {
	rx := regexp.MustCompile(googleOAuthScopeRx)
	cases := []struct {
		name  string
		value string
		match bool
	}{
		{"raw callback scopes", "email profile https://www.googleapis.com/auth/userinfo.email openid https://www.googleapis.com/auth/userinfo.profile", true},
		{"normalized callback scopes", "email profile https:/www.googleapis.com/auth/userinfo.email openid https:/www.googleapis.com/auth/userinfo.profile", true},
		{"basic scopes", "openid email profile", true},
		{"raw profile scope", "https://www.googleapis.com/auth/userinfo.profile", true},
		{"normalized profile scope", "https:/www.googleapis.com/auth/userinfo.profile", true},
		{"email scope", "email", true},
		{"traversal", "../../etc/passwd", false},
		{"scope and traversal", "https://www.googleapis.com/auth/userinfo.profile ../../.profile", false},
		{"newline payload", "profile\n/etc/passwd", false},
		{"extra path", "profile /etc/passwd", false},
		{"drive scope", "https://www.googleapis.com/auth/drive", false},
		{"evil host", "https://evil.example/auth/userinfo.profile", false},
		{"suffix", "https://www.googleapis.com/auth/userinfo.profileX", false},
		{"unescaped dot host", "https://wwwXgoogleapis.com/auth/userinfo.profile", false},
		{"double separator", "email  profile", false},
		{"empty", "", false},
		{"leading space", " email", false},
		{"trailing space", "email ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, value := range []struct {
				name string
				text string
			}{{"raw", tc.value}, {"normalized", normalizePathForTest(tc.value)}} {
				if got := rx.MatchString(value.text); got != tc.match {
					t.Errorf("%s value %q match=%t, want %t", value.name, value.text, got, tc.match)
				}
			}
		})
	}
}

var (
	duplicateSlashesRx = regexp.MustCompile(`//+`)
	dotSegmentRx       = regexp.MustCompile(`(?:^|/)\.(?:/|$)`)
	parentSegmentRx    = regexp.MustCompile(`(?:^|/)[^/]+/\.\.(?:/|$)`)
)

func normalizePathForTest(value string) string {
	value = duplicateSlashesRx.ReplaceAllString(value, "/")
	for {
		next := dotSegmentRx.ReplaceAllString(value, "/")
		if next == value {
			break
		}
		value = next
	}
	for {
		next := parentSegmentRx.ReplaceAllString(value, "/")
		if next == value {
			break
		}
		value = next
	}
	return value
}

func chainForID(body, id string) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "SecRule ") || !strings.Contains(line, "id:"+id+",") {
			continue
		}
		chain := []string{line}
		for j := i + 1; j < len(lines) && strings.HasPrefix(lines[j], "    SecRule "); j++ {
			chain = append(chain, lines[j])
		}
		return strings.Join(chain, "\n")
	}
	return ""
}

// A built-in applies to every site on every server. Whether a site's editors
// need a rule off is a per-site call (an operator exclusion, optionally
// --wp-login-only), so no built-in depends on a request cookie, and the two
// WordPress admin drops that did (9599100, 9599230) stay gone.
func TestCRSPluginBefore_NoCookieScopedBuiltins(t *testing.T) {
	body := CRSPluginBefore()
	for _, s := range []string{"REQUEST_COOKIES", "id:9599100", "id:9599230", "ctl:ruleRemoveById=942100"} {
		if strings.Contains(body, s) {
			t.Errorf("built-in before-plugin contains %q", s)
		}
	}
}
