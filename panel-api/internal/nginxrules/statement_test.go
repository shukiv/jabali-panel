package nginxrules

import (
	"log/slog"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestSplitStatement(t *testing.T) {
	ok := []struct {
		in   string
		want []string
	}{
		{`add_header X-A "a b" always;`, []string{"add_header", "X-A", "a b", "always"}},
		{`add_header X-A 'v;w';`, []string{"add_header", "X-A", "v;w"}},
		{`add_header Content-Security-Policy "default-src 'self'; img-src *";`, []string{"add_header", "Content-Security-Policy", "default-src 'self'; img-src *"}},
		{`expires modified 30d;`, []string{"expires", "modified", "30d"}},
		{`etag off;`, []string{"etag", "off"}},
		{`add_header X-A v; # note`, []string{"add_header", "X-A", "v"}},
	}
	for _, tc := range ok {
		got, err := SplitStatement(tc.in)
		if err != nil || strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("SplitStatement(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	bad := []string{
		`add_header X-A a"b; etag on; add_header X-B c";`,
		`add_header X-A "v"x;`,
		`add_header X-A v; etag on;`,
		`add_header X-A v`,
		`add_header X-A "v;`,
		`add_header X-A v#x;`,
		`add_header X-A {v};`,
		`add_header X-A v\;`,
		`;`,
		"add_header X-A \"a\rb\";",
		"add_header X-A \"a\x7fb\";",
	}
	for _, in := range bad {
		if got, err := SplitStatement(in); err == nil {
			t.Errorf("SplitStatement(%q) = %q, want error", in, got)
		}
	}
}

func TestRenderStatement(t *testing.T) {
	got := RenderStatement([]string{"add_header", "X-A", `a "b"`, "always"})
	if want := `add_header "X-A" "a \"b\"" "always";`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestCanonicalTenantDirectives(t *testing.T) {
	got, err := CanonicalTenantDirectives("# c\nadd_header X-A \"a b\" always;\n\nexpires 30d;")
	if want := "add_header \"X-A\" \"a b\" \"always\";\nexpires \"30d\";\n"; err != nil || got != want {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
	for _, in := range []string{`add_header X-A a"b; etag on; add_header X-B c";`, `proxy_pass "http://x";`} {
		if got, err := CanonicalTenantDirectives(in); err == nil || got != "" {
			t.Errorf("CanonicalTenantDirectives(%q) = %q, %v; want error", in, got, err)
		}
	}
}

func TestValidHeaderName(t *testing.T) {
	for _, n := range []string{"X-Frame-Options", "X-Custom_1", "X.Trace", "a"} {
		if !ValidHeaderName(n) {
			t.Errorf("%q should be valid", n)
		}
	}
	for _, n := range []string{"", "'X", "X'Y", "$X", "`X", "X#", `"X`, "X Y", "X:Y", "X;", "X{", `X\`, strings.Repeat("a", 129)} {
		if ValidHeaderName(n) {
			t.Errorf("%q should be invalid", n)
		}
	}
}

func TestCompile_CustomHeaderNameRendering(t *testing.T) {
	slog.SetDefault(slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	d := func(name string) *models.Domain {
		return &models.Domain{Name: "x.test", NginxRules: models.NginxRules{{Type: "custom_header", Name: name, Value: "1"}}}
	}
	if got := Compile(d("'X")); strings.Contains(got, "add_header") {
		t.Errorf("bad name rendered: %q", got)
	}
	if got, want := Compile(d("X-Frame-Options")), "    add_header X-Frame-Options \"1\";\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCanonicalTenantDirectives_RefusesDollar(t *testing.T) {
	if _, err := CanonicalTenantDirectives(`add_header X-A "$host";`); err == nil {
		t.Fatal("a $ was rendered")
	}
	if _, err := CanonicalTenantDirectives("# note $x\nadd_header X-A a;"); err != nil {
		t.Fatalf("comment with $ refused: %v", err)
	}
}
