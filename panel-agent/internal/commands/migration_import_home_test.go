package commands

import (
	"slices"
	"testing"
)

func TestMigrationImportHomeRsyncArgsNeverDelete(t *testing.T) {
	for _, destSubpath := range []string{"", "domains/example.com/public_html"} {
		t.Run(map[bool]string{true: "home", false: "subpath"}[destSubpath == ""], func(t *testing.T) {
			args := migrationImportHomeRsyncArgs(migrationImportHomeParams{DestSubpath: destSubpath})
			if slices.Contains(args, "--delete-after") {
				t.Fatalf("rsync args contain --delete-after: %v", args)
			}
		})
	}
}
