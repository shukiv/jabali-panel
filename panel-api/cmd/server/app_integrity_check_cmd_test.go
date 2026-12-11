package main

import (
	"bytes"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
)

func TestPrintWPIntegrity(t *testing.T) {
	var b bytes.Buffer
	printWPIntegrity(&b, &api.WPIntegrityResult{
		Version: "7.2", Locale: "he_IL", CoreLocaleFallback: true, CoreStatus: "changed", CoreChecked: 1890,
		Core: []agentwire.WPIntegrityFinding{{Path: "wp-includes/load.php", Issue: "modified"}},
		Plugins: []api.WPIntegrityPluginResult{
			{Slug: "akismet", Version: "5.7.2", Status: "ok", Checked: 34},
			{Slug: "paid", Version: "1.0", Status: "unverified", Reason: "not_on_wordpress_org"},
		},
		MUPlugins: []string{"loader.php"},
	})
	out := b.String()
	for _, want := range []string{
		"WordPress 7.2 (he_IL, compared with en_US): core changed, 1890 files checked",
		"  modified    wp-includes/load.php",
		"plugin akismet 5.7.2: ok, 34 files checked",
		"plugin paid 1.0: unverified (not_on_wordpress_org)",
		"not covered by checksums, mu-plugins: loader.php",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "themes") {
		t.Errorf("empty lists printed:\n%s", out)
	}
}

func TestPrintWPIntegrity_EscapesTenantNames(t *testing.T) {
	var b bytes.Buffer
	printWPIntegrity(&b, &api.WPIntegrityResult{
		Version: "7.2", CoreStatus: "changed",
		Core:      []agentwire.WPIntegrityFinding{{Path: "wp-admin/x\x1b[2J.php", Issue: "unexpected"}},
		MUPlugins: []string{"evil\u202e.php"},
	})
	out := b.String()
	if strings.ContainsAny(out, "\x1b\u202e") {
		t.Fatalf("control or format character reached the terminal: %q", out)
	}
	if !strings.Contains(out, `"wp-admin/x\x1b[2J.php"`) || !strings.Contains(out, `"evil\u202e.php"`) {
		t.Errorf("names not shown escaped:\n%s", out)
	}
}
