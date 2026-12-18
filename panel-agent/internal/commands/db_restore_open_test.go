package commands

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

func TestOpenRestoreDump(t *testing.T) {
	t.Run("regular file", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "dump.sql")
		if err := os.WriteFile(path, []byte("dump contents"), 0o600); err != nil {
			t.Fatal(err)
		}
		scope := filesafe.NewScopeForTest("system", "system", root)
		f, err := openRestoreDump(scope, path)
		if err != nil {
			t.Fatalf("openRestoreDump: %v", err)
		}
		defer f.Close()
		got, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "dump contents" {
			t.Fatalf("contents = %q", got)
		}
	})

	t.Run("directory symlink", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "dump.sql"), []byte("outside"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "d")); err != nil {
			t.Fatal(err)
		}
		scope := filesafe.NewScopeForTest("system", "system", root)
		if f, err := openRestoreDump(scope, filepath.Join(root, "d", "dump.sql")); err == nil {
			_ = f.Close()
			t.Fatal("opened file through a directory symlink")
		}
	})

	t.Run("fifo returns promptly", func(t *testing.T) {
		root := t.TempDir()
		fifo := filepath.Join(root, "dump.sql")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		scope := filesafe.NewScopeForTest("system", "system", root)
		done := make(chan error, 1)
		go func() {
			f, err := openRestoreDump(scope, fifo)
			if f != nil {
				_ = f.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("FIFO was accepted")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("openRestoreDump blocked on FIFO")
		}
	})

	t.Run("leaf symlink", func(t *testing.T) {
		root := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside.sql")
		if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "dump.sql")); err != nil {
			t.Fatal(err)
		}
		scope := filesafe.NewScopeForTest("system", "system", root)
		if f, err := openRestoreDump(scope, filepath.Join(root, "dump.sql")); err == nil {
			_ = f.Close()
			t.Fatal("opened leaf symlink")
		}
	})

	t.Run("compat root symlink", func(t *testing.T) {
		base := t.TempDir()
		realRoot := filepath.Join(base, "real")
		legacyRoot := filepath.Join(base, "compat")
		if err := os.Mkdir(realRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realRoot, legacyRoot); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(legacyRoot, "dump.sql")
		if err := os.WriteFile(filepath.Join(realRoot, "dump.sql"), []byte("compat contents"), 0o600); err != nil {
			t.Fatal(err)
		}
		canonicalPath := canonicalizeRootPrefix(path, legacyRoot)
		scope := filesafe.NewScopeForTest("system", "system", realRoot)
		f, err := openRestoreDump(scope, canonicalPath)
		if err != nil {
			t.Fatalf("open compat-root dump: %v", err)
		}
		defer f.Close()
		got, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "compat contents" {
			t.Fatalf("contents = %q", got)
		}
	})
}
