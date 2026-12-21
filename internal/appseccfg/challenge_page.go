package appseccfg

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/template"

	"golang.org/x/net/html"
)

// The bot challenge page (CrowdSec >= 1.8.3 `challenge.template_path`).
// The panel keeps the page as the bot_challenge page template; the agent
// writes it under the CrowdSec data dir and names it in jabali-bot-exempt.
const (
	// CrowdsecDataDir is the CrowdSec data dir on jabali installs.
	// template_path is resolved under it.
	CrowdsecDataDir = "/var/lib/crowdsec/data"
	// ChallengePageRelPath is the page's path under CrowdsecDataDir, and the
	// only template_path RenderBotExempt writes.
	ChallengePageRelPath = "jabali/challenge.html"
	// MaxChallengePageBytes caps the page (the page-template editor's cap).
	MaxChallengePageBytes = 128 * 1024
)

// challengeBlockedElements are the elements whose content a browser does not
// run as page markup. A challenge block inside one never starts.
var challengeBlockedElements = map[string]bool{
	"script": true, "style": true, "title": true, "textarea": true,
	"noscript": true, "template": true, "iframe": true, "xmp": true,
	"noembed": true, "noframes": true, "plaintext": true,
}

// ValidateChallengePage reports why content cannot be the bot challenge page,
// or nil. It mirrors CrowdSec's validatePageTemplate: the page is rendered as
// a text/template with every value empty and a marker as CrowdsecChallenge,
// and must render. It is stricter in two ways: the marker must appear exactly
// once, and it must land in the page body as markup. A page whose challenge
// never runs blocks every challenged visitor, and `crowdsec -t` accepts it.
func ValidateChallengePage(content string) error {
	if content == "" {
		return errors.New("the page is empty")
	}
	if len(content) > MaxChallengePageBytes {
		return fmt.Errorf("the page is %d bytes, the limit is %d", len(content), MaxChallengePageBytes)
	}
	tpl, err := template.New("challenge").Option("missingkey=zero").Parse(content)
	if err != nil {
		return fmt.Errorf("template syntax: %w", err)
	}
	marker := make([]byte, 16)
	if _, err := rand.Read(marker); err != nil {
		return fmt.Errorf("generate validation marker: %w", err)
	}
	sentinel := "crowdsec-challenge-" + hex.EncodeToString(marker)
	var rendered strings.Builder
	if err := tpl.Execute(&rendered, map[string]any{
		"CrowdsecChallenge": sentinel,
		"Title":             "",
		"Meta":              "",
		"Vars":              map[string]string{},
	}); err != nil {
		return fmt.Errorf("render with every value empty: %w", err)
	}
	out := rendered.String()
	switch n := strings.Count(out, sentinel); {
	case n == 0:
		return errors.New("{{.CrowdsecChallenge}} is missing from the rendered page")
	case n > 1:
		return fmt.Errorf("{{.CrowdsecChallenge}} is rendered %d times", n)
	}
	return challengePlacement(out, sentinel)
}

// challengePlacement checks where the marker landed in the rendered page: in
// text after <body> opened, with no element open that keeps its content from
// running. A marker in a comment or inside a tag fails the same way.
func challengePlacement(rendered, sentinel string) error {
	z := html.NewTokenizer(strings.NewReader(rendered))
	bodyOpen := false
	open := map[string]int{}
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			if err := z.Err(); err != nil && !errors.Is(err, io.EOF) {
				return fmt.Errorf("read the rendered page: %w", err)
			}
			// Unreachable while the marker is in the output; fail closed.
			return errors.New("{{.CrowdsecChallenge}} was not found in the page markup")
		}
		hit := strings.Contains(string(z.Raw()), sentinel)
		switch tt {
		case html.CommentToken:
			if hit {
				return errors.New("{{.CrowdsecChallenge}} is inside an HTML comment")
			}
		case html.TextToken:
			if !hit {
				continue
			}
			for name, n := range open {
				if n > 0 {
					return fmt.Errorf("{{.CrowdsecChallenge}} is inside <%s>", name)
				}
			}
			if !bodyOpen {
				return errors.New("{{.CrowdsecChallenge}} is before <body>")
			}
			return nil
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			if hit {
				return errors.New("{{.CrowdsecChallenge}} is inside an HTML tag")
			}
			raw, _ := z.TagName()
			name := string(raw)
			switch {
			case tt == html.EndTagToken:
				if open[name] > 0 {
					open[name]--
				}
			case name == "body":
				bodyOpen = true
			case challengeBlockedElements[name]:
				// A browser ignores the slash of <template/>: it stays open.
				open[name]++
			}
		default:
			if hit {
				return errors.New("{{.CrowdsecChallenge}} is outside the page markup")
			}
		}
	}
}
