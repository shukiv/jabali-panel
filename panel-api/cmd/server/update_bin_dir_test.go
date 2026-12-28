package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPrepareRootBinDir(t *testing.T) {
	originalFchown, originalFchmod := binDirFchown, binDirFchmod
	binDirFchown = func(int, int, int) error { return nil }
	binDirFchmod = func(int, uint32) error { return nil }
	t.Cleanup(func() { binDirFchown, binDirFchmod = originalFchown, originalFchmod })

	t.Run("replaces symlink without touching target", func(t *testing.T) {
		repo := t.TempDir()
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "x.new"), []byte("kept"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(repo, "bin")); err != nil {
			t.Fatal(err)
		}

		if err := prepareRootBinDir(filepath.Join(repo, "bin")); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(filepath.Join(repo, "bin"))
		if err != nil || !info.IsDir() {
			t.Fatalf("bin is not a real directory: info=%v err=%v", info, err)
		}
		if got, err := os.ReadFile(filepath.Join(outside, "x.new")); err != nil || string(got) != "kept" {
			t.Fatalf("outside target changed: got %q, err %v", got, err)
		}
	})

	t.Run("removes files and symlinks by descriptor", func(t *testing.T) {
		repo := t.TempDir()
		bin := filepath.Join(repo, "bin")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(repo, "outside")
		if err := os.WriteFile(outside, []byte("kept"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, "jabali-agent.new"), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(bin, "jabali-panel.new")); err != nil {
			t.Fatal(err)
		}

		if err := prepareRootBinDir(bin); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"jabali-agent.new", "jabali-panel.new"} {
			if _, err := os.Lstat(filepath.Join(bin, name)); !os.IsNotExist(err) {
				t.Errorf("%s remains: %v", name, err)
			}
		}
		if got, err := os.ReadFile(outside); err != nil || string(got) != "kept" {
			t.Fatalf("outside file changed: got %q, err %v", got, err)
		}
	})

	t.Run("refuses subdirectories", func(t *testing.T) {
		bin := filepath.Join(t.TempDir(), "bin")
		if err := os.Mkdir(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		subdir := filepath.Join(bin, "unexpected")
		if err := os.Mkdir(subdir, 0o755); err != nil {
			t.Fatal(err)
		}
		stale := filepath.Join(bin, "stale.new")
		if err := os.WriteFile(stale, []byte("kept"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := prepareRootBinDir(bin); err == nil {
			t.Fatal("expected an error for a directory entry")
		}
		if info, err := os.Stat(subdir); err != nil || !info.IsDir() {
			t.Fatalf("subdirectory was removed: info=%v err=%v", info, err)
		}
		if got, err := os.ReadFile(stale); err != nil || string(got) != "kept" {
			t.Fatalf("entry removed before directory error: got %q, err %v", got, err)
		}
	})

	t.Run("sets ownership and mode through held descriptor", func(t *testing.T) {
		oldFchown, oldFchmod := binDirFchown, binDirFchmod
		t.Cleanup(func() { binDirFchown, binDirFchmod = oldFchown, oldFchmod })
		var gotUID, gotGID, gotMode int
		var gotChownFD, gotChmodFD int
		binDirFchown = func(fd, uid, gid int) error {
			gotChownFD, gotUID, gotGID = fd, uid, gid
			return nil
		}
		binDirFchmod = func(fd int, mode uint32) error {
			gotChmodFD, gotMode = fd, int(mode)
			return nil
		}
		if err := prepareRootBinDir(filepath.Join(t.TempDir(), "bin")); err != nil {
			t.Fatal(err)
		}
		if gotUID != 0 || gotGID != 0 || gotMode != 0o755 {
			t.Fatalf("hooks got chown(%d, %d), chmod(%#o)", gotUID, gotGID, gotMode)
		}
		if gotChownFD < 0 || gotChmodFD != gotChownFD {
			t.Fatalf("hooks did not use the same held descriptor: chown fd %d, chmod fd %d", gotChownFD, gotChmodFD)
		}
		if err := unix.Fstat(gotChownFD, &unix.Stat_t{}); err == nil {
			t.Fatal("directory descriptor remained open after prepareRootBinDir")
		}
	})

	t.Run("creates missing directory", func(t *testing.T) {
		bin := filepath.Join(t.TempDir(), "bin")
		if err := prepareRootBinDir(bin); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(bin)
		if err != nil || !info.IsDir() {
			t.Fatalf("bin was not created: info=%v err=%v", info, err)
		}
	})
}
