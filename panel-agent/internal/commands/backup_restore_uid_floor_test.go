package commands

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// A lowered UID_MIN must not let a manifest uid land in the system range.
func TestRestoreSourceUID_FloorIsAtLeast1000(t *testing.T) {
	cases := []struct {
		name   string
		uidMin string
		uid    uint32
		upload bool
		want   uint32
	}{
		{"low UID_MIN, system-range uid refused", "500", 600, false, 0},
		{"low UID_MIN, uid 1000 kept", "500", 1000, false, 1000},
		{"high UID_MIN wins over the floor", "2000", 1500, false, 0},
		{"high UID_MIN, uid above it kept", "2000", 2500, false, 2500},
		{"upload never takes the manifest uid", "500", 1500, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setUIDMin(t, tc.uidMin)
			enf := restoreEnforcement{}
			if tc.upload {
				enf.Mode = restoreModeUpload
			}
			u := backup.ManifestUser{Username: "tenant", UIDAtSource: tc.uid}
			if got := restoreSourceUID(u, "tenant", enf); got != tc.want {
				t.Fatalf("restoreSourceUID = %d, want %d", got, tc.want)
			}
		})
	}
}
