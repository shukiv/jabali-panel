package emailaddr

import (
	"strings"
	"testing"
)

func TestFullyQualified(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"admin@pickinteri-jabali", false},
		{"admin@host", false},
		{"a@b.co", true},
		{"a@b.c", false},
		{"a@xn--p1ai", false}, // no dot before the TLD
		{"a@example.xn--p1ai", true},
		{"a@b.co.", false},
		{"a b@example.com", false},
		{"a@exa mple.com", false},
		{" a@example.com", false},
		{"a@example.com ", false},
		{"", false},
		{"@example.com", false},
		{"admin+tag@sub.example.com", true},
	} {
		if got := FullyQualified(tc.in); got != tc.want {
			t.Errorf("FullyQualified(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestNotFullyQualifiedError(t *testing.T) {
	got := NotFullyQualifiedError("admin@host").Error()
	if !strings.Contains(got, `"admin@host"`) || !strings.Contains(got, "Server Settings → General") {
		t.Errorf("unexpected text: %s", got)
	}
}
