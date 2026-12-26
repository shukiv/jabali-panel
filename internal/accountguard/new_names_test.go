package accountguard

import "testing"

func TestIsReservedNewAccountName(t *testing.T) {
	for _, n := range []string{"pma", "PMA", "docker", "dockremap", "ftp", "jabali-sockets", "jabali_x", "jabalifoo", "jabalihosted", "kvm", "sudo", "staff", "redis"} {
		if !IsReservedNewAccountName(n) {
			t.Errorf("%q should be reserved for new accounts", n)
		}
	}
	for _, n := range []string{"alice", "jab", "jabal", "mtest15", "pmax", "xdocker", ""} {
		if IsReservedNewAccountName(n) {
			t.Errorf("%q should be allowed", n)
		}
	}
}

// The existing-account guard must not widen: an account created before a name
// became reserved keeps its SSH, containment and delete operations.
func TestIsReservedAccountUnchangedForExistingAccounts(t *testing.T) {
	for _, n := range []string{"pma", "docker", "staff", "ftp", "kvm", "jabalix", "jabali_x"} {
		if IsReservedAccount(n) {
			t.Errorf("%q must stay manageable as an existing account", n)
		}
	}
	for _, n := range []string{"root", "redis", "jabali", "jabalihosted", "systemd-foo"} {
		if !IsReservedAccount(n) {
			t.Errorf("%q must stay reserved", n)
		}
	}
}

func TestSystemFPMSlugsAreReservedForNewAccounts(t *testing.T) {
	if len(SystemFPMSlugs()) == 0 {
		t.Fatal("no system slugs")
	}
	for _, s := range SystemFPMSlugs() {
		if !IsSystemFPMSlug(s) || !IsReservedNewAccountName(s) {
			t.Errorf("system slug %q not reserved", s)
		}
	}
}
