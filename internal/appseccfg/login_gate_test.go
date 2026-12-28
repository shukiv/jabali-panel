package appseccfg

import (
	"encoding/json"
	"strings"
	"testing"
)

func gatedExclusion() Exclusion {
	return Exclusion{
		Host: "www.example.co.il", URIPrefix: "/wp-admin/admin-ajax.php", RuleID: "941100",
		Note: "ACF options save", WPLoginOnly: true,
	}
}

// The POST and login cookie checks precede the rest_route guard. Only the
// final link may carry the drop, so every link must match.
func TestRenderExclusions_LoginGateChain(t *testing.T) {
	out := RenderExclusions([]Exclusion{gatedExclusion()}, nil)
	var chain []string
	for _, c := range seclangChains(out) {
		if strings.Contains(strings.Join(c, "\n"), "ctl:ruleRemoveById=941100") {
			chain = c
		}
	}
	want := []string{
		`SecRule REQUEST_HEADERS:Host "@streq www.example.co.il" "id:9597000,phase:1,pass,nolog,chain"`,
		`SecRule REQUEST_HEADERS:X-Jabali-Vhost "@rx ^(?:example\.co\.il|www\.example\.co\.il)$" "t:none,chain"`,
		`SecRule REQUEST_URI "@beginsWith /wp-admin/admin-ajax.php" "t:none,chain"`,
		TraversalGuard + `,chain"`,
		`SecRule REQUEST_METHOD "@streq POST" "t:none,chain"`,
		`SecRule REQUEST_COOKIES_NAMES "@rx ^wordpress_logged_in_" "t:none,chain"`,
		`SecRule &ARGS_GET:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@eq 0" "ctl:ruleRemoveById=941100"`,
	}
	if strings.Join(chain, "\n") != strings.Join(want, "\n") {
		t.Fatalf("gated chain:\n%s\nwant:\n%s", strings.Join(chain, "\n"), strings.Join(want, "\n"))
	}

	// Without the login gate the query guard follows the traversal check.
	plain := gatedExclusion()
	plain.WPLoginOnly = false
	if o := RenderExclusions([]Exclusion{plain}, nil); strings.Contains(o, "REQUEST_COOKIES_NAMES") ||
		!strings.Contains(o, TraversalGuard+`,chain"`+"\n    "+want[len(want)-1]) {
		t.Fatalf("ungated row changed shape:\n%s", o)
	}
}

// The gate is a seclang chain; a rule removed by name renders as YAML with no
// request condition, so a gated name is refused and never rendered ungated.
func TestLoginGate_RuleNameRefused(t *testing.T) {
	e := gatedExclusion()
	e.RuleID = "crowdsecurity/vpatch-CVE-2026-0001"
	if err := ValidateExclusion(e); err == nil {
		t.Fatal("a login-gated AppSec rule name was accepted")
	}
	if got := RuleNameExclusions([]Exclusion{e}); len(got) != 0 {
		t.Fatalf("gated name reached the YAML renderer: %+v", got)
	}
	if out := RenderRuleExclusions([]Exclusion{e}, nil); out != "" {
		t.Fatalf("gated name rendered into the AppSec YAML:\n%s", out)
	}
	out := RenderExclusions([]Exclusion{e}, nil)
	if !strings.Contains(out, "# SKIPPED") {
		t.Fatalf("gated name must be reported as SKIPPED:\n%s", out)
	}
	assertOnlyComments(t, out)
}

// Gated rows ride their own key. An agent built before the gate decodes the
// params into a struct without it, so it sees only the ungated rows and leaves
// the gated rule ON, rather than dropping it for every request on the path.
func TestOperatorApplyParams_GatedRowsInvisibleToOldAgent(t *testing.T) {
	plain := validExclusion()
	raw, err := json.Marshal(NewOperatorApplyParams([]Exclusion{plain, gatedExclusion()}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "wp_login_only") {
		t.Fatalf("the gate flag must not be on the wire (an old agent would drop it): %s", raw)
	}

	var old struct {
		Exclusions []Exclusion `json:"exclusions"`
		HostModes  []HostMode  `json:"host_modes"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	if len(old.Exclusions) != 1 || old.Exclusions[0].RuleID != plain.RuleID {
		t.Fatalf("old agent sees %+v, want only the ungated row", old.Exclusions)
	}

	var p OperatorApplyParams
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if err := p.Check(); err != nil {
		t.Fatal(err)
	}
	all := p.AllExclusions()
	if len(all) != 2 || all[0].WPLoginOnly || !all[1].WPLoginOnly || all[1].RuleID != "941100" {
		t.Fatalf("new agent decoded %+v", all)
	}
	if !strings.Contains(RenderOperatorBeforeFile(all, nil, nil), "REQUEST_COOKIES_NAMES") {
		t.Fatal("new agent rendered the gated row without its gate")
	}
}

func TestNormalizeExclusion_KeepsLoginGate(t *testing.T) {
	if !NormalizeExclusion(gatedExclusion()).WPLoginOnly {
		t.Fatal("normalizing dropped the login gate: the row would be stored ungated")
	}
}

// The gate checks only a cookie's name, so a gated row for an RCE, PHP
// injection, generic injection or SQLi rule warns; XSS and ungated rows don't.
func TestLoginGateWarning(t *testing.T) {
	cases := []struct {
		rule  string
		gated bool
		warn  string // substring of the warning, "" = no warning
	}{
		{"941100", true, ""},
		{"920450", true, ""},
		{"932130", true, "remote command execution"},
		{"933210", true, "PHP injection"},
		{"934100", true, "generic injection"},
		{"942190", true, "SQL injection"},
		{"0942190", true, "rule 942190 is a SQL injection rule"},
		{"942190", false, ""},
		{"crowdsecurity/vpatch-CVE-2025-29927", true, ""},
	}
	for _, c := range cases {
		e := gatedExclusion()
		e.RuleID, e.WPLoginOnly = c.rule, c.gated
		got := LoginGateWarning(e)
		if c.warn == "" && got != "" {
			t.Errorf("%s gated=%v: unexpected warning %q", c.rule, c.gated, got)
		}
		if c.warn != "" && (!strings.Contains(got, c.warn) || !strings.Contains(got, "wordpress_logged_in_")) {
			t.Errorf("%s gated=%v: warning %q, want it to name %q and the cookie", c.rule, c.gated, got, c.warn)
		}
	}
}
