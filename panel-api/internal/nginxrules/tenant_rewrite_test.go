package nginxrules

import (
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestTenantRewriteRefusal(t *testing.T) {
	for _, flag := range []string{"", "last", "break"} {
		if TenantRewriteRefusal("/x/$1", flag) == "" {
			t.Errorf("/x/$1 with %q accepted", flag)
		}
	}
	for _, c := range []struct{ rep, flag string }{
		{"/index.php?q=$1", "last"}, {"/?p=$1", "last"}, {"/new/$1", "permanent"}, {"/new/$1", "redirect"},
	} {
		if why := TenantRewriteRefusal(c.rep, c.flag); why != "" {
			t.Errorf("%q with %q refused: %s", c.rep, c.flag, why)
		}
	}
	if why := TenantRewriteRefusal("/index.php/$1", "last"); !strings.Contains(why, "front_controller") {
		t.Errorf("reason should name front_controller: %q", why)
	}
}

func TestWithoutUnsafeTenantRewrites(t *testing.T) {
	d := &models.Domain{NginxRules: models.NginxRules{
		{Type: "rewrite", Pattern: "^/a(.*)b$", Replacement: "/x/$1", Flag: "last"},
		{Type: "rewrite", Pattern: "^/q(.*)$", Replacement: "/index.php?q=$1", Flag: "last"},
	}}
	safe, skipped := WithoutUnsafeTenantRewrites(d)
	if len(skipped) != 1 || skipped[0] != 0 || len(safe.NginxRules) != 1 || len(d.NginxRules) != 2 {
		t.Fatalf("skipped %v, kept %d, original %d", skipped, len(safe.NginxRules), len(d.NginxRules))
	}
	if out := Compile(safe); strings.Contains(out, "/x/$1") || !strings.Contains(out, "index.php?q=$1") {
		t.Errorf("rendered:\n%s", out)
	}
}
