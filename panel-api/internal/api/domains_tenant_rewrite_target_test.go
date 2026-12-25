package api

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// A tenant's rewrite target is a plain path on the same site.
func TestValidateTenantNginxRules_RewriteTarget(t *testing.T) {
	refused := []string{
		"../x", "/../x", "/a/../x", "/a/%2e%2e/x", "/%2E%2e/x", "/.%2e/x", "/a%2f..%2fx",
		"$arg_p", "/x$http_x", "/x$cookie_c", "/x$args", "/x$",
		"/a b", "/a;b", "/a{b", "/a\"b", "/a'b", "/a\\b", "/a\tb", "",
	}
	for _, rep := range refused {
		rules := models.NginxRules{{Type: "rewrite", Pattern: "^/p(.*)$", Replacement: rep, Flag: "last"}}
		if err := validateTenantNginxRules(rules); err == nil {
			t.Errorf("tenant replacement %q accepted", rep)
		}
	}
	accepted := []string{"/new/path", "/$1", "/blog/$1/$2", "/$10", "/index.php", "/./x", "/a.b/c..d"}
	for _, rep := range accepted {
		rules := models.NginxRules{{Type: "rewrite", Pattern: "^/p(.*)$", Replacement: rep, Flag: "last"}}
		if err := validateTenantNginxRules(rules); err != nil {
			t.Errorf("tenant replacement %q refused: %v", rep, err)
		}
	}
}

// The admin path keeps accepting what it accepted before.
func TestValidateNginxRules_AdminRewriteTargetUnchanged(t *testing.T) {
	rules := models.NginxRules{{Type: "rewrite", Pattern: "^/p(.*)$", Replacement: "/x?a=$arg_x", Flag: "last"}}
	if err := validateNginxRules(rules); err != nil {
		t.Errorf("admin rule refused: %v", err)
	}
}
