package appseccfg

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// rulesOf returns out from its first rule on: the comment header is not part
// of what the box checked.
func rulesOf(t *testing.T, out string) string {
	t.Helper()
	i := strings.Index(out, "SecRule REQUEST_HEADERS:Host")
	if i < 0 {
		t.Fatalf("no rule rendered:\n%s", out)
	}
	return out[i:]
}

func restRouteRows() []Exclusion {
	row := func(id string) Exclusion {
		return Exclusion{Host: "wp.example.com", URIPrefix: "/", RuleID: id,
			UserAgent: "WPVibe/", ArgName: "rest_route", ArgPrefix: "/wpvibe/v1/"}
	}
	return []Exclusion{row("933160"), row("932130")}
}

// The exact rule text that was loaded and exercised on a live CrowdSec 1.8.3.
// A change to any link must be checked there again.
const restRouteGolden = `SecRule REQUEST_HEADERS:Host "@streq wp.example.com" "id:9597000,phase:2,pass,nolog,chain"
    SecRule REQUEST_HEADERS:X-Jabali-Vhost "@streq wp.example.com" "t:none,chain"
    SecRule REQUEST_URI "@beginsWith /" "t:none,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
    SecRule &REQUEST_HEADERS:User-Agent "@eq 1" "chain"
    SecRule REQUEST_HEADERS:User-Agent "@beginsWith WPVibe/" "t:none,chain"
    SecRule &ARGS_GET:rest_route "@eq 1" "chain"
    SecRule &ARGS_POST:rest_route "@eq 0" "chain"
    SecRule &ARGS_NAMES:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@eq 1" "chain"
    SecRule ARGS_GET:rest_route "@beginsWith /wpvibe/v1/" "t:none,chain"
    SecRule ARGS_GET:rest_route "!@rx (?:^|/)\.\.(?:/|$)" "t:none,t:urlDecodeUni,ctl:ruleRemoveById=932130,ctl:ruleRemoveById=933160"
`

func TestRenderExclusions_ConditionedGolden(t *testing.T) {
	out := RenderExclusions(restRouteRows(), nil)
	if got := rulesOf(t, out); got != restRouteGolden {
		t.Fatalf("conditioned rule differs from the box-verified text:\n got:\n%s\nwant:\n%s", got, restRouteGolden)
	}
	if !strings.Contains(out, conditionedIntroText) {
		t.Errorf("the conditioned intro is missing:\n%s", out)
	}
	if file := RenderOperatorBeforeFile(restRouteRows(), nil, nil); !strings.HasSuffix(file, restRouteGolden) {
		t.Errorf("the operator file does not end with the rule:\n%s", file)
	}
}

// A user agent on a path stays in phase 1, so it can drop a phase-1 CRS rule,
// and its last link carries the drops.
func TestRenderExclusions_UserAgentOnlyGolden(t *testing.T) {
	out := RenderExclusions([]Exclusion{{Host: "a.example.com", URIPrefix: "/wp-json/wpvibe/v1/", RuleID: "913100",
		UserAgent: "WPVibe/1.0", UAMatch: UAMatchExact}}, nil)
	want := `SecRule REQUEST_HEADERS:Host "@streq a.example.com" "id:9597000,phase:1,pass,nolog,chain"
    SecRule REQUEST_HEADERS:X-Jabali-Vhost "@streq a.example.com" "t:none,chain"
    SecRule REQUEST_URI "@beginsWith /wp-json/wpvibe/v1/" "t:none,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
    SecRule &REQUEST_HEADERS:User-Agent "@eq 1" "chain"
    SecRule REQUEST_HEADERS:User-Agent "@streq WPVibe/1.0" "t:none,chain"
    SecRule &ARGS_GET:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@eq 0" "ctl:ruleRemoveById=913100"
SecRule REQUEST_HEADERS:Host "@streq a.example.com" "id:9596000,phase:2,deny,status:403,log,msg:'rest_route parameter in the body on an excluded path',chain"
    SecRule REQUEST_URI "@beginsWith /wp-json/wpvibe/v1/" "t:none,chain"
    SecRule &ARGS_POST:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@gt 0" "t:none"
`
	if got := rulesOf(t, out); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if strings.Count(out, "SecRule &ARGS") != 2 || strings.Contains(out, "SecRule ARGS") {
		t.Errorf("only the two rest_route guards should inspect arguments:\n%s", out)
	}
}

// An expiry alone is one TIME_EPOCH link after the prefix link, in phase 1,
// also on "/" and with the WordPress login gate.
func TestRenderExclusions_ExpiryGolden(t *testing.T) {
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	out := RenderExclusions([]Exclusion{
		{Host: "a.example.com", URIPrefix: "/api/", RuleID: "942100", ExpiresAt: &at},
		{Host: "a.example.com", URIPrefix: "/api/", RuleID: "941100", ExpiresAt: &at},
		{Host: "b.example.com", URIPrefix: "/", RuleID: "941100", WPLoginOnly: true, ExpiresAt: &at},
	}, nil)
	want := `SecRule REQUEST_HEADERS:Host "@streq a.example.com" "id:9597000,phase:1,pass,nolog,chain"
    SecRule REQUEST_HEADERS:X-Jabali-Vhost "@streq a.example.com" "t:none,chain"
    SecRule REQUEST_URI "@beginsWith /api/" "t:none,chain"
    SecRule TIME_EPOCH "@lt 1798761600" "chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
    SecRule &ARGS_GET:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@eq 0" "ctl:ruleRemoveById=941100,ctl:ruleRemoveById=942100"
SecRule REQUEST_HEADERS:Host "@streq a.example.com" "id:9596000,phase:2,deny,status:403,log,msg:'rest_route parameter in the body on an excluded path',chain"
    SecRule REQUEST_URI "@beginsWith /api/" "t:none,chain"
    SecRule &ARGS_POST:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@gt 0" "t:none"
SecRule REQUEST_HEADERS:Host "@streq b.example.com" "id:9597001,phase:1,pass,nolog,chain"
    SecRule REQUEST_HEADERS:X-Jabali-Vhost "@streq b.example.com" "t:none,chain"
    SecRule REQUEST_URI "@beginsWith /" "t:none,chain"
    SecRule TIME_EPOCH "@lt 1798761600" "chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
    SecRule REQUEST_METHOD "@streq POST" "t:none,chain"
    SecRule REQUEST_COOKIES_NAMES "@rx ^wordpress_logged_in_" "t:none,ctl:ruleRemoveById=941100"
`
	if got := rulesOf(t, out); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// Conditioned rules come after the plain ones with the same counter, the plain
// part is byte-identical, rows with the same conditions share a rule, and the
// input order does not matter.
func TestRenderExclusions_ConditionedAfterPlain(t *testing.T) {
	plainOut := RenderExclusions(unchangedGoldenRows(), nil)
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	extra := append(restRouteRows(),
		Exclusion{Host: "wp.example.com", URIPrefix: "/", RuleID: "932130", UserAgent: "Other/", ArgName: "rest_route", ArgPrefix: "/wpvibe/v1/"},
		Exclusion{Host: "wp.example.com", URIPrefix: "/", RuleID: "932130", UserAgent: "WPVibe/", ArgName: "rest_route", ArgPrefix: "/wpvibe/v1/", ExpiresAt: &at},
		Exclusion{Host: "a.example.com", URIPrefix: "/x/", RuleID: "913100", UserAgent: "Probe/1", Note: "monitor"},
	)
	mixed := append(append([]Exclusion{}, extra...), unchangedGoldenRows()...)
	out := RenderExclusions(mixed, nil)
	if !strings.HasPrefix(out, plainOut+conditionedIntroText) {
		t.Fatalf("plain section changed or conditioned rules are not after it:\n%s", out)
	}
	rest := strings.TrimPrefix(out, plainOut+conditionedIntroText)
	for i, wantLine := range []string{
		`"@streq a.example.com" "id:9597004,phase:1,`,
		`"@streq wp.example.com" "id:9597005,phase:2,`,
		`"@streq wp.example.com" "id:9597006,phase:2,`,
		`"@streq wp.example.com" "id:9597007,phase:2,`,
	} {
		if n := strings.Count(rest, wantLine); n != 1 {
			t.Errorf("rule %d: want one %q, got %d:\n%s", i, wantLine, n, rest)
		}
	}
	if n := strings.Count(rest, "SecRule REQUEST_HEADERS:Host"); n != 5 || !strings.Contains(rest, `"@streq a.example.com" "id:9596004,phase:2,deny,`) {
		t.Errorf("want 4 conditioned rules and one companion for the path, got %d:\n%s", n, rest)
	}
	if !strings.Contains(rest, "# monitor\nSecRule REQUEST_HEADERS:Host \"@streq a.example.com\"") {
		t.Errorf("note not printed above its rule:\n%s", rest)
	}
	if n := strings.Count(rest, "ctl:ruleRemoveById=932130,ctl:ruleRemoveById=933160\"\n"); n != 1 {
		t.Errorf("rows with the same conditions must share one rule, got %d:\n%s", n, rest)
	}
	reversed := append([]Exclusion{}, mixed...)
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	if got := RenderExclusions(reversed, nil); got != out {
		t.Errorf("render depends on input order:\n%s\n---\n%s", got, out)
	}
}

// The cap counts plain and conditioned rules together.
func TestRenderExclusions_CapCountsConditioned(t *testing.T) {
	var list []Exclusion
	for i := 0; i < maxOperatorExclusions; i++ {
		list = append(list, Exclusion{Host: "h.example.com", URIPrefix: fmt.Sprintf("/p%d/", i), RuleID: "942100"})
	}
	list = append(list, Exclusion{Host: "h.example.com", URIPrefix: "/p0/", RuleID: "942100", UserAgent: "Probe/1"})
	if RenderOverflow(list) != 1 || FitsRenderCap(list) {
		t.Fatalf("RenderOverflow = %d, want 1", RenderOverflow(list))
	}
	out := RenderExclusions(list, nil)
	if !strings.Contains(out, "# !! 1 further exclusion scope(s) NOT rendered") || strings.Contains(out, "User-Agent") {
		t.Fatal("a conditioned rule past the cap must be reported, not rendered")
	}
}

// A conditioned row that fails validation is skipped with a comment, and one
// that names an AppSec rule is never rendered by name, where it would apply
// without its conditions.
func TestRenderExclusions_InvalidConditionedRowsSkipped(t *testing.T) {
	list := []Exclusion{
		{Host: "a.test", URIPrefix: "/", RuleID: "932130", UserAgent: "WPVibe/"},
		{Host: "a.test", URIPrefix: "/x/", RuleID: "crowdsecurity/vpatch-CVE-2025-29927", UserAgent: "WPVibe/"},
		{Host: "a.test", URIPrefix: "/y/", RuleID: "932130", UserAgent: "x\"\nSecRule REQUEST_URI \"@beginsWith /\" \"id:1,phase:1,pass\""},
	}
	out := RenderOperatorBeforeFile(list, nil, nil)
	if n := strings.Count(out, "# SKIPPED ("); n != 3 {
		t.Fatalf("want 3 SKIPPED lines, got %d:\n%s", n, out)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(line, "#") {
			t.Fatalf("a live line was rendered: %q", line)
		}
	}
	if got := RuleNameExclusions(list); len(got) != 0 {
		t.Fatalf("a conditioned row was handed to the by-name renderer: %+v", got)
	}
	if got := RenderRuleExclusions(list, nil); got != "" {
		t.Fatalf("by-name render: %q", got)
	}
}

func TestNormalizeExclusion_Conditions(t *testing.T) {
	at := time.Date(2027, 1, 1, 2, 0, 0, 999, time.FixedZone("x", 2*3600))
	got := NormalizeExclusion(Exclusion{Host: " A.test ", URIPrefix: " / ", RuleID: "0932130",
		UserAgent: " WPVibe/ ", ArgName: " rest_route ", ArgPrefix: " /wpvibe/v1/ ", ExpiresAt: &at})
	want := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if got.UserAgent != "WPVibe/" || got.UAMatch != UAMatchPrefix || got.ArgName != "rest_route" || got.ArgPrefix != "/wpvibe/v1/" {
		t.Fatalf("conditions not normalized: %+v", got)
	}
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(want) || got.ExpiresAt.Location() != time.UTC || got.ExpiresAt.Nanosecond() != 0 {
		t.Fatalf("expiry not UTC in whole seconds: %v", got.ExpiresAt)
	}
	plain := Exclusion{Host: "a.test", URIPrefix: "/x/", RuleID: "942100", Note: "n", WPLoginOnly: true}
	if got := NormalizeExclusion(plain); !reflect.DeepEqual(got, plain) {
		t.Fatalf("a plain row changed: %+v", got)
	}
}

func TestValidateExclusion_Conditions(t *testing.T) {
	base := Exclusion{Host: "a.test", URIPrefix: "/api/", RuleID: "932130"}
	with := func(f func(*Exclusion)) Exclusion { e := base; f(&e); return e }
	at := func(y int) *time.Time { t := time.Date(y, 6, 1, 0, 0, 0, 0, time.UTC); return &t }
	for _, tc := range []struct {
		name string
		e    Exclusion
		want string // "" = accepted
	}{
		{"ua prefix on a path", with(func(e *Exclusion) { e.UserAgent = "WPVibe/" }), ""},
		{"ua exact", with(func(e *Exclusion) { e.UserAgent = "Mozilla/5.0 (X11; Linux)"; e.UAMatch = "exact" }), ""},
		{"ua of 3 bytes", with(func(e *Exclusion) { e.UserAgent = "abc" }), ""},
		{"ua of 128 bytes", with(func(e *Exclusion) { e.UserAgent = strings.Repeat("a", 128) }), ""},
		{"arg only", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "page_id", "12" }), ""},
		{"arg only on /", with(func(e *Exclusion) { e.URIPrefix, e.ArgName, e.ArgPrefix = "/", "rest_route", "/wpvibe/v1/" }), ""},
		{"ua and arg on /", with(func(e *Exclusion) {
			e.URIPrefix, e.UserAgent, e.ArgName, e.ArgPrefix = "/", "WPVibe/", "rest_route", "/wpvibe/v1/"
		}), ""},
		{"dots inside a name are not a segment", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "file", "/a..b/" }), ""},
		{"arg name of 64", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = strings.Repeat("a", 64), "x" }), ""},
		{"arg prefix of 256", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", strings.Repeat("a", 256) }), ""},
		{"expiry only on /", with(func(e *Exclusion) { e.URIPrefix, e.ExpiresAt = "/", at(2027) }), ""},
		{"expiry in the past", with(func(e *Exclusion) { e.ExpiresAt = at(2021) }), ""},
		{"expiry with the login gate", with(func(e *Exclusion) { e.WPLoginOnly, e.ExpiresAt = true, at(2027) }), ""},

		{"rule name with ua", with(func(e *Exclusion) { e.RuleID, e.UserAgent = "crowdsecurity/vpatch-CVE-2025-29927", "WPVibe/" }),
			"user agent and argument conditions apply to CRS rule ids only"},
		{"rule name with expiry", with(func(e *Exclusion) { e.RuleID, e.ExpiresAt = "crowdsecurity/vpatch-CVE-2025-29927", at(2027) }),
			"an expiry applies to CRS rule ids only"},
		{"login gate with ua", with(func(e *Exclusion) { e.WPLoginOnly, e.UserAgent = true, "WPVibe/" }),
			"wp-login-only cannot be combined with a user agent or argument condition"},
		{"login gate with arg", with(func(e *Exclusion) { e.WPLoginOnly, e.ArgName, e.ArgPrefix = true, "a", "b" }),
			"wp-login-only cannot be combined with a user agent or argument condition"},
		{"ua too short", with(func(e *Exclusion) { e.UserAgent = "ab" }), "3 to 128"},
		{"ua too long", with(func(e *Exclusion) { e.UserAgent = strings.Repeat("a", 129) }), "3 to 128"},
		{"ua with a quote", with(func(e *Exclusion) { e.UserAgent = `WP"Vibe` }), "printable ASCII"},
		{"ua with a backslash", with(func(e *Exclusion) { e.UserAgent = `WP\Vibe` }), "printable ASCII"},
		{"ua with a macro", with(func(e *Exclusion) { e.UserAgent = "WP%{tx.0}" }), "printable ASCII"},
		{"ua with a line break", with(func(e *Exclusion) { e.UserAgent = "WP\nVibe" }), "printable ASCII"},
		{"ua with a tab", with(func(e *Exclusion) { e.UserAgent = "WP\tVibe" }), "printable ASCII"},
		{"ua not ASCII", with(func(e *Exclusion) { e.UserAgent = "WPVibé" }), "printable ASCII"},
		{"ua match unknown", with(func(e *Exclusion) { e.UserAgent, e.UAMatch = "WPVibe/", "regex" }), "must be prefix or exact"},
		{"ua match without ua", with(func(e *Exclusion) { e.UAMatch = "exact" }), "without a user agent"},
		{"arg without prefix", with(func(e *Exclusion) { e.ArgName = "rest_route" }), "go together"},
		{"prefix without arg", with(func(e *Exclusion) { e.ArgPrefix = "/x/" }), "go together"},
		{"arg upper case", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "Rest_route", "/x/" }), "argument name"},
		{"arg double underscore", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "rest__route", "/x/" }), "argument name"},
		{"arg leading underscore", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "_route", "/x/" }), "argument name"},
		{"arg with a bracket", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a[b]", "/x/" }), "argument name"},
		{"arg with a pipe", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a|b", "/x/" }), "argument name"},
		{"arg with a line break", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a\nb", "/x/" }), "argument name"},
		{"arg of 65", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = strings.Repeat("a", 65), "x" }), "argument name"},
		{"prefix of 257", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", strings.Repeat("a", 257) }), "too long"},
		{"prefix with a space", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", "/x y/" }), "printable ASCII"},
		{"prefix with a quote", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", `/x"/` }), "printable ASCII"},
		{"prefix with a backslash", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", `/x\/` }), "printable ASCII"},
		{"prefix with a macro", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", "/%{tx.0}/" }), "printable ASCII"},
		{"prefix not ASCII", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", "/é/" }), "printable ASCII"},
		{"prefix with a dot-dot segment", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", "/x/../y/" }), `".." path segment`},
		{"prefix that is a dot-dot segment", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", ".." }), `".." path segment`},
		{"prefix ending in a dot-dot segment", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "a", "/x/.." }), `".." path segment`},
		{"rest_route prefix without a slash", with(func(e *Exclusion) { e.ArgName, e.ArgPrefix = "rest_route", "wpvibe/v1/" }), "must start with /"},
		{"ua alone on /", with(func(e *Exclusion) { e.URIPrefix, e.UserAgent = "/", "WPVibe/" }),
			"a user agent is chosen by the client; with uri-prefix / also give --arg and --arg-prefix"},
		{"ua and expiry on /", with(func(e *Exclusion) { e.URIPrefix, e.UserAgent, e.ExpiresAt = "/", "WPVibe/", at(2027) }),
			"a user agent is chosen by the client; with uri-prefix / also give --arg and --arg-prefix"},
		{"expiry before 2020", with(func(e *Exclusion) { e.ExpiresAt = at(2019) }), "outside 2020-01-01 to 2100-01-01"},
		{"expiry zero time", with(func(e *Exclusion) { e.ExpiresAt = &time.Time{} }), "outside 2020-01-01 to 2100-01-01"},
		{"expiry after 2100", with(func(e *Exclusion) { e.ExpiresAt = at(2100) }), "outside 2020-01-01 to 2100-01-01"},
	} {
		err := ValidateExclusion(tc.e)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", tc.name, err)
		case tc.want != "" && err == nil:
			t.Errorf("%s: accepted", tc.name)
		case tc.want != "" && !strings.Contains(err.Error(), tc.want):
			t.Errorf("%s: error %q does not contain %q", tc.name, err, tc.want)
		}
		if err != nil && hasLineBreakOrControl(err.Error()) {
			t.Errorf("%s: error holds a raw control character, which would break a SKIPPED comment: %q", tc.name, err)
		}
	}
}

// The &ARGS_NAMES selector must count every spelling PHP reads as the same
// name, and nothing else. Go's regexp is RE2, as in Coraza.
func TestRenderExclusions_ArgNameLookalikes(t *testing.T) {
	out := RenderExclusions(restRouteRows(), nil)
	m := regexp.MustCompile(`(?m)^    SecRule (&ARGS_NAMES:/(.*)/) "@eq 1" "chain"$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no &ARGS_NAMES link:\n%s", out)
	}
	if strings.ContainsAny(m[1], " |") {
		t.Fatalf("selector %q holds a space or a pipe: seclang would split it", m[1])
	}
	re, err := regexp.Compile(m[2])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rest_route", " rest_route", "\trest_route", "rest.route", "rest route",
		"rest[route", "rest_route[]", "rest_route[a]", "rest_route\x00x"} {
		if !re.MatchString(name) {
			t.Errorf("lookalike %q is not counted", name)
		}
	}
	for _, name := range []string{"rest_routes", "xrest_route", "rest__route", "restroute", "json.rest_route", "rest_route_x"} {
		if re.MatchString(name) {
			t.Errorf("%q is another argument and must not be counted", name)
		}
	}
}

// oldAgentParams is what an agent from before the conditions decodes.
type oldAgentParams struct {
	Exclusions           []Exclusion `json:"exclusions"`
	HostModes            []HostMode  `json:"host_modes"`
	LoginGatedExclusions []Exclusion `json:"login_gated_exclusions"`
}

// An older agent would render a conditioned row without its conditions, so it
// must never find one under the keys it reads.
func TestOperatorApplyParams_ConditionedRowsHiddenFromOldAgent(t *testing.T) {
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	plain := Exclusion{Host: "plain.test", URIPrefix: "/api/", RuleID: "920450", Note: "n"}
	gated := Exclusion{Host: "gated.test", URIPrefix: "/wp-admin/", RuleID: "941100", WPLoginOnly: true}
	list := append(restRouteRows(), plain, gated,
		Exclusion{Host: "ua.test", URIPrefix: "/x/", RuleID: "913100", UserAgent: "Probe/1", UAMatch: UAMatchExact, Note: "m"},
		Exclusion{Host: "expiry.test", URIPrefix: "/", RuleID: "942100", ExpiresAt: &at},
		Exclusion{Host: "gatedexpiry.test", URIPrefix: "/wp-admin/", RuleID: "941100", WPLoginOnly: true, ExpiresAt: &at},
		Exclusion{Host: "stray.test", URIPrefix: "/x/", RuleID: "913100", UAMatch: UAMatchExact},
	)
	p := NewOperatorApplyParams(list, nil)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var old oldAgentParams
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	if len(old.Exclusions) != 1 || old.Exclusions[0] != plain {
		t.Errorf("exclusions must hold only the plain row, got %+v", old.Exclusions)
	}
	if len(old.LoginGatedExclusions) != 1 || old.LoginGatedExclusions[0].Host != "gated.test" {
		t.Errorf("login_gated_exclusions must hold only the plain gated row, got %+v", old.LoginGatedExclusions)
	}
	if len(p.ConditionedExclusions) != 6 {
		t.Errorf("want 6 conditioned rows, got %d", len(p.ConditionedExclusions))
	}

	// The new agent gets every row back, with flags and conditions.
	var back OperatorApplyParams
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	got, want := sortedConditioned(back.AllExclusions()), sortedConditioned(list)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip lost data:\n got %+v\nwant %+v", got, want)
	}
	if RenderOperatorBeforeFile(back.AllExclusions(), nil, nil) != RenderOperatorBeforeFile(list, nil, nil) {
		t.Fatal("the agent would render a different file than the panel")
	}
}

func TestOperatorApplyParams_ConditionedWireKeys(t *testing.T) {
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	e := restRouteRows()[0]
	e.ExpiresAt = &at
	raw, err := json.Marshal(NewOperatorApplyParams([]Exclusion{e}, nil))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"exclusions":[],"host_modes":[],"conditioned_exclusions":[{"host":"wp.example.com","uri_prefix":"/",` +
		`"rule_id":"933160","note":"","user_agent":"WPVibe/","arg_name":"rest_route","arg_prefix":"/wpvibe/v1/",` +
		`"expires_at":"2027-01-01T00:00:00Z"}]}`
	if string(raw) != want {
		t.Fatalf("wire shape changed:\n got %s\nwant %s", raw, want)
	}
}

func TestOperatorApplyParams_CheckCountsConditioned(t *testing.T) {
	list := make([]Exclusion, MaxOperatorApplyRows, MaxOperatorApplyRows+1)
	if err := NewOperatorApplyParams(append(list, Exclusion{UserAgent: "Probe/1"}), nil).Check(); err == nil {
		t.Error("conditioned rows are not counted against the limit")
	}
}

func TestActiveExclusions(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	past, exact, future := now.Add(-time.Second), now, now.Add(time.Second)
	list := []Exclusion{
		{Host: "never.test"},
		{Host: "past.test", ExpiresAt: &past},
		{Host: "now.test", ExpiresAt: &exact},
		{Host: "future.test", ExpiresAt: &future},
	}
	var hosts []string
	for _, e := range ActiveExclusions(list, now) {
		hosts = append(hosts, e.Host)
	}
	if want := []string{"never.test", "future.test"}; !reflect.DeepEqual(hosts, want) {
		t.Fatalf("active = %v, want %v", hosts, want)
	}
	if len(list) != 4 {
		t.Fatal("the input list was changed")
	}
}
