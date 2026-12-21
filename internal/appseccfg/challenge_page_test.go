package appseccfg

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// goodChallengePage is the smallest page ValidateChallengePage accepts.
const goodChallengePage = `<!DOCTYPE html><html><head><title>t</title>{{.Meta}}</head><body><p>wait</p>{{.CrowdsecChallenge}}<script>var a=1</script></body></html>`

func TestValidateChallengePage(t *testing.T) {
	page := func(head, body string) string {
		return "<!DOCTYPE html><html><head>" + head + "</head><body>" + body + "</body></html>"
	}
	cases := []struct {
		name    string
		content string
		wantErr string // "" = accepted
	}{
		{"minimal page", goodChallengePage, ""},
		{"title and vars", page("<title>{{.Title}}</title>", `<p lang="{{.Vars.lang}}">x</p>{{.CrowdsecChallenge}}`), ""},
		{"or with a var", page("", `<p>{{or .Vars.lang "en"}}</p>{{.CrowdsecChallenge}}`), ""},
		{"closed blocked elements before the token", page("<style>p{}</style>", "<noscript>js</noscript><template><p>x</p></template><textarea>x</textarea>{{.CrowdsecChallenge}}"), ""},
		{"empty", "", "empty"},
		{"token missing", page("", "<p>no challenge</p>"), "missing"},
		{"token inside if", page("", "{{if .Title}}{{.CrowdsecChallenge}}{{end}}"), "missing"},
		{"token inside with", page("", "{{with .Vars.lang}}{{$.CrowdsecChallenge}}{{end}}"), "missing"},
		{"token twice", page("", "{{.CrowdsecChallenge}}{{.CrowdsecChallenge}}"), "2 times"},
		{"syntax error", page("", "{{.CrowdsecChallenge}}{{ oops"), "template syntax"},
		{"fails with empty values", page("", "{{.CrowdsecChallenge}}{{slice .Vars.ref 0 8}}"), "render"},
		{"token in a comment", page("", "<!-- {{.CrowdsecChallenge}} -->"), "comment"},
		{"token in noscript", page("", "<noscript>{{.CrowdsecChallenge}}</noscript>"), "<noscript>"},
		{"token in textarea", page("", "<textarea>{{.CrowdsecChallenge}}</textarea>"), "<textarea>"},
		{"token in title", page("<title>{{.CrowdsecChallenge}}</title>", "<p>x</p>"), "<title>"},
		{"token in script", page("", "<script>{{.CrowdsecChallenge}}</script>"), "<script>"},
		{"token in style", page("", "<style>{{.CrowdsecChallenge}}</style>"), "<style>"},
		{"token in template", page("", "<template><div>{{.CrowdsecChallenge}}</div></template>"), "<template>"},
		{"token in a self-closed template", page("", "<template/>{{.CrowdsecChallenge}}"), "<template>"},
		{"token in iframe", page("", "<iframe>{{.CrowdsecChallenge}}</iframe>"), "<iframe>"},
		{"token after plaintext", page("", "<plaintext>{{.CrowdsecChallenge}}"), "<plaintext>"},
		{"token in an attribute", page("", `<div data-x="{{.CrowdsecChallenge}}"></div>`), "HTML tag"},
		{"token in head", page("{{.CrowdsecChallenge}}", "<p>x</p>"), "before <body>"},
		{"no body tag", "<!DOCTYPE html><p>x</p>{{.CrowdsecChallenge}}", "before <body>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateChallengePage(c.content)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("accepted, want an error with %q", c.wantErr)
			}
			if !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", err, c.wantErr)
			}
		})
	}
}

func TestValidateChallengePage_SizeLimit(t *testing.T) {
	pad := strings.Repeat("x", MaxChallengePageBytes-len(goodChallengePage))
	atLimit := strings.Replace(goodChallengePage, "wait", "wait"+pad, 1)
	if len(atLimit) != MaxChallengePageBytes {
		t.Fatalf("test page is %d bytes, want %d", len(atLimit), MaxChallengePageBytes)
	}
	if err := ValidateChallengePage(atLimit); err != nil {
		t.Fatalf("a page at the limit was refused: %v", err)
	}
	err := ValidateChallengePage(strings.Replace(atLimit, "wait", "waits", 1))
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("a page one byte over the limit: err = %v, want the size limit", err)
	}
}

// Without ChallengePage the config is what it was before the option existed:
// CrowdSec before 1.8.3 loads appsec-configs strictly and does not start on a
// `challenge.template_path` it does not know.
func TestRenderBotExempt_ChallengePageOffByDefault(t *testing.T) {
	opts := Opts{
		PanelHost:         "panel.example.com",
		WebmailHosts:      []string{"mail.example.com"},
		BotExemptHosts:    []string{"api.example.com"},
		BotPathExclusions: []BotPathExclusion{{Host: "shop.example.com", PathPrefix: "/hook"}},
	}
	off := RenderBotExempt(opts)
	for _, key := range []string{"challenge:", "template_path"} {
		if strings.Contains(off, key) {
			t.Fatalf("%q rendered without ChallengePage:\n%s", key, off)
		}
	}
	opts.ChallengePage = true
	on := RenderBotExempt(opts)
	const block = "challenge:\n  template_path: jabali/challenge.html\n"
	if on != off+block {
		t.Fatalf("ChallengePage must only append the challenge block.\n got:\n%s\nwant:\n%s", on, off+block)
	}
}

// The block is a top-level `challenge:` map, as in CrowdSec's overlay example,
// next to `name` and `inband`.
func TestRenderBotExempt_ChallengePageYAMLShape(t *testing.T) {
	for _, scope := range []string{"all", "selected"} {
		out := RenderBotExempt(Opts{
			BotScope:          scope,
			ChallengePage:     true,
			BotPathExclusions: []BotPathExclusion{{Host: "shop.example.com", PathPrefix: "/hook"}},
		})
		var doc struct {
			Name      string `yaml:"name"`
			Challenge struct {
				TemplatePath string `yaml:"template_path"`
			} `yaml:"challenge"`
			Inband struct {
				PreEval []map[string]any `yaml:"pre_eval"`
			} `yaml:"inband"`
		}
		dec := yaml.NewDecoder(strings.NewReader(out))
		dec.KnownFields(true)
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("scope %s: the config is not the expected YAML: %v\n%s", scope, err, out)
		}
		if doc.Challenge.TemplatePath != ChallengePageRelPath {
			t.Errorf("scope %s: challenge.template_path = %q, want %q", scope, doc.Challenge.TemplatePath, ChallengePageRelPath)
		}
		if doc.Name != JabaliBotExemptConfigName || len(doc.Inband.PreEval) < 3 {
			t.Errorf("scope %s: name %q with %d pre_eval hooks: the block displaced the exemptions", scope, doc.Name, len(doc.Inband.PreEval))
		}
		if n := strings.Count(out, "template_path"); n != 1 {
			t.Errorf("scope %s: template_path appears %d times, want 1", scope, n)
		}
	}
}
