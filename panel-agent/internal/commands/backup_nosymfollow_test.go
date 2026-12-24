package commands

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// nsexecTestBinEnv lets the root-only integration test run its probes
// (/bin/cat, /usr/bin/readlink) through the real helper. The helper runs in
// a child process, this test binary started again as /proc/self/exe, so the
// allowed program cannot be set in the parent; the child reads it here. Only
// the test binary has this hook; the agent binary never reads the variable.
const nsexecTestBinEnv = "JABALI_TEST_NSEXEC_ALLOWED_BIN"

// nsexecTestHomeEnv sets the home parent the child accepts, so the test can
// root the helper under a parent that is a link. Same rules as above.
const nsexecTestHomeEnv = "JABALI_TEST_NSEXEC_HOME_ROOT"

// The runner starts /proc/self/exe backup-nsexec. In tests that is this
// binary: dispatch to the helper before the test framework runs anything.
func init() {
	if len(os.Args) > 1 && os.Args[1] == "backup-nsexec" {
		if b := os.Getenv(nsexecTestBinEnv); b != "" {
			nsexecAllowedBin = b
		}
		if h := os.Getenv(nsexecTestHomeEnv); h != "" {
			backupHomeRoot = h
		}
		os.Exit(RunBackupNSExec(os.Args[2:]))
	}
}

// --- runner -------------------------------------------------------------

// captureNSExecRun records the helper commands the runner builds and runs
// fake in place of each. Nothing is started, so the real exec seam is safe:
// the argv is then the runner's own, not the TestMain stub's.
func captureNSExecRun(t *testing.T, fake func(cmd *exec.Cmd) error) *[]*exec.Cmd {
	t.Helper()
	withRealExec(t)
	var got []*exec.Cmd
	prev := nsexecRun
	nsexecRun = func(cmd *exec.Cmd) error {
		got = append(got, cmd)
		if fake != nil {
			return fake(cmd)
		}
		return nil
	}
	t.Cleanup(func() { nsexecRun = prev })
	return &got
}

func TestNosymfollowRunner_ArgvSysProcAttrEnvStdin(t *testing.T) {
	cmds := captureNSExecRun(t, func(cmd *exec.Cmd) error {
		_, err := io.Copy(cmd.Stdout, cmd.Stdin)
		_, _ = io.WriteString(cmd.Stderr, "warn")
		return err
	})
	r := nosymfollowRunner("/home/alice")
	stdin := strings.NewReader("dump-bytes")
	out, errb, err := r.Run(context.Background(), "restic", []string{"backup", "--stdin"}, []string{"RESTIC_COMPRESSION=max"}, stdin)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if string(out) != "dump-bytes" || string(errb) != "warn" {
		t.Fatalf("stdout/stderr not plumbed: out=%q err=%q", out, errb)
	}
	if len(*cmds) != 1 {
		t.Fatalf("want 1 command, got %d", len(*cmds))
	}
	cmd := (*cmds)[0]
	wantArgs := []string{"/proc/self/exe", "backup-nsexec", "--root", "/home/alice", "--", "restic", "backup", "--stdin"}
	if cmd.Path != "/proc/self/exe" || !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("argv = %q (path %q), want %q", cmd.Args, cmd.Path, wantArgs)
	}
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.Unshareflags&syscall.CLONE_NEWNS == 0 {
		t.Fatalf("SysProcAttr must unshare the mount namespace, got %#v", cmd.SysProcAttr)
	}
	wantEnv := append(os.Environ(), "RESTIC_COMPRESSION=max")
	if !reflect.DeepEqual(cmd.Env, wantEnv) {
		t.Fatalf("env must be the agent's env plus the extra pairs")
	}
	if cmd.Stdin != stdin {
		t.Fatalf("stdin not passed through")
	}
	if cmd.Cancel == nil || cmd.WaitDelay != backup.CancelGrace {
		t.Fatalf("cancel must go through backup.StopGracefully")
	}
}

func TestNosymfollowRunner_NoExtraEnvInheritsAgentEnv(t *testing.T) {
	cmds := captureNSExecRun(t, nil)
	if _, _, err := nosymfollowRunner("/home/alice").Run(context.Background(), "restic", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if c := (*cmds)[0]; c.Env != nil || c.Stdin != nil {
		t.Fatalf("no env/stdin given: want inherited env and no stdin, got env=%d stdin=%v", len(c.Env), c.Stdin)
	}
}

func TestNosymfollowRunner_RunStream(t *testing.T) {
	cmds := captureNSExecRun(t, func(cmd *exec.Cmd) error {
		_, _ = io.WriteString(cmd.Stdout, "streamed")
		_, _ = io.WriteString(cmd.Stderr, "e")
		return nil
	})
	// Client.LsPaths streams through a Runner with this method.
	sr, ok := nosymfollowRunner("/home/alice").(interface {
		RunStream(ctx context.Context, name string, args []string, env []string, w io.Writer) ([]byte, error)
	})
	if !ok {
		t.Fatal("the runner must stream like backup's realRunner")
	}
	var w bytes.Buffer
	errb, err := sr.RunStream(context.Background(), "restic", []string{"ls"}, []string{"A=B"}, &w)
	if err != nil || w.String() != "streamed" || string(errb) != "e" {
		t.Fatalf("RunStream: err=%v out=%q stderr=%q", err, w.String(), errb)
	}
	cmd := (*cmds)[0]
	if cmd.Args[1] != "backup-nsexec" || cmd.Args[3] != "/home/alice" || cmd.SysProcAttr.Unshareflags&syscall.CLONE_NEWNS == 0 {
		t.Fatalf("RunStream must start the helper: %q", cmd.Args)
	}
}

// The client built for a stage runs restic only through the helper, rooted
// at the tree it backs up.
func TestNosymfollowClient_BackupRunsThroughHelper(t *testing.T) {
	cmds := captureNSExecRun(t, func(cmd *exec.Cmd) error {
		_, _ = io.WriteString(cmd.Stdout, `{"message_type":"summary","snapshot_id":"abcdef0123456789"}`+"\n")
		return nil
	})
	cfg := backup.ResticConfig{Repo: "/var/lib/jabali-backups/repo", PasswordFile: "/etc/jabali-panel/restic-repo.password"}
	sum, err := nosymfollowClient(cfg, "/home/alice").Backup(context.Background(), backup.BackupOpts{Paths: []string{"/home/alice"}})
	if err != nil || sum.SnapshotID != "abcdef0123456789" {
		t.Fatalf("Backup: %v %#v", err, sum)
	}
	got := (*cmds)[0].Args
	if !reflect.DeepEqual(got[:6], []string{"/proc/self/exe", "backup-nsexec", "--root", "/home/alice", "--", "restic"}) {
		t.Fatalf("restic did not go through the helper: %q", got)
	}
	if got[len(got)-1] != "/home/alice" {
		t.Fatalf("backup path = %q", got[len(got)-1])
	}
}

// --- helper: argv, root, program, sysctl, namespace ---------------------

type fakeFileInfo struct {
	mode fs.FileMode
}

func (f fakeFileInfo) Name() string       { return "x" }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeFileInfo) Sys() any           { return nil }

func fakeLstat(t *testing.T, mode fs.FileMode) {
	t.Helper()
	prev := nsexecLstat
	nsexecLstat = func(string) (fs.FileInfo, error) { return fakeFileInfo{mode: mode}, nil }
	t.Cleanup(func() { nsexecLstat = prev })
}

func TestNSExec_ValidateRoot(t *testing.T) {
	cases := []struct {
		root string
		mode fs.FileMode
		ok   bool
	}{
		{"/home/u", fs.ModeDir | 0o711, true},
		{dockerAppDataRoot + "/nextcloud", fs.ModeDir | 0o750, true},
		{"/home/u/x", fs.ModeDir, false},
		{"/etc", fs.ModeDir, false},
		{"/home/../etc", fs.ModeDir, false},
		{"/home/U$", fs.ModeDir, false},
		{"/home/u/", fs.ModeDir, false},
		{"home/u", fs.ModeDir, false},
		{"/home", fs.ModeDir, false},
		{dockerAppDataRoot + "/../x", fs.ModeDir, false},
		{dockerAppDataRoot + "/Bad", fs.ModeDir, false},
		{"/home/u", fs.ModeSymlink | 0o777, false},
		{"/home/u", 0o644, false},
	}
	for _, c := range cases {
		fakeLstat(t, c.mode)
		err := validateNSExecRoot(c.root)
		if (err == nil) != c.ok {
			t.Errorf("validateNSExecRoot(%q, mode %v) = %v, want ok=%v", c.root, c.mode, err, c.ok)
		}
	}
}

func TestNSExec_ParseArgs(t *testing.T) {
	root, bin, rest, err := parseNSExecArgs([]string{"--root", "/home/u", "--", "restic", "backup", "--json"})
	if err != nil || root != "/home/u" || bin != "restic" || !reflect.DeepEqual(rest, []string{"backup", "--json"}) {
		t.Fatalf("parse: %q %q %q %v", root, bin, rest, err)
	}
	if _, _, rest, err := parseNSExecArgs([]string{"--root", "/home/u", "--", "restic"}); err != nil || len(rest) != 0 {
		t.Fatalf("no program args: %q %v", rest, err)
	}
	for _, bad := range [][]string{
		nil,
		{"--root", "/home/u", "restic", "backup"},
		{"/home/u", "--", "restic"},
		{"--root=/home/u", "--", "restic"},
		{"--root", "/home/u", "--"},
		{"--root", "", "--", "restic"},
		{"--root", "/home/u", "--", ""},
		{"--root", "/home/u", "-x", "--", "restic"},
		{"-v", "--root", "/home/u", "--", "restic"},
	} {
		if _, _, _, err := parseNSExecArgs(bad); err == nil {
			t.Errorf("parseNSExecArgs(%q) accepted", bad)
		}
	}
}

// nsexecUnitSetup makes every check before the mount pass without root: euid
// 0, a fake root dir, protected_hardlinks=1 and the allowed program /bin/cat.
// The mount namespace paths are set so the namespace check REFUSES, which
// keeps a unit test, even one run as root, from ever reaching the mount.
func nsexecUnitSetup(t *testing.T) *bytes.Buffer {
	t.Helper()
	dir := t.TempDir()
	hl := filepath.Join(dir, "protected_hardlinks")
	if err := os.WriteFile(hl, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ns := filepath.Join(dir, "ns")
	if err := os.Symlink("mnt:[4026531841]", ns); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	prevEuid, prevHL, prevSelf, prevInit, prevBin, prevErr := nsexecGeteuid, nsexecHardlinksPath, nsexecSelfMountNS, nsexecInitMountNS, nsexecAllowedBin, nsexecStderr
	nsexecGeteuid = func() int { return 0 }
	nsexecHardlinksPath = hl
	nsexecSelfMountNS, nsexecInitMountNS = ns, ns
	nsexecAllowedBin = "/bin/cat"
	nsexecStderr = &stderr
	t.Cleanup(func() {
		nsexecGeteuid, nsexecHardlinksPath, nsexecSelfMountNS, nsexecInitMountNS, nsexecAllowedBin, nsexecStderr = prevEuid, prevHL, prevSelf, prevInit, prevBin, prevErr
	})
	fakeLstat(t, fs.ModeDir|0o711)
	return &stderr
}

func TestNSExec_RefusesWhenNotRoot(t *testing.T) {
	stderr := nsexecUnitSetup(t)
	nsexecGeteuid = func() int { return 1000 }
	if rc := RunBackupNSExec([]string{"--root", "/home/u", "--", "/bin/cat"}); rc != 1 {
		t.Fatalf("rc = %d, want 1", rc)
	}
	if !strings.HasPrefix(stderr.String(), "backup-nsexec: must run as root") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestNSExec_BadArgvExits2(t *testing.T) {
	for _, args := range [][]string{
		{"/home/u", "--", "/bin/cat"},
		{"--root", "/home/u", "/bin/cat"},
		{"--root=/home/u", "--", "/bin/cat"},
	} {
		stderr := nsexecUnitSetup(t)
		if rc := RunBackupNSExec(args); rc != 2 {
			t.Errorf("args %q: rc = %d, want 2", args, rc)
		}
		if !strings.HasPrefix(stderr.String(), "backup-nsexec: ") || strings.Count(stderr.String(), "\n") != 1 {
			t.Errorf("args %q: want one backup-nsexec: line, got %q", args, stderr.String())
		}
	}
}

func TestNSExec_RefusesOtherProgram(t *testing.T) {
	for _, bin := range []string{"/bin/sh", "sh", "/does/not/exist"} {
		stderr := nsexecUnitSetup(t)
		if rc := RunBackupNSExec([]string{"--root", "/home/u", "--", bin, "-c", "id"}); rc != 1 {
			t.Errorf("%s: rc = %d, want 1", bin, rc)
		}
		if !strings.HasPrefix(stderr.String(), "backup-nsexec: ") {
			t.Errorf("%s: stderr = %q", bin, stderr.String())
		}
	}
	nsexecUnitSetup(t)
	got, err := nsexecResolveBin("cat")
	want, _ := filepath.EvalSymlinks("/bin/cat")
	if err != nil || got != want {
		t.Fatalf("the allowed program through PATH: got %q, %v; want %q", got, err, want)
	}
}

// The production default allows restic and nothing else.
func TestNSExec_DefaultAllowsOnlyRestic(t *testing.T) {
	if nsexecAllowedBin != "restic" {
		t.Fatalf("nsexecAllowedBin = %q, want restic", nsexecAllowedBin)
	}
}

func TestNSExec_RefusesBadRoot(t *testing.T) {
	stderr := nsexecUnitSetup(t)
	if rc := RunBackupNSExec([]string{"--root", "/etc", "--", "/bin/cat"}); rc != 1 {
		t.Fatalf("rc = %d, want 1", rc)
	}
	if !strings.Contains(stderr.String(), "neither an account home") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	stderr = nsexecUnitSetup(t)
	fakeLstat(t, fs.ModeSymlink|0o777)
	if rc := RunBackupNSExec([]string{"--root", "/home/u", "--", "/bin/cat"}); rc != 1 || !strings.Contains(stderr.String(), "symlink") {
		t.Fatalf("symlink root: rc = %d, stderr = %q", rc, stderr.String())
	}
}

func TestNSExec_ProtectedHardlinks(t *testing.T) {
	dir := t.TempDir()
	write := func(name, v string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := checkProtectedHardlinks(write("one", "1\n")); err != nil {
		t.Errorf("1: %v", err)
	}
	for name, path := range map[string]string{
		"zero":    write("zero", "0\n"),
		"two":     write("two", "2\n"),
		"garbage": write("garbage", "yes\n"),
		"empty":   write("empty", ""),
		"missing": filepath.Join(dir, "absent"),
	} {
		err := checkProtectedHardlinks(path)
		if err == nil || !strings.HasPrefix(err.Error(), "fs.protected_hardlinks must be 1") {
			t.Errorf("%s: err = %v, want refusal", name, err)
		}
	}

	stderr := nsexecUnitSetup(t)
	nsexecHardlinksPath = write("off", "0\n")
	if rc := RunBackupNSExec([]string{"--root", "/home/u", "--", "/bin/cat"}); rc != 1 {
		t.Fatalf("rc = %d, want 1", rc)
	}
	if stderr.String() != "backup-nsexec: fs.protected_hardlinks must be 1\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

// A helper started without its own mount namespace must refuse before it
// mounts anything.
func TestNSExec_RefusesSharedMountNamespace(t *testing.T) {
	stderr := nsexecUnitSetup(t)
	if rc := RunBackupNSExec([]string{"--root", "/home/u", "--", "/bin/cat"}); rc != 1 {
		t.Fatalf("rc = %d, want 1", rc)
	}
	if !strings.Contains(stderr.String(), "not in a mount namespace of its own") {
		t.Fatalf("stderr = %q", stderr.String())
	}

	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.Symlink("mnt:[1]", a); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("mnt:[2]", b); err != nil {
		t.Fatal(err)
	}
	if err := checkOwnMountNS(a, b); err != nil {
		t.Fatalf("different namespaces: %v", err)
	}
	if err := checkOwnMountNS(a, filepath.Join(dir, "absent")); err == nil {
		t.Fatal("unreadable init namespace must refuse")
	}
}

func TestNSExec_MountAPIErrorENOSYS(t *testing.T) {
	err := mountAPIError("open_tree", "/home/u", syscall.ENOSYS)
	if err.Error() != "this kernel lacks the mount API needed for backups (Linux 5.14+)" {
		t.Fatalf("ENOSYS: %v", err)
	}
	if err := mountAPIError("move_mount", "/home/u", syscall.EPERM); !strings.Contains(err.Error(), "move_mount /home/u") {
		t.Fatalf("EPERM: %v", err)
	}
}

// --- mountinfo ----------------------------------------------------------

const miBase = "22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n" +
	"30 22 0:5 / /proc rw,nosuid,nodev,noexec shared:12 - proc proc rw\n"

func TestMountinfo_AcceptsRootAndSubmountsWithNosymfollow(t *testing.T) {
	mi := miBase +
		"90 22 8:1 /home/u /home/u rw,nosuid,nodev,nosymfollow,relatime - ext4 /dev/sda1 rw\n" +
		"91 90 0:40 / /home/u/sub rw,nosuid,nodev,nosymfollow - tmpfs tmpfs rw\n" +
		`92 90 0:41 / /home/u/a\040b rw,nosymfollow - tmpfs tmpfs rw` + "\n"
	if err := verifyNosymfollow([]byte(mi), 90); err != nil {
		t.Fatal(err)
	}
}

func TestMountinfo_RefusesSubmountWithoutNosymfollow(t *testing.T) {
	mi := miBase +
		"90 22 8:1 /home/u /home/u rw,nosymfollow - ext4 /dev/sda1 rw\n" +
		"91 90 0:40 / /home/u/sub rw,nosuid,nodev - tmpfs tmpfs rw\n"
	if err := verifyNosymfollow([]byte(mi), 90); err == nil || !strings.Contains(err.Error(), "/home/u/sub") {
		t.Fatalf("err = %v", err)
	}
	// An escaped mount point is named unescaped.
	mi = miBase +
		"90 22 8:1 /home/u /home/u rw,nosymfollow - ext4 /dev/sda1 rw\n" +
		`91 90 0:40 / /home/u/a\040b rw - tmpfs tmpfs rw` + "\n"
	if err := verifyNosymfollow([]byte(mi), 90); err == nil || !strings.Contains(err.Error(), "/home/u/a b") {
		t.Fatalf("escaped: err = %v", err)
	}
	// A grandchild counts too.
	mi = miBase +
		"90 22 8:1 /home/u /home/u rw,nosymfollow - ext4 /dev/sda1 rw\n" +
		"91 90 0:40 / /home/u/sub rw,nosymfollow - tmpfs tmpfs rw\n" +
		"92 91 0:41 / /home/u/sub/deep rw - tmpfs tmpfs rw\n"
	if err := verifyNosymfollow([]byte(mi), 90); err == nil || !strings.Contains(err.Error(), "/home/u/sub/deep") {
		t.Fatalf("grandchild: err = %v", err)
	}
}

func TestMountinfo_RefusesTopMountWithoutNosymfollow(t *testing.T) {
	mi := miBase + "90 22 8:2 / /home/u rw,relatime - ext4 /dev/sda2 rw\n"
	if err := verifyNosymfollow([]byte(mi), 90); err == nil || !strings.Contains(err.Error(), "/home/u lacks nosymfollow") {
		t.Fatalf("err = %v", err)
	}
}

func TestMountinfo_RefusesMissingMountID(t *testing.T) {
	if err := verifyNosymfollow([]byte(miBase), 90); err == nil || !strings.Contains(err.Error(), "no mount with id 90") {
		t.Fatalf("err = %v", err)
	}
}

// A root that is already a mount point, or holds mounts, leaves the shadowed
// originals in mountinfo without the flag. Only the new copy and what hangs
// under it count.
const miShadow = "1912 324 0:50 / /d rw - tmpfs tmpfs rw\n" +
	"1913 1912 0:51 / /d/sub rw - tmpfs tmpfs rw\n" +
	"1914 1912 0:50 / /d rw,nosymfollow - tmpfs tmpfs rw\n" +
	"1915 1914 0:51 / /d/sub rw,nosymfollow - tmpfs tmpfs rw\n"

func TestMountinfo_IgnoresShadowedOriginals(t *testing.T) {
	if err := verifyNosymfollow([]byte(miBase+miShadow), 1914); err != nil {
		t.Fatalf("shadowed originals refused the new copy: %v", err)
	}
	mi := miBase + miShadow + "1916 1914 0:52 / /d/sub2 rw - tmpfs tmpfs rw\n"
	if err := verifyNosymfollow([]byte(mi), 1914); err == nil || !strings.Contains(err.Error(), "/d/sub2") {
		t.Fatalf("child of the new copy without nosymfollow: %v", err)
	}
}

func TestMountinfo_IgnoresSiblingTree(t *testing.T) {
	mi := miBase +
		"90 22 8:1 /home/u /home/u rw,nosymfollow - ext4 /dev/sda1 rw\n" +
		"95 22 8:1 /home/v /home/v rw - ext4 /dev/sda1 rw\n" +
		"96 95 0:40 / /home/v/sub rw - tmpfs tmpfs rw\n"
	if err := verifyNosymfollow([]byte(mi), 90); err != nil {
		t.Fatalf("a sibling tree without nosymfollow refused root: %v", err)
	}
}

// The kernel prints the root of a mount tree as its own parent.
func TestMountinfo_SelfParentIsTreeTopNotLoop(t *testing.T) {
	mi := "20 20 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n" +
		"90 20 8:1 /home/u /home/u rw,nosymfollow - ext4 /dev/sda1 rw\n" +
		"91 90 0:40 / /home/u/sub rw,nosymfollow - tmpfs tmpfs rw\n" +
		"95 20 8:1 /home/v /home/v rw - ext4 /dev/sda1 rw\n"
	if err := verifyNosymfollow([]byte(mi), 90); err != nil {
		t.Fatalf("self-parent root or sibling refused: %v", err)
	}
}

func TestMountinfo_RefusesParentLoop(t *testing.T) {
	mi := miBase +
		"90 22 8:1 /home/u /home/u rw,nosymfollow - ext4 /dev/sda1 rw\n" +
		"70 71 0:40 / /x rw,nosymfollow - tmpfs tmpfs rw\n" +
		"71 70 0:41 / /y rw,nosymfollow - tmpfs tmpfs rw\n"
	if err := verifyNosymfollow([]byte(mi), 90); err == nil || !strings.Contains(err.Error(), "loops") {
		t.Fatalf("err = %v", err)
	}
}

func TestMountinfo_RefusesMalformedLine(t *testing.T) {
	for _, bad := range []string{
		"90 22 8:1 /home/u\n",
		"x 22 8:1 / /home/u rw,nosymfollow - ext4 /dev/sda1 rw\n",
		"90 y 8:1 / /home/u rw,nosymfollow - ext4 /dev/sda1 rw\n",
	} {
		if err := verifyNosymfollow([]byte(miBase+bad), 90); err == nil {
			t.Fatalf("malformed line accepted: %q", bad)
		}
	}
}

func TestMountID_ReportsARealMount(t *testing.T) {
	id, err := mountID(t.TempDir())
	if err != nil {
		t.Skipf("statx unavailable here: %v", err)
	}
	if id == 0 {
		t.Fatal("mount id 0")
	}
}

// --- wiring -------------------------------------------------------------

// funcBody returns the source of one top-level func in file.
func funcBody(t *testing.T, file, fn string) string {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	start := strings.Index(body, "func "+fn+"(")
	if start < 0 {
		t.Fatalf("%s not found in %s", fn, file)
	}
	if end := strings.Index(body[start+1:], "\nfunc "); end >= 0 {
		return body[start : start+1+end]
	}
	return body[start:]
}

// The handlers reach restic only through a Client, and the root is a
// hard-coded path, so the wiring is pinned on the source (the same approach
// as TestStageMarshalsForwardPasswordFile).
func TestBackupHome_ClientUsesNosymfollowRunner(t *testing.T) {
	body := funcBody(t, "backup_home.go", "backupHomeHandler")
	cfgAt := strings.Index(body, "bkResticConfigWithPassword(")
	runnerAt := strings.Index(body, "cfg.Runner = nosymfollowRunner(homePath)")
	newAt := strings.Index(body, "backup.New(cfg)")
	if cfgAt < 0 || runnerAt < cfgAt || newAt < runnerAt {
		t.Fatal("backupHomeHandler must set cfg.Runner = nosymfollowRunner(homePath) between building cfg and backup.New(cfg)")
	}
	if strings.Count(body, "backup.New(") != 1 || strings.Count(body, ".Backup(") != 1 {
		t.Fatal("backupHomeHandler must build exactly one client, the nosymfollow one, for its one Backup")
	}
	if !strings.Contains(body, `homePath := filepath.Join(backupHomeRoot, req.Username)`) {
		t.Fatal("the runner root must be the account home the backup reads")
	}
	picks, err := os.ReadFile("backup_home_picks.go")
	if err != nil || !strings.Contains(string(picks), `var backupHomeRoot = "/home"`) {
		t.Fatal(`backupHomeRoot must default to "/home"`)
	}
}

func TestBackupDocker_ClientPerAppUsesNosymfollowRunner(t *testing.T) {
	handler := funcBody(t, "backup_docker.go", "backupDockerHandler")
	if strings.Contains(handler, "backup.New(") {
		t.Fatal("backupDockerHandler must not build a client without the nosymfollow runner")
	}
	loop := "for _, slug := range req.DockerApps {\n" +
		"\t\tc := nosymfollowClient(cfg, filepath.Join(dockerAppDataRoot, slug))\n" +
		"\t\tsnap, err := snapshotOneDockerApp(ctx, c,"
	if !strings.Contains(handler, loop) {
		t.Fatal("each app must get its own nosymfollow client rooted at its data dir")
	}
	snap := funcBody(t, "backup_docker.go", "snapshotOneDockerApp")
	if strings.Contains(snap, "backup.New(") ||
		!strings.Contains(snap, "dir := filepath.Join(dockerAppDataRoot, slug)") ||
		!strings.Contains(snap, "Paths: []string{dir},") {
		t.Fatal("snapshotOneDockerApp must back up exactly the dir the client is rooted at")
	}
}

// --- integration (root, throwaway host) ---------------------------------

// Build with `go test -c` and run on a test box as root with
// JABALI_ALLOW_HOST_MUTATION=1 and -test.run TestNSExecIntegration.
func TestNSExecIntegration_NosymfollowMount(t *testing.T) {
	requireHostMutationAllowed(t)
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if _, err := exec.LookPath("restic"); err != nil {
		t.Fatalf("restic is needed on the test box: %v", err)
	}
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	rnd := make([]byte, 6)
	_, err := rand.Read(rnd)
	must(err)
	root := "/home/jabali-nst" + hex.EncodeToString(rnd)
	must(os.Mkdir(root, 0o711))
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	markerDir := t.TempDir()
	const marker = "nst-marker-content"
	must(os.WriteFile(filepath.Join(markerDir, "marker"), []byte(marker), 0o644))
	must(os.WriteFile(filepath.Join(root, "f"), []byte("file-f"), 0o644))
	must(os.Mkdir(filepath.Join(root, "d"), 0o755))
	must(os.WriteFile(filepath.Join(root, "d", "inner"), []byte("file-inner"), 0o644))
	must(os.Symlink("/etc", filepath.Join(root, "lnk")))
	must(os.Symlink(markerDir, filepath.Join(root, "d2")))

	r := nosymfollowRunner(root)
	probe := func(bin string, args ...string) (string, string, error) {
		out, errb, err := r.Run(ctx, bin, args, []string{nsexecTestBinEnv + "=" + bin}, nil)
		return string(out), string(errb), err
	}
	if out, errb, err := probe("/bin/cat", root+"/f", root+"/d/inner"); err != nil || out != "file-ffile-inner" {
		t.Fatalf("cat of real files: out=%q stderr=%q err=%v", out, errb, err)
	}
	for _, p := range []string{root + "/lnk/hostname", root + "/d2/marker"} {
		out, errb, err := probe("/bin/cat", p)
		if err == nil || strings.Contains(out, marker) || !strings.Contains(errb, "Too many levels of symbolic links") {
			t.Fatalf("cat %s went through a link: out=%q stderr=%q err=%v", p, out, errb, err)
		}
	}
	if out, errb, err := probe("/usr/bin/readlink", root+"/lnk"); err != nil || out != "/etc\n" {
		t.Fatalf("readlink: out=%q stderr=%q err=%v", out, errb, err)
	}
	// Without the test hook the helper runs restic only.
	if _, errb, err := r.Run(ctx, "/bin/cat", []string{root + "/f"}, nil, nil); err == nil || !strings.Contains(string(errb), "backup-nsexec: refusing to run /bin/cat") {
		t.Fatalf("the helper ran a program other than restic: stderr=%q err=%v", errb, err)
	}

	// A real restic backup through the runner.
	tmp := t.TempDir()
	pw := filepath.Join(tmp, "pw")
	must(os.WriteFile(pw, []byte("nst-test-password\n"), 0o600))
	cfg := backup.ResticConfig{
		Repo:         filepath.Join(tmp, "repo"),
		PasswordFile: pw,
		ExtraEnv:     []string{"RESTIC_CACHE_DIR=" + filepath.Join(tmp, "cache")},
	}
	plain := backup.New(cfg)
	must(plain.Init(ctx))
	sum, err := nosymfollowClient(cfg, root).Backup(ctx, backup.BackupOpts{Paths: []string{root}})
	if err != nil {
		t.Fatalf("restic backup through the helper: %v", err)
	}
	nodes, err := hotfixLsPaths(ctx, cfg, sum.SnapshotID, []string{root + "/f", root + "/lnk", root + "/d2", root + "/d2/marker"})
	must(err)
	types := map[string]string{}
	for _, n := range nodes {
		types[n.Path] = n.Type
	}
	if types[root+"/lnk"] != "symlink" || types[root+"/d2"] != "symlink" || types[root+"/f"] != "file" {
		t.Fatalf("snapshot nodes = %v", types)
	}
	if _, ok := types[root+"/d2/marker"]; ok {
		t.Fatal("snapshot holds a file read through a link")
	}
	content, err := plain.Dump(ctx, sum.SnapshotID, root+"/f")
	if err != nil || string(content) != "file-f" {
		t.Fatalf("dump f: %q %v", content, err)
	}

	t.Run("root under a linked parent", func(t *testing.T) {
		base := t.TempDir()
		must(os.Mkdir(filepath.Join(base, "real"), 0o755))
		must(os.Mkdir(filepath.Join(base, "real", "u"), 0o711))
		must(os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "home")))
		lroot := filepath.Join(base, "home", "u")
		if err := nsexecShapeBackup(lroot, []string{nsexecTestHomeEnv + "=" + filepath.Join(base, "home")}, nil); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("root and a folder in it are mount points", func(t *testing.T) {
		mroot := "/home/jabali-nsm" + hex.EncodeToString(rnd)
		must(os.Mkdir(mroot, 0o711))
		t.Cleanup(func() { _ = os.Remove(mroot) })
		prep := func() error {
			if err := unix.Mount("tmpfs", mroot, "tmpfs", 0, ""); err != nil {
				return err
			}
			if err := os.Mkdir(filepath.Join(mroot, "sub"), 0o755); err != nil {
				return err
			}
			return unix.Mount("tmpfs", filepath.Join(mroot, "sub"), "tmpfs", 0, "")
		}
		if err := nsexecShapeBackup(mroot, nil, prep); err != nil {
			t.Fatal(err)
		}
	})

	// Nothing leaked into this process's mount namespace.
	mi, err := os.ReadFile("/proc/self/mountinfo")
	must(err)
	entries, err := parseMountinfo(mi)
	must(err)
	for _, e := range entries {
		if e.point == root || strings.HasPrefix(e.point, root+"/") {
			t.Fatalf("mount at %s leaked into the parent namespace", e.point)
		}
	}
}

// nsexecShapeBackup backs mroot up through the helper and checks the links
// inside stay links and nothing outside is read. prep, if set, runs first in a
// mount namespace of its own (its mounts never reach the host) and the
// backup starts from that same thread, so the helper sees the mounts.
func nsexecShapeBackup(mroot string, env []string, prep func() error) error {
	outside, err := os.MkdirTemp("", "nst-outside")
	if err != nil {
		return err
	}
	defer os.RemoveAll(outside)
	if err := os.WriteFile(filepath.Join(outside, "marker"), []byte("nst-marker-content"), 0o644); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "nst-repo")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	done := make(chan error, 1)
	go func() {
		// The thread is never unlocked, so Go ends it with the goroutine
		// and its namespace goes with it.
		runtime.LockOSThread()
		done <- func() error {
			ctx := context.Background()
			dirs := []string{mroot}
			if prep != nil {
				if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
					return fmt.Errorf("unshare: %w", err)
				}
				if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
					return fmt.Errorf("make / private: %w", err)
				}
				if err := prep(); err != nil {
					return fmt.Errorf("prep: %w", err)
				}
				dirs = append(dirs, filepath.Join(mroot, "sub"))
			}
			for _, d := range dirs {
				if err := os.WriteFile(filepath.Join(d, "f"), []byte("file-f"), 0o644); err != nil {
					return err
				}
				if err := os.Symlink(outside, filepath.Join(d, "lnk")); err != nil {
					return err
				}
			}
			pw := filepath.Join(tmp, "pw")
			if err := os.WriteFile(pw, []byte("nst-test-password\n"), 0o600); err != nil {
				return err
			}
			cfg := backup.ResticConfig{
				Repo:         filepath.Join(tmp, "repo"),
				PasswordFile: pw,
				ExtraEnv:     append([]string{"RESTIC_CACHE_DIR=" + filepath.Join(tmp, "cache")}, env...),
			}
			plain := backup.New(cfg)
			if err := plain.Init(ctx); err != nil {
				return err
			}
			sum, err := nosymfollowClient(cfg, mroot).Backup(ctx, backup.BackupOpts{Paths: []string{mroot}})
			if err != nil {
				return fmt.Errorf("restic backup through the helper: %w", err)
			}
			var want []string
			for _, d := range dirs {
				want = append(want, d+"/f", d+"/lnk", d+"/lnk/marker")
			}
			nodes, err := hotfixLsPaths(ctx, cfg, sum.SnapshotID, want)
			if err != nil {
				return err
			}
			types := map[string]string{}
			for _, n := range nodes {
				types[n.Path] = n.Type
			}
			for _, d := range dirs {
				if types[d+"/f"] != "file" || types[d+"/lnk"] != "symlink" {
					return fmt.Errorf("snapshot nodes = %v", types)
				}
				if _, ok := types[d+"/lnk/marker"]; ok {
					return fmt.Errorf("snapshot holds %s/lnk/marker, read through a link", d)
				}
			}
			return nil
		}()
	}()
	return <-done
}
