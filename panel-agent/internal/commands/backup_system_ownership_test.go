package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemapID(t *testing.T) {
	srcIDToName := map[int]string{996: "jabali", 990: "jabali-mail", 0: "root"}
	localNameToID := map[string]int{"jabali": 997, "jabali-mail": 990, "root": 0}
	tests := []struct {
		name    string
		src     int
		wantID  int
		wantHit bool
	}{
		{"jabali shifted 996→997", 996, 997, true},
		{"jabali-mail same id 990", 990, 0, false}, // local == src → no change
		{"root stable 0", 0, 0, false},             // local == src → no change
		{"unknown source id", 1234, 0, false},      // not in os_users.json → leave
		{"src name absent locally", 995, 0, false}, // 995 not mapped → leave
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotID, gotHit := remapID(tt.src, srcIDToName, localNameToID)
			if gotHit != tt.wantHit || (gotHit && gotID != tt.wantID) {
				t.Errorf("remapID(%d) = (%d,%v), want (%d,%v)", tt.src, gotID, gotHit, tt.wantID, tt.wantHit)
			}
		})
	}
}

// A link inside the panel-config tree that points outside must not be followed:
// the entries it points at are not visited. The source says the test user's
// uid belongs to "root", so every visited entry needs a chown to uid 0, which
// an unprivileged run refuses and reports by path.
func TestNormalizePanelConfigOwnership_DoesNotFollowLinks(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs an unprivileged user so the chown to root is refused and reported")
	}
	stage := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stage, "os_users"), 0o755); err != nil {
		t.Fatal(err)
	}
	bundle := osUsersBundle{Passwd: []string{fmt.Sprintf("root:x:%d:0:root:/root:/bin/bash", os.Getuid())}}
	raw, _ := json.Marshal(bundle)
	if err := os.WriteFile(filepath.Join(stage, "os_users", "os_users.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	target := filepath.Join(base, "jabali-panel")
	outside := filepath.Join(t.TempDir(), "outside")
	for _, d := range []string{target, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(target, "keep.conf"), filepath.Join(outside, "secret")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(target, "link")); err != nil {
		t.Fatal(err)
	}

	_, warnings := normalizePanelConfigOwnership(stage, target)
	all := strings.Join(warnings, "\n")
	if !strings.Contains(all, "keep.conf") {
		t.Errorf("an entry of the tree was not visited: %q", all)
	}
	if strings.Contains(all, "secret") {
		t.Errorf("a link was followed out of the tree: %q", all)
	}
}
