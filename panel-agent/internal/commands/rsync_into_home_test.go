package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// The receiving side is asked to switch to the account, on its side only.
func TestRsyncIntoHome_ReceivesAsTheAccount(t *testing.T) {
	cmds := recordRestoreExec(t)
	if _, err := rsyncIntoHome(context.Background(), 1234, 5678, []string{"-aH", "--delete"}, "/staged/", "/home/alice/"); err != nil {
		t.Fatal(err)
	}
	got := strings.Fields((*cmds)[0])
	want := []string{"rsync", "-aH", "--delete", "--timeout=600", "--protect-args", "--rsh=env", "--remote-option=--copy-as=1234:5678", "/staged/", "env:/home/alice/"}
	if !slices.Equal(got, want) {
		t.Errorf("ran %q, want %q", got, want)
	}
}

func realRsync(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	prev, prevAs := execCommandContext, rsyncReceiverAs
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name != "rsync" {
			t.Fatalf("unexpected command %s %v", name, args)
		}
		return exec.CommandContext(ctx, name, args...)
	}
	// The test user can't switch users; the receiving side stays the test
	// user, started the same way.
	rsyncReceiverAs = func(int, int) []string { return nil }
	t.Cleanup(func() { execCommandContext, rsyncReceiverAs = prev, prevAs })
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

// A real copy: the backup is mirrored, hard links stay linked, and a link in
// the home where the backup has a directory is replaced by the directory,
// never written through.
func TestRsyncIntoHome_MirrorsWithoutWritingThroughALink(t *testing.T) {
	realRsync(t)
	src := filepath.Join(t.TempDir(), "staged") + "/"
	mustWrite(t, filepath.Join(src, "sub", "page.html"), "backup")
	mustWrite(t, filepath.Join(src, "a.txt"), "a")
	if err := os.Link(filepath.Join(src, "a.txt"), filepath.Join(src, "b.txt")); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "my home")
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "page.html"), "outside")
	mustWrite(t, filepath.Join(home, "extra.txt"), "added since")
	if err := os.Symlink(outside, filepath.Join(home, "sub")); err != nil {
		t.Fatal(err)
	}

	if err := readyForAccountCopy(home, home, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	out, err := rsyncIntoHome(context.Background(), os.Getuid(), os.Getgid(), []string{"-aH", "--delete", "--whole-file"}, src, home+"/")
	if err != nil {
		t.Fatalf("rsync: %v: %s", err, out)
	}
	if got := drRead(t, filepath.Join(outside, "page.html")); got != "outside" {
		t.Errorf("the copy wrote through the link: %q", got)
	}
	if fi, err := os.Lstat(filepath.Join(home, "sub")); err != nil || !fi.IsDir() {
		t.Errorf("sub is not the backup's directory: %v %v", fi, err)
	}
	if got := drRead(t, filepath.Join(home, "sub", "page.html")); got != "backup" {
		t.Errorf("sub/page.html = %q, want the backup's", got)
	}
	if _, err := os.Lstat(filepath.Join(home, "extra.txt")); err == nil {
		t.Error("--delete kept a file the backup doesn't hold")
	}
	if inode(t, filepath.Join(home, "a.txt")) != inode(t, filepath.Join(home, "b.txt")) {
		t.Error("hard links in the backup are no longer linked")
	}
}

func TestRsyncIntoHomeFromDir_UsesHeldDirectory(t *testing.T) {
	realRsync(t)
	parent := t.TempDir()
	src := filepath.Join(parent, "source")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(src, "a"), "OK")
	held, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := os.Rename(src, src+"-held"); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "a"), "SECRET")
	if err := os.Symlink(outside, src); err != nil {
		t.Fatal(err)
	}

	var gotArgs []string
	actualExec := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		gotArgs = append([]string{name}, args...)
		return actualExec(ctx, name, args...)
	}
	t.Cleanup(func() { execCommandContext = actualExec })
	dst := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := rsyncIntoHomeFromDir(context.Background(), os.Getuid(), os.Getgid(), []string{"-a"}, held, dst+"/")
	if err != nil {
		t.Fatalf("rsync: %v: %s", err, out)
	}
	if len(gotArgs) < 2 || gotArgs[len(gotArgs)-2] != "/proc/self/fd/3/" {
		t.Fatalf("source operand in argv %q, want /proc/self/fd/3/", gotArgs)
	}
	if got := drRead(t, filepath.Join(dst, "a")); got != "OK" {
		t.Errorf("copied source = %q, want held directory contents", got)
	}
	var copied strings.Builder
	if err := filepath.WalkDir(dst, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil {
			copied.Write(data)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(copied.String(), "SECRET") {
		t.Error("copied content from the replacement link")
	}
}

func TestReadyForAccountCopy(t *testing.T) {
	// A missing home is created, the account's, 0700 until the copy gives
	// it the backup's mode.
	home := filepath.Join(t.TempDir(), "alice")
	if err := readyForAccountCopy(home, home, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(home); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("home %v %v, want a 0700 directory", fi, err)
	}
	// A link in place of the home, or of the folder, is never followed.
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "bob")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := readyForAccountCopy(link, link, os.Getuid(), os.Getgid()); err == nil {
		t.Error("a home that is a link was accepted")
	}
	if err := os.Symlink(target, filepath.Join(home, "domains")); err != nil {
		t.Fatal(err)
	}
	if err := readyForAccountCopy(home, filepath.Join(home, "domains", "a.test"), os.Getuid(), os.Getgid()); err == nil {
		t.Error("a folder reached through a link was accepted")
	}
	// A folder outside the home is refused.
	if err := readyForAccountCopy(home, target, os.Getuid(), os.Getgid()); err == nil {
		t.Error("a folder outside the home was accepted")
	}
}
