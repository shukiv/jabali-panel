package commands

import (
	"os"
	"path/filepath"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/fsperm"
	"golang.org/x/sys/unix"
)

// TestDockerAppVolumeChownPreservesLinks checks that links retain their targets
// and are handled as links during recursive ownership changes.
func TestDockerAppVolumeChownPreservesLinks(t *testing.T) {
	vol := t.TempDir()
	outside := t.TempDir()

	// A sensitive host file outside the volume.
	victim := filepath.Join(outside, "shadow")
	if err := os.WriteFile(victim, []byte("root:x:0:0"), 0o600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := unix.Chown(victim, 65534, 65534); err != nil {
			t.Fatalf("set fixture ownership: %v", err)
		}
	}
	// A link inside the volume points to the file outside the volume.
	if err := os.Symlink(victim, filepath.Join(vol, "evil")); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := unix.Lchown(filepath.Join(vol, "evil"), 65533, 65533); err != nil {
			t.Fatalf("set link fixture ownership: %v", err)
		}
	}
	// A symlinked directory pointing outside the volume.
	if err := os.Symlink(outside, filepath.Join(vol, "evildir")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vol, "real.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Re-own from the trusted parent. ChownTree applies ownership to the link
	// itself and never resolves its target.
	if err := fsperm.ChownTree(filepath.Dir(vol), vol, os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("ChownTree: %v", err)
	}

	// The symlink must still be a symlink (not replaced/followed) and its
	// target file must still exist with its original mode (not descended into).
	fi, err := os.Lstat(filepath.Join(vol, "evil"))
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("evil should remain a symlink: %v mode=%v", err, fi.Mode())
	}
	if os.Geteuid() == 0 {
		var linkStat unix.Stat_t
		if err := unix.Lstat(filepath.Join(vol, "evil"), &linkStat); err != nil {
			t.Fatal(err)
		}
		if int(linkStat.Uid) != os.Getuid() || int(linkStat.Gid) != os.Getgid() {
			t.Errorf("symlink owner = %d:%d, want %d:%d", linkStat.Uid, linkStat.Gid, os.Getuid(), os.Getgid())
		}
	}
	vi, err := os.Stat(victim)
	if err != nil {
		t.Fatal(err)
	}
	if vi.Mode().Perm() != 0o600 {
		t.Errorf("victim mode changed to %v — walk dereferenced the symlink", vi.Mode().Perm())
	}
	if os.Geteuid() == 0 {
		var victimStat unix.Stat_t
		if err := unix.Stat(victim, &victimStat); err != nil {
			t.Fatal(err)
		}
		if victimStat.Uid != 65534 || victimStat.Gid != 65534 {
			t.Errorf("target owner = %d:%d, want 65534:65534", victimStat.Uid, victimStat.Gid)
		}
	}
}

func TestDockerAppVolumeChownRejectsLinkedRoot(t *testing.T) {
	anchor := t.TempDir()
	outside := t.TempDir()
	root := filepath.Join(anchor, "volume")
	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}
	if err := fsperm.ChownTree(anchor, root, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("ChownTree accepted a link as the volume root")
	}
}
