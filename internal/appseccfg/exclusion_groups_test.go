package appseccfg

import (
	"fmt"
	"strings"
	"testing"
)

// Entries that share host, prefix and login setting render as one rule that
// drops all their ids; each id is still dropped only in its own scope.
func TestRenderExclusions_OneRulePerScope(t *testing.T) {
	list := []Exclusion{
		{Host: "Blog.example.com", URIPrefix: "/wp-json/code-snippets/", RuleID: "932100", Note: "snippets"},
		{Host: "blog.example.com", URIPrefix: "/wp-json/code-snippets/", RuleID: "941100", Note: "snippets"},
		{Host: "blog.example.com", URIPrefix: "/wp-json/code-snippets/", RuleID: "942100"},
		{Host: "blog.example.com", URIPrefix: "/wp-json/code-snippets/", RuleID: "933100", WPLoginOnly: true},
		{Host: "blog.example.com", URIPrefix: "/wp-admin/", RuleID: "932100"},
	}
	out := RenderExclusions(list, nil)
	if n := strings.Count(out, "SecRule REQUEST_HEADERS:Host"); n != 6 || strings.Count(out, ",phase:2,deny,") != 3 {
		t.Fatalf("want 3 drops and 3 companions, got %d rules:\n%s", n, out)
	}
	if n := strings.Count(out, "# snippets\n"); n != 1 {
		t.Errorf("a shared note should print once, got %d", n)
	}
	var rules []string
	for _, rule := range strings.Split(out, "SecRule REQUEST_HEADERS:Host")[1:] {
		if strings.Contains(rule, ",pass,nolog,chain") {
			rules = append(rules, rule)
		}
	}
	find := func(uri string, login bool) string {
		for _, r := range rules {
			if strings.Contains(r, "@beginsWith "+uri+"\"") && strings.Contains(r, "wordpress_logged_in_") == login {
				return r
			}
		}
		t.Fatalf("no rule for %s login=%v:\n%s", uri, login, out)
		return ""
	}
	open := find("/wp-json/code-snippets/", false)
	if !strings.Contains(open, `"ctl:ruleRemoveById=932100,ctl:ruleRemoveById=941100,ctl:ruleRemoveById=942100"`) ||
		strings.Contains(open, "933100") {
		t.Errorf("open snippets rule must drop exactly 932100, 941100, 942100:\n%s", open)
	}
	gated := find("/wp-json/code-snippets/", true)
	if !strings.Contains(gated, `&ARGS_GET:/^\s*rest`) || !strings.Contains(gated, `"ctl:ruleRemoveById=933100"`) || !strings.Contains(gated, "@streq POST") {
		t.Errorf("login-only id must stay behind the POST + cookie links:\n%s", gated)
	}
	admin := find("/wp-admin/", false)
	if !strings.Contains(admin, `"ctl:ruleRemoveById=932100"`) || strings.Contains(admin, "941100") {
		t.Errorf("/wp-admin/ rule must drop only its own id:\n%s", admin)
	}
	for _, r := range rules {
		if !strings.Contains(r, TraversalGuard) {
			t.Errorf("every rule keeps the traversal guard:\n%s", r)
		}
	}
}

// A thousand IDs on one endpoint count as one scope, including its companion.
// The renderer reports any scopes beyond the cap.
func TestRenderExclusions_CapCountsScopes(t *testing.T) {
	var one []Exclusion
	for i := 0; i < 2*maxOperatorExclusions; i++ {
		one = append(one, Exclusion{Host: "h.example.com", URIPrefix: "/editor/", RuleID: fmt.Sprint(900000 + i)})
	}
	out := RenderExclusions(one, nil)
	if strings.Contains(out, "NOT rendered") || strings.Count(out, "SecRule REQUEST_HEADERS:Host") != 2 ||
		strings.Count(out, ",phase:2,deny,") != 1 {
		t.Fatalf("one path scope must render as one exclusion and one companion")
	}
	if !FitsRenderCap(one) {
		t.Fatal("FitsRenderCap refused one scope")
	}
	var many []Exclusion
	for i := 0; i <= maxOperatorExclusions; i++ {
		many = append(many, Exclusion{Host: "h.example.com", URIPrefix: fmt.Sprintf("/p%d/", i), RuleID: "942100"})
	}
	if FitsRenderCap(many) {
		t.Fatal("FitsRenderCap accepted one scope past the cap")
	}
	if !strings.Contains(RenderExclusions(many, nil), "# !! 1 further exclusion scope(s) NOT rendered") {
		t.Fatal("a scope past the cap must be reported")
	}
}

// Overflow is counted for callers that must report it, and a stored duplicate
// drops its id once.
func TestRenderOverflow_AndDuplicateIDs(t *testing.T) {
	var list []Exclusion
	for i := 0; i < maxOperatorExclusions+120; i++ {
		list = append(list, Exclusion{Host: "h.example.com", URIPrefix: fmt.Sprintf("/p%d/", i), RuleID: "942100"})
	}
	if n := RenderOverflow(list); n != 120 {
		t.Fatalf("RenderOverflow = %d, want 120", n)
	}
	if n := RenderOverflow(list[:maxOperatorExclusions]); n != 0 {
		t.Fatalf("at the limit: RenderOverflow = %d, want 0", n)
	}
	dup := []Exclusion{
		{Host: "h.example.com", URIPrefix: "/e/", RuleID: "933100"},
		{Host: "h.example.com", URIPrefix: "/e/", RuleID: "933100", Note: "again"},
	}
	if out := RenderExclusions(dup, nil); strings.Count(out, "ruleRemoveById=933100") != 1 {
		t.Fatalf("duplicate id rendered twice:\n%s", out)
	}
}
