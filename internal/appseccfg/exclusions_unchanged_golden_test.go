package appseccfg

import (
	"os"
	"testing"
)

// unchangedGoldenRows is a mixed list of rows without a user agent or argument
// condition, taken from the other tests of this package: shared scopes, a
// WordPress-login row, a note, a row that fails validation and one that names
// an AppSec rule.
func unchangedGoldenRows() []Exclusion {
	return []Exclusion{
		{Host: "Blog.example.com", URIPrefix: "/wp-json/code-snippets/", RuleID: "932100", Note: "snippets"},
		{Host: "blog.example.com", URIPrefix: "/wp-json/code-snippets/", RuleID: "941100", Note: "snippets"},
		{Host: "blog.example.com", URIPrefix: "/wp-json/code-snippets/", RuleID: "942100"},
		{Host: "blog.example.com", URIPrefix: "/wp-json/code-snippets/", RuleID: "933100", WPLoginOnly: true},
		{Host: "blog.example.com", URIPrefix: "/wp-admin/", RuleID: "932100"},
		{Host: "forum.example.com", URIPrefix: "/forum/api/", RuleID: "920450", Note: "Flarum"},
		{Host: "h.example.com", URIPrefix: "/e/", RuleID: "949110"},
		{Host: "app.example.com", URIPrefix: "/", RuleID: "crowdsecurity/vpatch-CVE-2025-29927"},
	}
}

// Rows without a condition must render exactly as they did before conditions
// existed. The golden file was captured from RenderExclusions before that change.
func TestRenderExclusions_UnconditionedRowsUnchanged(t *testing.T) {
	want, err := os.ReadFile("testdata/exclusions_unchanged.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got := RenderExclusions(unchangedGoldenRows()); got != string(want) {
		t.Fatalf("unconditioned rows render differently:\n got:\n%s\nwant:\n%s", got, want)
	}
}
