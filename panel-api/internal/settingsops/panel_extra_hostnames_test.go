package settingsops

import (
	"strings"
	"testing"
)

func TestNormalizePanelExtraHostnames(t *testing.T) {
	tests := []struct {
		name, raw, main, want string
		bad                   bool
	}{
		{name: "empty", raw: "", want: ""},
		{name: "normalize dedupe", raw: " Alias.Example.org., alias.example.org, Other.example.net ", main: "panel.example.com", want: "alias.example.org,other.example.net"},
		{name: "scheme", raw: "https://alias.example.org", bad: true},
		{name: "port", raw: "alias.example.org:443", bad: true},
		{name: "slash", raw: "alias.example.org/path", bad: true},
		{name: "wildcard", raw: "*.example.org", bad: true},
		{name: "internal whitespace", raw: "alias. example.org", bad: true},
		{name: "ip", raw: "192.0.2.1", bad: true},
		{name: "no dot", raw: "localhost", bad: true},
		{name: "invalid hostname", raw: "-bad.example.org", bad: true},
		{name: "main hostname", raw: "PANEL.example.com.", main: "panel.example.com", bad: true},
		{name: "more than five", raw: "a.example.org,b.example.org,c.example.org,d.example.org,e.example.org,f.example.org", bad: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizePanelExtraHostnames(tt.raw, tt.main)
			if tt.bad && err == nil {
				t.Fatalf("expected error, got %q", got)
			}
			if !tt.bad && (err != nil || got != tt.want) {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
	longNames := make([]string, 0, 5)
	for _, first := range []string{"a", "b", "c", "d", "e"} {
		label := first + strings.Repeat("a", 62)
		longNames = append(longNames, label+"."+strings.Repeat("b", 63)+"."+strings.Repeat("c", 63)+"."+strings.Repeat("d", 61))
	}
	if _, err := NormalizePanelExtraHostnames(strings.Join(longNames, ","), "main.example.org"); err == nil {
		t.Fatal("expected error for a normalized value longer than 1024 characters")
	}

}
