package appseccfg

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

const restRouteGuardTail = `    SecRule &ARGS_GET:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@eq 0" "ctl:ruleRemoveById=942100"
SecRule REQUEST_HEADERS:Host "@streq example.com" "id:9596000,phase:2,deny,status:403,log,msg:'rest_route parameter in the body on an excluded path',chain"
    SecRule REQUEST_URI "@beginsWith /wp-json/x/" "t:none,chain"
    SecRule &ARGS_POST:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@gt 0" "t:none"
`

// A root exclusion keeps its original text and consumes an ID even though
// only the narrower path needs a companion.
func TestRenderExclusions_RestRouteGuardPlainAndRoot(t *testing.T) {
	out := RenderExclusions([]Exclusion{
		{Host: "example.com", URIPrefix: "/", RuleID: "941100"},
		{Host: "example.com", URIPrefix: "/wp-json/x/", RuleID: "942100"},
	}, nil)
	want := `SecRule REQUEST_HEADERS:Host "@streq example.com" "id:9597000,phase:1,pass,nolog,chain"
    SecRule REQUEST_HEADERS:X-Jabali-Vhost "@streq example.com" "t:none,chain"
    SecRule REQUEST_URI "@beginsWith /" "t:none,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,ctl:ruleRemoveById=941100"
SecRule REQUEST_HEADERS:Host "@streq example.com" "id:9597001,phase:1,pass,nolog,chain"
    SecRule REQUEST_HEADERS:X-Jabali-Vhost "@streq example.com" "t:none,chain"
    SecRule REQUEST_URI "@beginsWith /wp-json/x/" "t:none,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
` + strings.Replace(restRouteGuardTail, "id:9596000", "id:9596001", 1)
	if got := rulesOf(t, out); got != want {
		t.Fatalf("wrong root or path exclusion with companion:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderExclusions_RestRouteGuardByArgument(t *testing.T) {
	out := RenderExclusions([]Exclusion{
		{Host: "example.com", URIPrefix: "/", RuleID: "942100", ArgName: "rest_route", ArgPrefix: "/x/"},
		{Host: "example.com", URIPrefix: "/wp-json/x/", RuleID: "942100", ArgName: "rest_route", ArgPrefix: "/x/"},
		{Host: "example.com", URIPrefix: "/wp-json/x/", RuleID: "942100", ArgName: "action", ArgPrefix: "save"},
	}, nil)
	for _, id := range []string{"9597000", "9597002"} {
		rule := chainForID(out, id)
		if !strings.Contains(rule, `SecRule &ARGS_GET:rest_route "@eq 1"`) ||
			!strings.HasSuffix(rule, `SecRule ARGS_GET:rest_route "!@rx (?:^|/)\.\.(?:/|$)" "t:none,t:urlDecodeUni,ctl:ruleRemoveById=942100"`) ||
			strings.Contains(rule, `&ARGS_GET:/^`) {
			t.Errorf("unexpected guard on explicit rest_route condition:\n%s", rule)
		}
	}
	if strings.Count(out, ",phase:2,deny,") != 1 || !strings.Contains(out, "id:9597001,phase:2,pass") ||
		!strings.Contains(out, `SecRule ARGS_GET:action "!@rx (?:^|/)\.\.(?:/|$)" "t:none,t:urlDecodeUni,chain"`+"\n"+
			strings.Replace(restRouteGuardTail, "id:9596000", "id:9596001", 1)) {
		t.Errorf("other argument must keep phase 2 and end with the guard:\n%s", out)
	}
}

func TestRenderExclusions_RestRouteGuardAfterConditions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ua    string
		login bool
		links string
	}{
		{"user agent", "Agent/", false, `    SecRule &REQUEST_HEADERS:User-Agent "@eq 1" "chain"
    SecRule REQUEST_HEADERS:User-Agent "@beginsWith Agent/" "t:none,chain"
`},
		{"login cookie", "", true, `    SecRule REQUEST_METHOD "@streq POST" "t:none,chain"
    SecRule REQUEST_COOKIES_NAMES "@rx ^wordpress_logged_in_" "t:none,chain"
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := RenderExclusions([]Exclusion{{Host: "example.com", URIPrefix: "/wp-json/x/", RuleID: "942100", UserAgent: tc.ua, WPLoginOnly: tc.login}}, nil)
			want := `SecRule REQUEST_HEADERS:Host "@streq example.com" "id:9597000,phase:1,pass,nolog,chain"
    SecRule REQUEST_HEADERS:X-Jabali-Vhost "@streq example.com" "t:none,chain"
    SecRule REQUEST_URI "@beginsWith /wp-json/x/" "t:none,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
` + tc.links + restRouteGuardTail
			if got := rulesOf(t, out); got != want {
				t.Fatalf("wrong guard order or companion:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestValidateExclusion_RestRouteInQuery(t *testing.T) {
	row := func(path string) Exclusion {
		return Exclusion{Host: "example.com", URIPrefix: path, RuleID: "942100"}
	}
	for _, path := range []string{
		"/?rest_route=/x/", "/?rest.route=/x/", "/index.php?rest_route=/x", "/?a=1&rest_route=/x",
		"/?rest%5Froute=/x", "/?%20rest_route=/x", "/?rest+route=/x", "/?rest[route=/x",
		"/?a=1&rest_route=/x&rest_route=/y", "/?a=1%26rest%20route=/x",
	} {
		err := ValidateExclusion(row(path))
		if err == nil || err.Error() != fmt.Sprintf("uri-prefix %q selects a rest_route in the query string; use --uri-prefix / with --arg rest_route --arg-prefix <route prefix>", path) {
			t.Errorf("ValidateExclusion(%q) error = %v", path, err)
		}
	}
	if err := ValidateExclusion(row("/?a=%zz")); err == nil {
		t.Error("malformed query escape accepted")
	}
	for _, path := range []string{"/?wc-ajax=x", "/shop/?page=2", "/wp-json/x/", "/?REST_ROUTE=/x", "/?q=rest_route", "/rest_route/"} {
		if err := ValidateExclusion(row(path)); err != nil {
			t.Errorf("ValidateExclusion(%q): %v", path, err)
		}
	}
	out := RenderExclusions([]Exclusion{row("/?rest_route=/x/")}, nil)
	if !strings.Contains(out, `# SKIPPED ("example.com" "/?rest_route=/x/" rule "942100"): uri-prefix`) {
		t.Fatalf("stored invalid row missing SKIPPED comment:\n%s", out)
	}
	assertOnlyComments(t, out)
}

func TestCRSPluginBefore_RestRouteGuards(t *testing.T) {
	out := CRSPluginBefore()
	for _, want := range []string{
		`SecRule REQUEST_URI "@rx ^/wp-json/elementor/"       "id:9599200,phase:1,pass,nolog,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,chain"
    SecRule &ARGS_GET:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@eq 0" "ctl:ruleRemoveById=911100,ctl:ruleRemoveById=942550,ctl:ruleRemoveById=932370"
SecRule &ARGS_POST "@gt 0" "id:9599203,phase:2,deny,status:403,log,msg:'rest_route parameter in the body on an excluded path',chain"
    SecRule REQUEST_URI "@rx ^/wp-json/elementor/" "t:none,chain"
    SecRule &ARGS_POST:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@gt 0" "t:none"`,
		`SecRule REQUEST_URI "@contains wc-ajax=" "id:9599300,phase:1,pass,nolog,chain"
    SecRule &ARGS_GET:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@eq 0" "ctl:ruleRemoveById=933120"
SecRule &ARGS_POST "@gt 0" "id:9599301,phase:2,deny,status:403,log,msg:'rest_route parameter in the body on an excluded path',chain"
    SecRule REQUEST_URI "@contains wc-ajax=" "t:none,chain"
    SecRule &ARGS_POST:/^\s*rest[_.\x20\[]route(?:[\[\x00][\s\S]*)?$/ "@gt 0" "t:none"`,
		`SecRule REQUEST_URI "@rx ^/wp-admin/post\.php"       "id:9599202,phase:1,pass,nolog,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,ctl:ruleRemoveById=911100,ctl:ruleRemoveById=942550,ctl:ruleRemoveById=932370"
SecRule REQUEST_URI "@rx ^/wp-admin/admin-ajax\.php" "id:9599201,phase:1,pass,nolog,chain"
    SecRule REQUEST_URI "!@rx (?:^|/)\.\.(?:[/;?#]|$)" "t:none,t:urlDecodeUni,t:urlDecodeUni,ctl:ruleRemoveById=911100,ctl:ruleRemoveById=942550,ctl:ruleRemoveById=932370"`,
	} {
		if strings.Count(out, want) != 1 {
			t.Errorf("want exactly one built-in block:\n%s", want)
		}
	}
}

func TestRenderExclusions_RestRouteGuardCapAndUniqueIDs(t *testing.T) {
	list := make([]Exclusion, maxOperatorExclusions+2)
	for i := range list {
		list[i] = Exclusion{Host: "example.com", URIPrefix: fmt.Sprintf("/p%04d/", i), RuleID: "942100"}
	}
	seen := map[int]bool{}
	highest := 0
	for _, line := range strings.Split(RenderExclusions(list, nil), "\n") {
		if !strings.HasPrefix(line, "SecRule ") {
			continue
		}
		_, actions, _ := strings.Cut(line, `"id:`)
		rawID, _, _ := strings.Cut(actions, ",")
		id, err := strconv.Atoi(rawID)
		if err != nil || seen[id] {
			t.Fatalf("missing or duplicate rule id in %q", line)
		}
		seen[id] = true
		if strings.Contains(actions, ",deny,") {
			highest = max(highest, id)
		}
	}
	if highest != 9596000+maxOperatorExclusions-1 || highest >= OperatorExclusionIDBase {
		t.Fatalf("highest companion id = %d, want %d below the exclusion block", highest, 9596000+maxOperatorExclusions-1)
	}
	if len(seen) != 2*maxOperatorExclusions {
		t.Fatalf("got %d rules, want %d", len(seen), 2*maxOperatorExclusions)
	}
	for i := range maxOperatorExclusions {
		if !seen[9596000+i] || !seen[OperatorExclusionIDBase+i] {
			t.Fatalf("missing exclusion or companion at offset %d", i)
		}
	}
}
