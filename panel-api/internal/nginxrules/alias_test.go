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
		{Type: "static_alias", Path: "/static", Target: "/home/u/app/static/"},
	}}
	want := "    location ^~ /static {\n" +
		"        alias /home/u/app/static/;\n" +
		"        access_log off;\n" +
		"        expires 30d;\n" +
		"        add_header Cache-Control \"public\";\n" +
		"    }\n"
	if got := Compile(d); !strings.Contains(got, want) {
		t.Fatalf("got:\n%s\nwant block:\n%s", got, want)
	}
	d.NginxRules = models.NginxRules{{Type: "media_alias", Path: "/media", Target: "/home/u/app/media/"}}
	want = "    location ^~ /media {\n" +
		"        alias /home/u/app/media/;\n" +
		"        access_log off;\n" +
		"        expires 1h;\n" +
		"        add_header Cache-Control \"public, must-revalidate\";\n" +
		"    }\n"
	if got := Compile(d); !strings.Contains(got, want) {
		t.Fatalf("got:\n%s\nwant block:\n%s", got, want)
	}
}
