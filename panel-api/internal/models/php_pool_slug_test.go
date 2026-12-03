package models

import (
	"strings"
	"testing"
)

func TestPoolSlug(t *testing.T) {
	cases := []struct {
		user, ver string
		isDefault bool
		wantSlug  string
		wantSock  string
	}{
		{"alice", "8.4", true, "alice", "/run/php/jabali-alice/fpm.sock"},
		{"alice", "8.2", false, "alice-php8.2", "/run/php/jabali-alice-php8.2/fpm.sock"},
		{"bob_1", "7.4", false, "bob_1-php7.4", "/run/php/jabali-bob_1-php7.4/fpm.sock"},
	}
	for _, c := range cases {
		if got := PoolSlug(c.user, c.ver, c.isDefault); got != c.wantSlug {
			t.Errorf("PoolSlug(%q,%q,%v) = %q, want %q", c.user, c.ver, c.isDefault, got, c.wantSlug)
		}
		if got := PoolSocketPath(c.user, c.ver, c.isDefault); got != c.wantSock {
			t.Errorf("PoolSocketPath(%q,%q,%v) = %q, want %q", c.user, c.ver, c.isDefault, got, c.wantSock)
		}
	}
}

// GH #2680: a bound domain's own pool socket, the same path the agent renders.
func TestPoolSiteSocketPath(t *testing.T) {
	const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	if got := PoolSiteSocketPath("alice", "8.4", true, id); got != "/run/php/jabali-alice/s-01arz3ndektsv4rrffq69g5fav.sock" {
		t.Errorf("default pool site socket = %q", got)
	}
	if got := PoolSiteSocketPath("alice", "8.2", false, id); got != "/run/php/jabali-alice-php8.2/s-01arz3ndektsv4rrffq69g5fav.sock" {
		t.Errorf("versioned pool site socket = %q", got)
	}
	// A socket path of 108 bytes or more cannot bind: no site socket for it.
	if got := PoolSiteSocketPath("alice", strings.Repeat("9", 50)+".1", false, id); got != "" {
		t.Errorf("over-long site socket must be empty, got %q", got)
	}
}
