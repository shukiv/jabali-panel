package agentwire

import (
	"strings"
	"testing"
)

func TestIsAccountUsername(t *testing.T) {
	for _, ok := range []string{"a", "a-b", "_x", "a_b1", strings.Repeat("a", 32)} {
		if !IsAccountUsername(ok) {
			t.Errorf("IsAccountUsername(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "A", "-a", "1a", "a.b", "a/b", "a b", strings.Repeat("a", 33)} {
		if IsAccountUsername(bad) {
			t.Errorf("IsAccountUsername(%q) = true, want false", bad)
		}
	}
}

func TestIsPoolSlug(t *testing.T) {
	for _, ok := range []string{"a", "a-b", "a-php8.2", "a-b-php8.4", "a-php-x",
		// valid usernames, so valid slugs, though they look like a version suffix
		"a-php8", "a-phpx"} {
		if !IsPoolSlug(ok) {
			t.Errorf("IsPoolSlug(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "a-php8.2.1", "a-php.2", "-php8.2", "A-php8.2", "a-php8.2-"} {
		if IsPoolSlug(bad) {
			t.Errorf("IsPoolSlug(%q) = true, want false", bad)
		}
	}
}

func TestPoolSlugOwnedBy(t *testing.T) {
	cases := []struct {
		slug, user string
		want       bool
	}{
		{"a", "a", true},
		{"a-php8.2", "a", true},
		{"a-php-x", "a", false},
		{"a-phpx", "a", false},
		{"a-b", "a", false},
		{"a-b-php8.2", "a-b", true},
		{"a-b-php8.2", "a", false},
		{"a-php8.2.1", "a", false},
		{"a-php8", "a", false},
		{"", "", false},
	}
	for _, c := range cases {
		if got := PoolSlugOwnedBy(c.slug, c.user); got != c.want {
			t.Errorf("PoolSlugOwnedBy(%q, %q) = %v, want %v", c.slug, c.user, got, c.want)
		}
	}
}

func TestPoolSlugVersion(t *testing.T) {
	if v, ok := PoolSlugVersion("a-b-php8.12", "a-b"); !ok || v != "8.12" {
		t.Errorf("got %q, %v", v, ok)
	}
	for _, c := range [][2]string{{"a", "a"}, {"a-php-x", "a"}, {"a-b-php8.2", "a"}} {
		if v, ok := PoolSlugVersion(c[0], c[1]); ok {
			t.Errorf("PoolSlugVersion(%q, %q) = %q, want refused", c[0], c[1], v)
		}
	}
}

func TestReservedPoolSuffix(t *testing.T) {
	ulid := "01hz3x5k7m9n2p4q6r8s0t1v2w" // 26 chars of the dedicated-slug alphabet
	if len(ulid) != 26 {
		t.Fatalf("fixture ulid has %d chars", len(ulid))
	}
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"user with a dedicated tail", "a-s" + ulid, true},
		{"longer user", "bob-s" + ulid, true},
		{"bare tail with a leading underscore", "_-s" + ulid, true},
		{"25 chars", "a-s" + ulid[:25], false},
		{"27 chars", "a-s" + ulid + "0", false},
		{"uppercase ULID", "a-s" + strings.ToUpper(ulid), false},
		{"letter l", "a-s" + ulid[:25] + "l", false},
		{"letter o", "a-s" + ulid[:25] + "o", false},
		{"letter i", "a-s" + ulid[:25] + "i", false},
		{"letter u", "a-s" + ulid[:25] + "u", false},
		{"no -s", "a-x" + ulid, false},
		{"plain name", "alice", false},
		{"empty", "", false},
	}
	for _, c := range cases {
		if got := ReservedPoolSuffix(c.in); got != c.want {
			t.Errorf("%s: ReservedPoolSuffix(%q) = %v, want %v", c.name, c.in, got, c.want)
		}
	}
	// The name is still a valid account username: existing accounts keep parsing.
	if !IsAccountUsername("a-s" + ulid) {
		t.Errorf("IsAccountUsername must keep accepting a pool-shaped existing account")
	}
}
