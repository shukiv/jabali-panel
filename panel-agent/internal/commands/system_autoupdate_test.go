package commands

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteIfChangedWritesSystemdModeAndRepairsEqualContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unit.service")
	wrote, err := writeIfChanged(path, "[Unit]\n")
	if err != nil || !wrote {
		t.Fatalf("fresh write = %v, %v", wrote, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("fresh mode = %v, %v; want 0644", info, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	wrote, err = writeIfChanged(path, "[Unit]\n")
	if err != nil || wrote {
		t.Fatalf("equal-content repair = %v, %v; mode-only repair must not count as content change", wrote, err)
	}
	info, err = os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("repaired mode = %v, %v; want 0644", info, err)
	}
}

func TestAtomicWriteKeepsPrivateModeForSSHConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sshd.conf")
	if err := atomicWrite(path, "PasswordAuthentication no\n"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("ssh config mode = %v, %v; want 0600", info, err)
	}
}
