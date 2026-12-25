package api

import (
	"strings"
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
	accepted := []string{"/new/path", "/index.php", "/./x", "/a.b/c..d", "/index.php?q=$1&r=$2", "/?p=$1"}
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

// $1-$9 are filled from the request, and a segment such as "a..b" is legal, so
// an internal rewrite may take captures only in the query string. A redirect
// goes back through nginx, which normalises the new request, so it may use them
// anywhere.
func TestValidateTenantNginxRules_CapturesByFlag(t *testing.T) {
	check := func(rep, flag string, wantOK bool) {
		t.Helper()
		rules := models.NginxRules{{Type: "rewrite", Pattern: "^/a(.*)b$", Replacement: rep, Flag: flag}}
		err := validateTenantNginxRules(rules)
		if wantOK && err != nil {
			t.Errorf("%q with flag %q refused: %v", rep, flag, err)
		}
		if !wantOK && err == nil {
			t.Errorf("%q with flag %q accepted", rep, flag)
		}
	}
	for _, flag := range []string{"", "last", "break"} {
		check("/x/$1", flag, false)
		check("/$1", flag, false)
		check("/x/$1?a=b", flag, false)
	}
	check("/index.php?q=$1", "last", true)
	check("/?p=$1", "last", true)
	check("/new/$1", "permanent", true)
	check("/new/$1", "redirect", true)
	check("/$1", "redirect", true)
	check("/a/../$1", "permanent", false)
	check("/new/$arg_x", "redirect", false)

	err := validateTenantNginxRules(models.NginxRules{{Type: "rewrite", Pattern: "^/(.*)$", Replacement: "/index.php/$1", Flag: "last"}})
	if err == nil || !strings.Contains(err.Error(), "front_controller") {
		t.Errorf("path-style front controller error should name front_controller, got %v", err)
	}
}

// The restore web check goes through the same check (the importer case is in domain_nginx_import_test.go).
func TestTenantRewriteCaptureInPath_Restore(t *testing.T) {
	row := &models.Domain{NginxRules: models.NginxRules{{Type: "rewrite", Pattern: "^/a(.*)b$", Replacement: "/x/$1", Flag: "last"}}}
	warnings := dropRestoredNginxRules(row, "alice", RestoreFromUpload, false)
	if len(row.NginxRules) != 0 || len(warnings) != 1 {
		t.Errorf("restore kept %d rules, warnings %v", len(row.NginxRules), warnings)
	}
}
