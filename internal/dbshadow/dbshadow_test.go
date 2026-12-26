package dbshadow

import (
	"strings"
	"testing"
)

func TestMysqladminUser(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"alice", "alice_mysqladmin", true},
		{"a1_b2", "a1_b2_mysqladmin", true},
		{"claude-uitest", "claude-uitest_mysqladmin", true},
		{"_svc", "", false}, // a legal panel username, never a shadow
		{"Alice", "", false},
		{"", "", false},
		{"a234567890123456789012345678901b", "a234567890123456789012345678901b_mysqladmin", true}, // 32 chars
		{"a2345678901234567890123456789012x", "", false},                                          // 33 chars
	}
	for _, c := range cases {
		got, ok := MysqladminUser(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("MysqladminUser(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestScopedLoadUser(t *testing.T) {
	for _, db := range []string{"alice_wp", "_x_shop"} {
		if got := ScopedLoadUser(db); got != "jb_s_"+db || !ScopedLoadName.MatchString(got) {
			t.Fatalf("ScopedLoadUser(%q) = %q", db, got)
		}
	}
	if !ScopedLoadName.MatchString("jb_s_1x") {
		t.Error("jb_s_1x does not match the load-account rule")
	}
	for _, bad := range []string{"jb_s_", "jb_s_a'b", "alice_wp", "jb_s_" + strings.Repeat("a", 65), "jb_s_a b", "jb_s_a;b"} {
		if ScopedLoadName.MatchString(bad) {
			t.Errorf("%q matches the load-account rule", bad)
		}
	}
}
