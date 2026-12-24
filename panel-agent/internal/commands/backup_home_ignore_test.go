package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The per-account ~/.backupignore (GH #454) is tenant-writable and the backup
// agent runs as root, so restic gets a root-owned copy, never the tenant's path.
func TestBackupIgnoreCopy(t *testing.T) {
	home := t.TempDir()
	p := filepath.Join(home, BackupIgnoreFile)

	if got, ok := copyHomeBackupIgnore(home); ok {
		t.Fatalf("absent: got (%q,%v)", got, ok)
	}

	// Regular file: the COPY is returned, with $ doubled.
	if err := os.WriteFile(p, []byte("cache/\n$SECRET_NAME\n*.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok := copyHomeBackupIgnore(home)
	if !ok {
		t.Fatal("regular file refused")
	}
	defer os.Remove(got)
	if got == p {
		t.Fatal("restic would read the tenant's own path")
	}
	if fi, err := os.Stat(got); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("copy mode: %v %v", fi, err)
	}
	b, _ := os.ReadFile(got)
	if string(b) != "cache/\n$$SECRET_NAME\n*.log\n" {
		t.Errorf("copy content %q", b)
	}

	// Symlink: ignored, its target is never read.
	os.Remove(p)
	target := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(target, []byte("TOPSECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	if got, ok := copyHomeBackupIgnore(home); ok {
		os.Remove(got)
		t.Error("symlink .backupignore must be ignored")
	}
	os.Remove(p)

	// Oversize: skipped.
	if err := os.WriteFile(p, make([]byte, 256*1024+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, ok := copyHomeBackupIgnore(home); ok {
		os.Remove(got)
		t.Error("oversized .backupignore must be skipped")
	}
	os.Remove(p)

	// UTF-16 (either order) and NUL bytes: restic would decode them before
	// expanding variables, so they are skipped. A UTF-8 BOM is stripped.
	for name, b := range map[string][]byte{
		"utf16le": {0xFF, 0xFE, '$', 0, 'X', 0},
		"utf16be": {0xFE, 0xFF, 0, '$', 0, 'X'},
		"nul":     []byte("a\x00b\n"),
		"badutf8": {'a', 0xC3, 0x28, '\n'},
	} {
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if got, ok := copyHomeBackupIgnore(home); ok {
			os.Remove(got)
			t.Errorf("%s .backupignore must be skipped", name)
		}
	}
	if err := os.WriteFile(p, append([]byte{0xEF, 0xBB, 0xBF}, "$A\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, ok := copyHomeBackupIgnore(home); !ok {
		t.Error("utf-8 BOM file refused")
	} else {
		if b, _ := os.ReadFile(got); string(b) != "$$A\n" {
			t.Errorf("BOM copy %q", b)
		}
		os.Remove(got)
	}
	os.Remove(p)

	// Directory: skipped.
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := copyHomeBackupIgnore(home); ok {
		os.Remove(got)
		t.Error("directory .backupignore must be skipped")
	}
}

func TestBackupIgnoreCopy_HandedToRestic(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, BackupIgnoreFile), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts, cleanup, err := buildHomeBackupOpts(home, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.ExcludeFile == "" || strings.HasPrefix(opts.ExcludeFile, home) {
		t.Fatalf("exclude file %q must be a copy outside the home", opts.ExcludeFile)
	}
	cleanup()
	if _, err := os.Stat(opts.ExcludeFile); !os.IsNotExist(err) {
		t.Error("copy not removed by cleanup")
	}
}
