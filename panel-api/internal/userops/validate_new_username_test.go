package userops

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateNewUsername(t *testing.T) {
	const poolName = "bob-s01hv3k8n5q7r2m4t6w9x0y1z2a"
	for _, tc := range []struct {
		name    string
		in      string
		wantErr bool
		reserve bool // wants ErrReservedPoolSuffix
	}{
		{"plain", "alice", false, false},
		{"dash", "my-site", false, false},
		{"leading underscore", "_svc", false, false},
		{"digits", "web01", false, false},
		{"max length", strings.Repeat("a", 32), false, false},
		{"empty", "", true, false},
		{"uppercase", "Alice", true, false},
		{"too long", strings.Repeat("a", 33), true, false},
		{"leading digit", "1abc", true, false},
		{"space", "a b", true, false},
		{"reserved system account", "root", true, false},
		{"reserved systemd prefix", "systemd-foo", true, false},
		{"pool slug shape", poolName, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateNewUsername(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateNewUsername(%q) = %v, wantErr %v", tc.in, err, tc.wantErr)
			}
			if err == nil {
				return
			}
			if !errors.Is(err, ErrInvalidUsername) {
				t.Errorf("error %v does not wrap ErrInvalidUsername", err)
			}
			if got := errors.Is(err, ErrReservedPoolSuffix); got != tc.reserve {
				t.Errorf("errors.Is(ErrReservedPoolSuffix) = %v, want %v", got, tc.reserve)
			}
		})
	}
}
