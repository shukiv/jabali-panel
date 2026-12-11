package commands

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The installer YAML holds the database and admin passwords. It sits in a
// staging folder every account can enter, so only its owner, the account the
// installer runs as, may read it.
func TestInstallerYAML_IsReadableOnlyByTheAccount(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	dir := t.TempDir()
	flarum := filepath.Join(dir, "flarum-install.yml")
	if err := writeFlarumInstallerYAML(flarumInstallReq{DBPassword: "db-pw", AdminPass: "admin-pw"}, flarum, "https://example.com", "localhost", uid, gid); err != nil {
		t.Fatal(err)
	}
	phpbb := filepath.Join(dir, "install-config.yml")
	if err := writePhpbbInstallerYAML(phpbbInstallReq{DBPassword: "db-pw", AdminPass: "admin-pw"}, phpbb, "/", 443, true, uid, gid); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{flarum, phpbb} {
		var st syscall.Stat_t
		if err := syscall.Lstat(p, &st); err != nil {
			t.Fatal(err)
		}
		if st.Mode&0o7777 != 0o600 || int(st.Uid) != uid || int(st.Gid) != gid {
			t.Errorf("%s: mode %o owner %d:%d, want 600 %d:%d", filepath.Base(p), st.Mode&0o7777, st.Uid, st.Gid, uid, gid)
		}
		if b, _ := os.ReadFile(p); !strings.Contains(string(b), "db-pw") {
			t.Errorf("%s does not hold the database password", filepath.Base(p))
		}
	}
}

// A staged secret is a new file: an existing path, a link included, is
// refused and left as it was.
func TestWriteStagedSecret_RefusesAnExistingPath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "secret.yml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	if err := writeStagedSecret(link, []byte("secret"), os.Getuid(), os.Getgid()); err == nil {
		t.Error("an existing path was written")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Errorf("the link's target was written: %q", b)
	}
}
