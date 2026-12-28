package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteLastBuiltSHAFileUsesNewPathAndIgnoresOldTempSymlink(t *testing.T) {
	root := t.TempDir()
	newDir := filepath.Join(root, "var", "lib", "jabali-build")
	path := filepath.Join(newDir, "last-built-sha")
	outside := filepath.Join(t.TempDir(), "outside")
	oldDir := filepath.Join(root, "var", "lib", "jabali-panel")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(oldDir, "last-built-sha.tmp")); err != nil {
		t.Fatal(err)
	}

	if err := writeLastBuiltSHAFile(path, "abc123"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "abc123\n" {
		t.Fatalf("marker = %q, want %q", got, "abc123\n")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if gotMode := info.Mode().Perm(); gotMode != 0o644 {
		t.Fatalf("marker mode = %04o, want 0644", gotMode)
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatalf("old-path temporary symlink target exists or could not be checked: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(oldDir, "last-built-sha")); !os.IsNotExist(err) {
		t.Fatalf("old marker path was written: %v", err)
	}
}

func TestUpdateInstallBuiltBinaryDoesNotMarkAfterInstallFailure(t *testing.T) {
	root := t.TempDir()
	staged := filepath.Join(root, "jabali-panel.new")
	if err := os.WriteFile(staged, []byte("built"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "panel-api-bin")
	writeMarker := func(name, sha string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(sha), 0o600); err != nil {
			t.Errorf("write marker: %v", err)
		}
	}
	installErr := errors.New("simulated install failure")
	run := func(_, _ string, _ ...string) error { return installErr }

	err := installBuiltBinary(staged, filepath.Join(root, "jabali-panel"), "panel-api-bin", "inputs", run, writeMarker)
	if !errors.Is(err, installErr) {
		t.Fatalf("installBuiltBinary error = %v, want %v", err, installErr)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("marker exists after failed install: %v", err)
	}
}
