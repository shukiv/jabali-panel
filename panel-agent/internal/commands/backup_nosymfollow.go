// Home and app-data backups: restic reads the tree through a private mount on
// which the kernel follows no symbolic link during a path walk.
//
// The agent starts restic as
//
//	/proc/self/exe backup-nsexec --root <dir> -- restic <args...>
//
// in a new mount namespace. The helper (RunBackupNSExec) binds <dir> over
// itself with MOUNT_ATTR_NOSYMFOLLOW, checks the result (found by mount id) in
// /proc/self/mountinfo and execs restic. lstat and readlink still work on that
// mount, so restic records links as links; it only cannot walk through one.
// Everything else restic needs (binary, repository, cache, credentials,
// exclude lists outside <dir>) stays on the namespace's normal mounts.
package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// nsexecSelf is the binary the runner starts again as the helper.
// /proc/self/exe still names the running binary after an update has replaced
// the file on disk.
const nsexecSelf = "/proc/self/exe"

// nosymfollowRunner returns a backup.Runner that starts restic through the
// backup-nsexec helper, so restic sees root only through a no-symlink-follow
// mount.
func nosymfollowRunner(root string) backup.Runner { return nsexecRunner{root: root} }

// nosymfollowClient is a restic client for cfg whose commands run through
// nosymfollowRunner(root).
func nosymfollowClient(cfg backup.ResticConfig, root string) *backup.Client {
	cfg.Runner = nosymfollowRunner(root)
	return backup.New(cfg)
}

type nsexecRunner struct{ root string }

// nsexecRun runs the built helper command. A var so tests can see its argv,
// env, stdin and SysProcAttr without starting it.
var nsexecRun = func(cmd *exec.Cmd) error { return cmd.Run() }

// command builds the helper command the way backup's realRunner builds
// restic's: env is added to the agent's own, and a cancelled context sends
// SIGINT before SIGKILL. The helper execs restic in place, so the signals,
// the exit code and the output are restic's own.
func (r nsexecRunner) command(ctx context.Context, name string, args, env []string) *exec.Cmd {
	cmd := nsexecCommand(ctx, r.root, name, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd
}

// nsexecCommand builds the helper command for name on root, with Env left
// alone: unset, the helper (and so the program it execs, which gets the
// helper's os.Environ()) inherits the agent's env; a caller that sets cmd.Env
// sets what the program sees.
func nsexecCommand(ctx context.Context, root, name string, args ...string) *exec.Cmd {
	argv := append([]string{"backup-nsexec", "--root", root, "--", name}, args...)
	cmd := backup.StopGracefully(execCommandContext(ctx, nsexecSelf, argv...))
	// With CLONE_NEWNS in Unshareflags, Go's child setup also remounts / with
	// MS_REC|MS_PRIVATE before exec (forkAndExecInChild1 in
	// $GOROOT/src/syscall/exec_linux.go, go1.27.5), so the helper's mount
	// never propagates back to the agent's namespace.
	cmd.SysProcAttr = &syscall.SysProcAttr{Unshareflags: syscall.CLONE_NEWNS}
	return cmd
}

func (r nsexecRunner) Run(ctx context.Context, name string, args []string, env []string, stdin io.Reader) ([]byte, []byte, error) {
	cmd := r.command(ctx, name, args, env)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := nsexecRun(cmd)
	return out.Bytes(), errb.Bytes(), err
}

func (r nsexecRunner) RunStream(ctx context.Context, name string, args []string, env []string, w io.Writer) ([]byte, error) {
	cmd := r.command(ctx, name, args, env)
	var errb bytes.Buffer
	cmd.Stdout = w
	cmd.Stderr = &errb
	err := nsexecRun(cmd)
	return errb.Bytes(), err
}

// Seams for tests. Production code never changes them.
var (
	nsexecGeteuid                 = os.Geteuid
	nsexecLstat                   = os.Lstat
	nsexecStderr        io.Writer = os.Stderr
	nsexecHardlinksPath           = "/proc/sys/fs/protected_hardlinks"
	nsexecSelfMountNS             = "/proc/self/ns/mnt"
	nsexecInitMountNS             = "/proc/1/ns/mnt"
	nsexecMountinfo               = "/proc/self/mountinfo"
	// nsexecAllowedBin is the only program the helper runs. It and the
	// program after "--" are both resolved through PATH and links.
	nsexecAllowedBin = "restic"
)

// errNoMountAPI is reported when the kernel has no open_tree, mount_setattr
// or move_mount.
var errNoMountAPI = errors.New("this kernel lacks the mount API needed for backups (Linux 5.14+)")

// RunBackupNSExec is the backup-nsexec helper. It runs as root in a mount
// namespace of its own, mounts root without symlink following and execs the
// program after "--" on it. It returns only on error: 2 for bad arguments, 1
// for anything else. There is no way to run the program without the mount.
func RunBackupNSExec(args []string) int {
	if nsexecGeteuid() != 0 {
		return nsexecFail(errors.New("must run as root"))
	}
	root, bin, binArgs, err := parseNSExecArgs(args)
	if err != nil {
		fmt.Fprintf(nsexecStderr, "backup-nsexec: %v\n", err)
		return 2
	}
	abs, err := nsexecResolveBin(bin)
	if err != nil {
		return nsexecFail(err)
	}
	if err := validateNSExecRoot(root); err != nil {
		return nsexecFail(err)
	}
	if err := checkProtectedHardlinks(nsexecHardlinksPath); err != nil {
		return nsexecFail(err)
	}
	if err := checkOwnMountNS(nsexecSelfMountNS, nsexecInitMountNS); err != nil {
		return nsexecFail(err)
	}
	if err := mountNosymfollow(root); err != nil {
		return nsexecFail(err)
	}
	// The topmost mount at root is now the new copy; its id picks the
	// mountinfo entries to check, whatever path mountinfo prints for them.
	mntID, err := mountID(root)
	if err != nil {
		return nsexecFail(err)
	}
	mi, err := os.ReadFile(nsexecMountinfo)
	if err != nil {
		return nsexecFail(fmt.Errorf("read mountinfo: %w", err))
	}
	if err := verifyNosymfollow(mi, mntID); err != nil {
		return nsexecFail(err)
	}
	err = syscall.Exec(abs, append([]string{bin}, binArgs...), os.Environ())
	return nsexecFail(fmt.Errorf("exec %s: %w", abs, err))
}

func nsexecFail(err error) int {
	fmt.Fprintf(nsexecStderr, "backup-nsexec: %s\n", strings.ReplaceAll(err.Error(), "\n", " "))
	return 1
}

// parseNSExecArgs accepts exactly: --root <dir> -- <bin> [args...].
func parseNSExecArgs(args []string) (root, bin string, binArgs []string, err error) {
	if len(args) < 4 || args[0] != "--root" || args[1] == "" || args[2] != "--" || args[3] == "" {
		return "", "", nil, errors.New("usage: backup-nsexec --root <dir> -- <program> [args...]")
	}
	return args[1], args[3], args[4:], nil
}

// nsexecResolveBin resolves bin and refuses it unless it is the allowed
// program. The result is the path to exec.
func nsexecResolveBin(bin string) (string, error) {
	want, err := resolveExecutable(nsexecAllowedBin)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", nsexecAllowedBin, err)
	}
	got, err := resolveExecutable(bin)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", bin, err)
	}
	if got != want {
		return "", fmt.Errorf("refusing to run %s: only %s may run here", bin, want)
	}
	return got, nil
}

func resolveExecutable(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	return filepath.Abs(p)
}

// validateNSExecRoot accepts an account home (/home/<user>), a docker app
// data dir or the docker app data parent (for the system data stage), given in
// clean absolute form and present as a real directory.
func validateNSExecRoot(root string) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return fmt.Errorf("root %q is not a clean absolute path", root)
	}
	dir, base := filepath.Dir(root), filepath.Base(root)
	home := dir == backupHomeRoot && agentwire.IsAccountUsername(base)
	app := dir == dockerAppDataRoot && dockerAppSlugRE.MatchString(base)
	if !home && !app && root != dockerAppDataRoot {
		return fmt.Errorf("root %q is neither an account home nor an app data dir", root)
	}
	fi, err := nsexecLstat(root)
	if err != nil {
		return fmt.Errorf("root: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("root %q is a symlink", root)
	}
	if !fi.IsDir() {
		return fmt.Errorf("root %q is not a directory", root)
	}
	return nil
}

// checkProtectedHardlinks requires fs.protected_hardlinks=1: the mount does
// not stop hard links; the sysctl stops a tenant linking in a file it does
// not own.
func checkProtectedHardlinks(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("fs.protected_hardlinks must be 1: %w", err)
	}
	if strings.TrimSpace(string(b)) != "1" {
		return errors.New("fs.protected_hardlinks must be 1")
	}
	return nil
}

// checkOwnMountNS refuses to mount anything in the namespace of PID 1: that
// would mean the caller did not unshare.
func checkOwnMountNS(self, init string) error {
	a, err := os.Readlink(self)
	if err != nil {
		return fmt.Errorf("read own mount namespace: %w", err)
	}
	b, err := os.Readlink(init)
	if err != nil {
		return fmt.Errorf("read init mount namespace: %w", err)
	}
	if a == b {
		return errors.New("not in a mount namespace of its own")
	}
	return nil
}

// mountNosymfollow binds a recursive copy of root over root with nosymfollow,
// nosuid and nodev. It must run in a mount namespace of its own.
func mountNosymfollow(root string) error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make / private: %w", err)
	}
	fd, err := unix.OpenTree(unix.AT_FDCWD, root, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_RECURSIVE|unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return mountAPIError("open_tree", root, err)
	}
	defer unix.Close(fd)
	attr := unix.MountAttr{Attr_set: unix.MOUNT_ATTR_NOSYMFOLLOW | unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV}
	if err := unix.MountSetattr(fd, "", unix.AT_EMPTY_PATH|unix.AT_RECURSIVE, &attr); err != nil {
		return mountAPIError("mount_setattr", root, err)
	}
	if err := unix.MoveMount(fd, "", unix.AT_FDCWD, root, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
		return mountAPIError("move_mount", root, err)
	}
	return nil
}

func mountAPIError(op, root string, err error) error {
	if errors.Is(err, unix.ENOSYS) {
		return errNoMountAPI
	}
	return fmt.Errorf("%s %s: %w", op, root, err)
}

// mountinfoEntry is one /proc/self/mountinfo line: the mount id (field 1),
// its parent's id (field 2), the mount point (field 5) and the per-mount
// options (field 6).
type mountinfoEntry struct {
	id, parent uint64
	point      string
	opts       []string
}

func parseMountinfo(mi []byte) ([]mountinfoEntry, error) {
	var out []mountinfoEntry
	for _, line := range strings.Split(string(mi), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 6 {
			return nil, fmt.Errorf("malformed mountinfo line %q", line)
		}
		id, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("malformed mountinfo line %q: mount id: %w", line, err)
		}
		parent, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("malformed mountinfo line %q: parent id: %w", line, err)
		}
		// unescapeMountinfo is in ftp_account_jail.go.
		out = append(out, mountinfoEntry{id: id, parent: parent, point: unescapeMountinfo(f[4]), opts: strings.Split(f[5], ",")})
	}
	return out, nil
}

// verifyNosymfollow requires the mount with id mntID, and every mount below
// it (parent chain reaching mntID), to have nosymfollow. It compares ids, not
// paths: mountinfo shows resolved paths and still lists mounts the new one
// shadows, and neither matters here.
func verifyNosymfollow(mi []byte, mntID uint64) error {
	entries, err := parseMountinfo(mi)
	if err != nil {
		return err
	}
	byID := make(map[uint64]mountinfoEntry, len(entries))
	for _, e := range entries {
		if _, dup := byID[e.id]; dup {
			return fmt.Errorf("mountinfo lists mount id %d twice", e.id)
		}
		byID[e.id] = e
	}
	top, ok := byID[mntID]
	if !ok {
		return fmt.Errorf("no mount with id %d", mntID)
	}
	if !hasMountOpt(top.opts, "nosymfollow") {
		return fmt.Errorf("mount at %s lacks nosymfollow", top.point)
	}
	for _, e := range entries {
		below, err := mountBelow(byID, e, mntID)
		if err != nil {
			return err
		}
		if below && !hasMountOpt(e.opts, "nosymfollow") {
			return fmt.Errorf("mount at %s lacks nosymfollow", e.point)
		}
	}
	return nil
}

// mountBelow reports whether e's parent chain reaches mntID. A chain that
// loops is an error.
func mountBelow(byID map[uint64]mountinfoEntry, e mountinfoEntry, mntID uint64) (bool, error) {
	seen := map[uint64]bool{e.id: true}
	for cur := e; ; {
		if cur.parent == mntID {
			return true, nil
		}
		if cur.parent == cur.id {
			// The kernel prints a mount tree's top as its own parent.
			return false, nil
		}
		next, ok := byID[cur.parent]
		if !ok {
			return false, nil
		}
		if seen[next.id] {
			return false, fmt.Errorf("mountinfo parent chain of %s loops", e.point)
		}
		seen[next.id] = true
		cur = next
	}
}

// mountID returns the kernel mount id of the topmost mount at root.
func mountID(root string) (uint64, error) {
	fd, err := unix.Open(root, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", root, err)
	}
	defer unix.Close(fd)
	var stx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &stx); err != nil {
		return 0, fmt.Errorf("statx %s: %w", root, err)
	}
	if stx.Mask&unix.STATX_MNT_ID == 0 {
		return 0, fmt.Errorf("kernel does not report the mount id of %s", root)
	}
	return stx.Mnt_id, nil
}

func hasMountOpt(opts []string, want string) bool {
	for _, o := range opts {
		if o == want {
			return true
		}
	}
	return false
}
