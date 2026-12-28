package agentwire

import (
	"strings"
	"testing"
)

func TestUserSliceName(t *testing.T) {
	cases := map[string]string{
		"bob":   "jabali-user-bob.slice",
		"_x":    "jabali-user-_x.slice",
		"a_b1":  "jabali-user-a_b1.slice",
		"a-b":   `jabali-user-a\x2db.slice`,
		"a--b-": `jabali-user-a\x2d\x2db\x2d.slice`,
	}
	for u, want := range cases {
		got := UserSliceName(u)
		if got != want {
			t.Errorf("UserSliceName(%q) = %q, want %q", u, got, want)
		}
		back, ok := ParseUserSliceName(got)
		if !ok || back != u {
			t.Errorf("round trip %q: got %q ok=%v", u, back, ok)
		}
	}
}

func TestParseUserSliceNameRejects(t *testing.T) {
	for _, n := range []string{
		"jabali-user-a-b.slice",
		`jabali-user-a\x2fb.slice`,
		"jabali-user-.slice",
		"jabali-user-bob.service",
		"user-bob.slice",
		"jabali-user-A.slice",
		"jabali-user-" + strings.Repeat("a", 33) + ".slice",
		"jabali-user-../x.slice",
		"jabali-user-.slice"[:len("jabali-user-.slic")],
		"",
	} {
		if u, ok := ParseUserSliceName(n); ok {
			t.Errorf("ParseUserSliceName(%q) = %q, want ok=false", n, u)
		}
	}
}
