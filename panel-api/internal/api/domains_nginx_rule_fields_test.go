package api

import (
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// TestValidateNginxRules_FieldHardening (GH #1624) pins the boundary validation
// for nginx-rule fields that render UNQUOTED into the vhost: max_upload_size
// Size (client_max_body_size), ip_access IPs (allow/deny), and custom_header
// Name (add_header). These rule types are admin-only, so this is defense in
// depth plus robustness — a malformed value now fails at save time instead of
// silently failing `nginx -t` on the box.
func TestValidateNginxRules_FieldHardening(t *testing.T) {
	reject := func(name string, rule models.NginxRule) {
		t.Helper()
		if err := validateNginxRules(models.NginxRules{rule}); err == nil {
			t.Errorf("%s: expected rejection, got nil", name)
		}
	}
	accept := func(name string, rule models.NginxRule) {
		t.Helper()
		if err := validateNginxRules(models.NginxRules{rule}); err != nil {
			t.Errorf("%s: expected accept, got %v", name, err)
		}
	}

	// max_upload_size Size: an anchored byte-size allowlist.
	reject("size injection", models.NginxRule{Type: "max_upload_size", Size: "1m; return 204"})
	reject("size garbage", models.NginxRule{Type: "max_upload_size", Size: "50mb"})
	accept("size 50m", models.NginxRule{Type: "max_upload_size", Size: "50m"})
	accept("size bytes", models.NginxRule{Type: "max_upload_size", Size: "1048576"})

	// ip_access IPs: each entry must be a real IP or CIDR.
	reject("ip injection", models.NginxRule{Type: "ip_access", Path: "/a", Mode: "deny_list", IPs: []string{"1.2.3.4; return 204"}})
	reject("ip garbage", models.NginxRule{Type: "ip_access", Path: "/a", Mode: "deny_list", IPs: []string{"notanip"}})
	accept("ip plain", models.NginxRule{Type: "ip_access", Path: "/a", Mode: "deny_list", IPs: []string{"1.2.3.4"}})
	accept("ip cidr", models.NginxRule{Type: "ip_access", Path: "/a", Mode: "allow_list", IPs: []string{"10.0.0.0/8", "2001:db8::/32"}})

	// custom_header Name: no `{`/`}`/`#`/`"`/`\`.
	reject("name brace", models.NginxRule{Type: "custom_header", Name: "X{", Value: "v"})
	reject("name hash", models.NginxRule{Type: "custom_header", Name: "X#y", Value: "v"})
	accept("name ok", models.NginxRule{Type: "custom_header", Name: "X-Frame-Options", Value: "DENY"})
}

// GH #2997: ip_access paths are written inside a quoted regex by the agent, and
// a root alias would drop the vhost's PHP locations.
func TestValidateNginxRules_IPAccessPathAndRootAlias(t *testing.T) {
	ok := func(r models.NginxRule) error { return validateNginxRules(models.NginxRules{r}) }
	for _, p := range []string{"/", "/wp-admin", "/my folder"} {
		if err := ok(models.NginxRule{Type: "ip_access", Path: p, Mode: "deny_list", IPs: []string{"203.0.113.1"}}); err != nil {
			t.Errorf("path %q: expected accept, got %v", p, err)
		}
	}
	for _, p := range []string{"", "admin", `/a"b`, "/a\nb", `/a\b`, "/" + strings.Repeat("a", 255)} {
		if err := ok(models.NginxRule{Type: "ip_access", Path: p, Mode: "deny_list", IPs: []string{"203.0.113.1"}}); err == nil {
			t.Errorf("path %q: expected rejection", p)
		}
	}
	for _, typ := range []string{"static_alias", "media_alias"} {
		for _, p := range []string{"/", " / "} {
			if err := ok(models.NginxRule{Type: typ, Path: p, Target: "/home/alice/app/static/"}); err == nil {
				t.Errorf("%s with path %q: expected rejection", typ, p)
			}
		}
		if err := ok(models.NginxRule{Type: typ, Path: "/static/", Target: "/home/alice/app/static/"}); err != nil {
			t.Errorf("%s with /static/: expected accept, got %v", typ, err)
		}
	}
}
