package agentwire

import (
	"encoding/json"
	"strings"
	"testing"
)

// unquoteSystemd reads a double-quoted EnvironmentFile value the way systemd
// does: a backslash before ", \, ` or $ gives that character.
func unquoteSystemd(t *testing.T, v string) string {
	t.Helper()
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		t.Fatalf("value %q is not double-quoted", v)
	}
	v = v[1 : len(v)-1]
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) && strings.ContainsRune("\"\\`$", rune(v[i+1])) {
			i++
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

// The size the panel budgets with is the length of the line the agent
// writes, whatever the names hold: characters the quoting escapes (" $ \ `)
// and multi-byte ones included.
func TestWebmailBrandingLineSize_IsTheRenderedLineLength(t *testing.T) {
	lists := map[string][]WebmailBrandingDomain{
		"none": nil,
		"plain": {
			{Host: "mail.a.com", AppName: "A Mail"},
		},
		"escaped characters": {
			{Host: "mail.a.com", AppName: `Bob's "Mail" $HOME \n`, CompanyName: "back`tick"},
			{Host: "mail.b.com", WebsiteURL: `https://b.example/?q="$x"&r=\`},
		},
		"multi-byte": {
			{Host: "mail.a.com", AppName: "דואר של אבי", CompanyName: "חברה בע\"מ ✉ 郵便"},
		},
	}
	for name, ds := range lists {
		line, err := WebmailBrandingEnvLine(ds)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := WebmailBrandingLineSize(ds); got != len(line) {
			t.Errorf("%s: size %d, rendered line is %d bytes", name, got, len(line))
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok || key != "DOMAIN_BRANDING" || strings.Contains(line, "\n") {
			t.Fatalf("%s: line %q is not one DOMAIN_BRANDING=value line", name, line)
		}
		var back []map[string]any
		// The wildcard, and each domain's host and its alias.
		if err := json.Unmarshal([]byte(unquoteSystemd(t, val)), &back); err != nil || len(back) != 1+2*len(ds) {
			t.Errorf("%s: value does not read back as %d entries: %v", name, 1+2*len(ds), err)
		}
	}
	// The escapes are what make a line longer than its JSON.
	plain := WebmailBrandingLineSize([]WebmailBrandingDomain{{Host: "mail.a.com", AppName: "xx"}})
	escaped := WebmailBrandingLineSize([]WebmailBrandingDomain{{Host: "mail.a.com", AppName: `"$`}})
	if escaped <= plain+2 {
		t.Errorf("escaped name measured %d bytes, plain %d: quoting is not counted", escaped, plain)
	}
}

// The budget keeps clear of the kernel's limit on one environment string.
func TestWebmailBrandingEnvBudget_UnderMaxArgStrlen(t *testing.T) {
	const maxArgStrlen = 131072
	if WebmailBrandingEnvBudget >= maxArgStrlen {
		t.Fatalf("budget %d is not under MAX_ARG_STRLEN %d", WebmailBrandingEnvBudget, maxArgStrlen)
	}
}
