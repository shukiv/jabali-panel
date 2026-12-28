package nginxrules

import (
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestValidAliasTarget(t *testing.T) {
	for _, ok := range []string{"/home/u/app/static/", "/home/u/a.b-c_d/x/"} {
		if err := ValidAliasTarget(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"/home/u/a;b/", "/home/u/a{b/", "/home/u/a}b/", "/home/u/a#b/", "/home/u/a$b/",
		"/home/u/a\"b/", "/home/u/a'b/", "/home/u/a\\b/", "/home/u/a b/", "/home/u/a\tb/",
		"/home/u/a\nb/", "/home/u/a\x7fb/", "/home/u/../x/", "/etc/x/", "/homex/", "",
	} {
		if err := ValidAliasTarget(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCompile_AliasWithUnsafeTargetIsNotRendered(t *testing.T) {
	for _, target := range []string{"/home/u/a;b/static/", "/home/u/it's/static/", "/home/u/a$b/static/"} {
		d := &models.Domain{Name: "example.com", NginxRules: models.NginxRules{
			{Type: "static_alias", Path: "/static", Target: target},
			{Type: "media_alias", Path: "/media", Target: target},
		}}
		got := Compile(d)
		if strings.Contains(got, "alias") || strings.Contains(got, "home") {
			t.Errorf("target %q reached the output:\n%s", target, got)
		}
	}
}

func TestCompile_AliasWithValidTargetRendersAsBefore(t *testing.T) {
	d := &models.Domain{Name: "example.com", NginxRules: models.NginxRules{
		{Type: "static_alias", Path: "/static/", Target: "/home/u/app/static/"},
	}}
	want := "    location ^~ /static/ {\n" +
		"        alias /home/u/app/static/;\n" +
		"        access_log off;\n" +
		"        expires 30d;\n" +
		"        add_header Cache-Control \"public\";\n" +
		"    }\n"
	if got := Compile(d); !strings.Contains(got, want) {
		t.Fatalf("got:\n%s\nwant block:\n%s", got, want)
	}
	d.NginxRules = models.NginxRules{{Type: "media_alias", Path: "/media/", Target: "/home/u/app/media/"}}
	want = "    location ^~ /media/ {\n" +
		"        alias /home/u/app/media/;\n" +
		"        access_log off;\n" +
		"        expires 1h;\n" +
		"        add_header Cache-Control \"public, must-revalidate\";\n" +
		"    }\n"
	if got := Compile(d); !strings.Contains(got, want) {
		t.Fatalf("got:\n%s\nwant block:\n%s", got, want)
	}
}

// A prefix location and its alias must both end in "/": otherwise
// /static../settings.py is served from one level above the alias directory.
func TestCompile_AliasLocationEndsInSlashWithTarget(t *testing.T) {
	for _, tc := range []struct{ typ, path, target, want string }{
		{"static_alias", "/static", "/home/u/app/static/", "    location ^~ /static/ {\n        alias /home/u/app/static/;\n"},
		{"media_alias", "/app/media", "/home/u/app/media/", "    location ^~ /app/media/ {\n        alias /home/u/app/media/;\n"},
		{"static_alias", "/static/", "/home/u/app/static/", "    location ^~ /static/ {\n        alias /home/u/app/static/;\n"},
	} {
		got := Compile(&models.Domain{Name: "example.com", NginxRules: models.NginxRules{{Type: tc.typ, Path: tc.path, Target: tc.target}}})
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s %q: got:\n%s\nwant prefix:\n%s", tc.typ, tc.path, got, tc.want)
		}
		if strings.Contains(got, "/ {\n        alias") == false {
			t.Errorf("%s %q: location does not end in /", tc.typ, tc.path)
		}
	}
}
