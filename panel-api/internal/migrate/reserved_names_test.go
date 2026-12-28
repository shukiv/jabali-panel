package migrate

import "testing"

// A source account named like a server group is a real customer: the source
// filter keeps it (the destination create refuses the name loudly).
func TestIsReservedAccountKeepsSourceCustomersWithServerGroupNames(t *testing.T) {
	for _, n := range []string{"staff", "ftp", "jabalishop"} {
		if IsReservedAccount(n) {
			t.Errorf("%q must not be skipped on a source server", n)
		}
	}
	if !IsReservedAccount("root") {
		t.Error("root must stay skipped")
	}
}
