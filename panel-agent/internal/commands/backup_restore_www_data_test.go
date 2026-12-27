package commands

import (
	"strings"
	"testing"
)

// A recreated account is never put in the shared web server group (#430):
// docroots and homes are group www-data, so a member reads every account's files.
func TestApplyAccountRestore_UseraddHasNoWebServerGroup(t *testing.T) {
	for _, enf := range []restoreEnforcement{{}, {Mode: restoreModeUpload}} {
		got := useraddArgs(t, 5000, enf)
		if strings.Contains(got, "www-data") {
			t.Errorf("useradd adds the account to the web server group: %q", got)
		}
		if !strings.Contains(got, "--user-group") {
			t.Errorf("useradd lost --user-group: %q", got)
		}
	}
}

func TestPlanMembershipRestores_NeverAddsToWebServerGroup(t *testing.T) {
	exists := func(n string) bool { return n == "www-data" || n == "alice" || n == "jabali" }

	adds, warnings := planMembershipRestores([]wantedGroup{{name: "www-data", members: []string{"alice"}}}, exists, exists)
	if len(adds) != 0 {
		t.Fatalf("adds = %+v, want none", adds)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], `"alice"`) || !strings.Contains(warnings[0], `"www-data"`) {
		t.Fatalf("want one warning naming member and group, got %q", warnings)
	}

	// The member install.sh itself adds is still restored.
	adds, warnings = planMembershipRestores([]wantedGroup{{name: "www-data", members: []string{"jabali", "alice"}}}, exists, exists)
	if len(adds) != 1 || adds[0] != (membershipAdd{group: "www-data", member: "jabali"}) {
		t.Fatalf("adds = %+v, want only www-data/jabali", adds)
	}
	if len(warnings) != 1 {
		t.Fatalf("want one warning (alice), got %q", warnings)
	}
}
