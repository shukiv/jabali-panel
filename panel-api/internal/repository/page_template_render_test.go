package repository

import (
	"bytes"
	"html/template"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// TestDefaultIndexTemplateRenders guards the branded domain-default-index
// template: it must parse under html/template (contextual escaping is
// strict inside <style>/<svg>) and expand {{.Domain}}. nginx serves it on
// every site without an index file (GH #2422), so it must not show the
// account's login or document root.
func TestDefaultIndexTemplateRenders(t *testing.T) {
	body := DefaultPageTemplateBody(models.PageTemplateDomainDefaultIndex)
	tm, err := template.New("idx").Parse(body)
	if err != nil {
		t.Fatalf("html/template parse failed: %v", err)
	}
	var b bytes.Buffer
	data := map[string]string{
		"Domain":   "example.com",
		"Username": "alice",
		"DocRoot":  "/home/alice/domains/example.com/public_html",
	}
	if err := tm.Execute(&b, data); err != nil {
		t.Fatalf("execute failed: %v", err)
	}
	out := b.String()
	for _, want := range []string{"example.com", "<svg", "</html>"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered index missing %q", want)
		}
	}
	for _, leak := range []string{"alice", "/home/alice"} {
		if strings.Contains(out, leak) {
			t.Errorf("rendered index shows %q", leak)
		}
	}
	if strings.Contains(out, "{{") {
		t.Errorf("rendered index still has an unexpanded {{ placeholder")
	}
}

// TestDefaultErrorTemplatesValid: the static 404/403/500 pages are branded,
// self-contained (inline svg + style), and carry no template actions.
func TestDefaultErrorTemplatesValid(t *testing.T) {
	for _, k := range []string{models.PageTemplateError404, models.PageTemplateError403, models.PageTemplateError500} {
		b := DefaultPageTemplateBody(k)
		if !strings.Contains(b, "<svg") || !strings.Contains(b, "</html>") {
			t.Errorf("%s: missing inline svg or closing html", k)
		}
		if strings.Contains(b, "{{") {
			t.Errorf("%s: error pages must not contain template actions", k)
		}
	}
}

// The built-in bot challenge page must pass the checks an edited page has to
// pass, and load nothing: the challenge response's Content-Security-Policy
// blocks assets of other sites and every web font.
func TestPageTemplateDefaultBotChallengeValid(t *testing.T) {
	body := DefaultPageTemplateBody(models.PageTemplateBotChallenge)
	if err := appseccfg.ValidateChallengePage(body); err != nil {
		t.Fatalf("the built-in page fails the challenge page checks: %v", err)
	}
	if n := strings.Count(body, "{{.CrowdsecChallenge}}"); n != 1 {
		t.Errorf("{{.CrowdsecChallenge}} appears %d times, want 1", n)
	}
	if len(body) > 20*1024 {
		t.Errorf("the page is %d bytes, want at most 20 KB", len(body))
	}
	head, rest, ok := strings.Cut(body, "</head>")
	if !ok || !strings.Contains(head, "{{.Meta}}") || !strings.Contains(head, "<title>Checking your browser</title>") {
		t.Error("<head> must hold the title and {{.Meta}}")
	}
	token := strings.Index(rest, "{{.CrowdsecChallenge}}")
	script := strings.Index(rest, "<script")
	if token < 0 || script < 0 || token > script {
		t.Error("{{.CrowdsecChallenge}} must come before the page's own script")
	}
	lower := strings.ToLower(body)
	for _, banned := range []string{"http://", "https://", "//fonts", "@import", "@font-face", "url(", "src=", "href=", "fetch(", "xmlhttprequest", "sendbeacon", "websocket", "`"} {
		if strings.Contains(lower, banned) {
			t.Errorf("the page contains %q: it must load and call nothing", banned)
		}
	}
	for _, want := range []string{
		"<svg class=\"logo\"", "Checking your browser", "This takes a few seconds. You only need to do it once.",
		`role="status"`, `aria-live="polite"`, "Checking…", "Done. Opening the site…", "The check did not pass.",
		"Try again", "This browser could not be verified.",
		"Cookies are off. Turn on cookies for this site, then reload the page.",
		"<noscript>", "Turn on JavaScript to continue.", "Protected by Jabali",
		"prefers-color-scheme:dark", "prefers-reduced-motion:reduce",
		"__crowdsecChallengeStatus", "crowdsec-challenge-status",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page is missing %q", want)
		}
	}
	for _, status := range []string{`"pending"`, `"ok"`, "success", `"fail"`, "failed", "error", `"rejected"`, `"cookies-disabled"`} {
		if !strings.Contains(rest[script:], status) {
			t.Errorf("the script does not handle status %s", status)
		}
	}
	// The logo is the one the other built-in pages carry.
	logo := func(s string) string {
		_, after, _ := strings.Cut(s, "<svg class=\"logo\"")
		path, _, _ := strings.Cut(after, "</svg>")
		_, d, _ := strings.Cut(path, " d=\"")
		return d
	}
	if got, want := logo(body), logo(DefaultPageTemplateBody(models.PageTemplateError404)); got == "" || got != want {
		t.Error("the logo is not the logo of the 404 page")
	}
}
