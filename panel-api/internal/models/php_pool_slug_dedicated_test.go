package models

import "testing"

func TestDedicatedPoolSlugAndSocket(t *testing.T) {
	const id = "01M8VP1FN0HDYMV0HQ2J5P7BQ0"
	if got, want := DedicatedPoolSlug("alice", "8.4", true, id), "alice-s01m8vp1fn0hdymv0hq2j5p7bq0"; got != want {
		t.Errorf("default slug = %q, want %q", got, want)
	}
	if got, want := DedicatedPoolSlug("alice", "8.2", false, id), "alice-php8.2-s01m8vp1fn0hdymv0hq2j5p7bq0"; got != want {
		t.Errorf("versioned slug = %q, want %q", got, want)
	}
	if got, want := DedicatedSocketPath("alice", "8.4", true, id), "/run/php/jabali-alice-s01m8vp1fn0hdymv0hq2j5p7bq0/fpm.sock"; got != want {
		t.Errorf("socket = %q, want %q", got, want)
	}
	// Longest legal username + versioned slug + dedicated tail stays under 108.
	long := "abcdefghijklmnopqrstuvwxyz012345"
	if got := DedicatedSocketPath(long, "10.10", false, id); got == "" {
		t.Errorf("a 32-char user's dedicated socket must still bind")
	}
}
