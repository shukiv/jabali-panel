package fsperm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// OpenDirUnder (GH #2303): a restore writes a domain's files only into a
// folder reached from the account's home without following a link.
func TestOpenDirUnder(t *testing.T) {
	home := t.TempDir()
	elsewhere := t.TempDir()
	real := filepath.Join(home, "domains", "real.example")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(home, "domains", "link.example")); err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Getuid(), os.Getgid()

	f, err := OpenDirUnder(home, real, 0o750, uid, gid)
	if err != nil {
		t.Fatalf("real folder: %v", err)
	}
	if !sameFile(t, f, real) {
		t.Error("opened something other than the real folder")
	}
	f.Close()

	if f, err := OpenDirUnder(home, filepath.Join(home, "domains", "link.example"), 0o750, uid, gid); err == nil {
		f.Close()
		t.Fatal("a link in place of the folder was accepted")
	}
	if f, err := OpenDirUnder(home, elsewhere, 0o750, uid, gid); err == nil {
		f.Close()
		t.Error("a folder outside the anchor was accepted")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("something was created behind the link: %v", entries)
	}
}

// Missing folders on the way are created, with the mode and owner given.
func TestOpenDirUnder_CreatesMissing(t *testing.T) {
	home := t.TempDir()
	want := filepath.Join(home, "domains", "new.example")
	f, err := OpenDirUnder(home, want, 0o750, os.Getuid(), os.Getgid())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !sameFile(t, f, want) {
		t.Fatal("opened something other than the new folder")
	}
	for _, p := range []string{filepath.Join(home, "domains"), want} {
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() {
			t.Fatalf("%s: not created as a folder (%v)", p, err)
		}
		if st.Mode().Perm() != 0o750 {
			t.Errorf("%s: mode %v, want 0750", p, st.Mode().Perm())
		}
	}
}

func TestOpenDirUnder_InheritedSetgid(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, os.ModeSetgid|0o750); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(home, "new")
	f, err := OpenDirUnder(home, dst, 0o2750, os.Geteuid(), os.Getegid())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		t.Fatal(err)
	}
	if int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid() || st.Mode&0o7777 != 0o2750 {
		t.Errorf("created directory has %d:%d mode %#o", st.Uid, st.Gid, st.Mode&0o7777)
	}
}

func TestOpenDirUnder_RefusesSwappedDirectory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     os.FileMode
		uid      int
		withFile bool
	}{
		{"nonempty", 0o700, os.Geteuid(), true},
		{"wider-mode", 0o777, os.Geteuid(), false},
		{"other-owner", 0o700, 4242, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "other-owner" && os.Geteuid() != 0 {
				t.Skip("only root can give the substitute to another uid")
			}
			home := t.TempDir()
			sibling := filepath.Join(home, "sibling")
			if err := os.Mkdir(sibling, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.withFile {
				write(t, filepath.Join(sibling, "keep"))
			}
			if err := os.Chmod(sibling, tc.mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(sibling, tc.uid, os.Getegid()); err != nil {
				t.Fatal(err)
			}
			prev := afterMkdir
			t.Cleanup(func() { afterMkdir = prev })
			afterMkdir = func(parent int, name string) {
				if err := unix.Renameat(parent, name, parent, "aside"); err != nil {
					t.Fatal(err)
				}
				if err := unix.Renameat(parent, "sibling", parent, name); err != nil {
					t.Fatal(err)
				}
			}
			dst := filepath.Join(home, "new")
			f, err := OpenDirUnder(home, dst, 0o750, os.Geteuid(), os.Getegid())
			if f != nil {
				f.Close()
			}
			if !errors.Is(err, unix.EXDEV) {
				t.Errorf("swapped directory: got %v, want EXDEV", err)
			}
			var st unix.Stat_t
			if err := unix.Lstat(dst, &st); err != nil {
				t.Fatal(err)
			}
			if int(st.Uid) != tc.uid || int(st.Gid) != os.Getegid() || st.Mode&0o7777 != uint32(tc.mode) {
				t.Errorf("substitute changed to %d:%d mode %#o", st.Uid, st.Gid, st.Mode&0o7777)
			}
		})
	}
}

func TestOpenDirUnder_RemovesDirectoryOnChownFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can change ownership to another uid")
	}
	home := t.TempDir()
	dst := filepath.Join(home, "new")
	f, err := OpenDirUnder(home, dst, 0o750, 0, os.Getegid())
	if f != nil {
		f.Close()
	}
	if !errors.Is(err, unix.EPERM) {
		t.Errorf("chown to root: got %v, want EPERM", err)
	}
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("failed chown left a directory: %v", err)
	}
}

// A link higher up the path is refused the same way.
func TestOpenDirUnder_LinkInTheMiddle(t *testing.T) {
	home := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(home, "domains")); err != nil {
		t.Fatal(err)
	}
	if f, err := OpenDirUnder(home, filepath.Join(home, "domains", "real.example"), 0o750, os.Getuid(), os.Getgid()); err == nil {
		f.Close()
		t.Fatal("link in the middle of the path was accepted")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Errorf("something was created behind the link: %v", entries)
	}
}

func sameFile(t *testing.T, f *os.File, path string) bool {
	t.Helper()
	a, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(a, b)
}
