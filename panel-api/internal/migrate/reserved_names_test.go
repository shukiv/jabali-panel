package migrate

import "testing"

// Imports and migration filters treat a name that cannot be given to a new
// account as needing a new name.
func TestIsReservedAccountRefusesServerNamesForImports(t *testing.T) {
	for _, n := range []string{"pma", "docker", "staff", "ftp", "jabalix"} {
		if !IsReservedAccount(n) {
			t.Errorf("%q must need a new name on import", n)
		}
	}
	if IsReservedAccount("alice") {
		t.Error("alice must be allowed")
	}
}
