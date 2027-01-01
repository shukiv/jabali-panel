// jabali-ssh-shell — every hosting user's login shell (M13).
//
// Reads /etc/jabali/ssh-sandbox-mode (single line: 'bubblewrap' or
// 'nspawn'), dispatches into the matching sandbox, and on any
// config error falls back to /usr/sbin/nologin. Never produces
// an unsandboxed bash. Failure mode = "user can't shell in";
// they SFTP instead.
//
// Plan invariants (plans/m13-ssh-shell-sandbox.md §0):
//
//	#1: Two modes only — bubblewrap (default) + nspawn (opt-in).
//	    No 'none' / plain bash mode.
//	#2: Default mode = bubblewrap (lightweight, no rootfs cost).
//	#4: Fallback on bad config = nologin. Never bash.
//	#8: bwrap relies on its setuid bit; no sudo needed.
//	#9: Mode toggle is a single-file write.
//
// Step 1 ships the dispatch skeleton + nologin fallback. bwrap
// argv assembly + nspawn privilege bridge ship in Step 2 +
// Step 3 follow-ups; today's binary always lands in nologin
// because mode_dispatch returns an explicit "step-1-not-yet-
// wired" error so an operator running the wrapper before the
// sandbox bits ship gets a clear signal rather than silent
// passthrough.
package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/execspec"
	"golang.org/x/sys/unix"
)

const (
	modeFile = "/etc/jabali/ssh-sandbox-mode"
	nologin  = "/usr/sbin/nologin"

	modeBubblewrap = "bubblewrap"
	modeNspawn     = "nspawn"

	// sandboxLogSocket is journald's syslog socket (/dev/log links to it).
	sandboxLogSocket = "/run/systemd/journal/dev-log"
)

// bwrapPath is the fixed path to bubblewrap. It is stat'd at dispatch time
// rather than resolved through PATH, which a tenant could control.
var bwrapPath = "/usr/bin/bwrap"

// syslogFlagFile, holding "on", puts the system log socket in the jail
// (ADR-0177): the admin's opt-in, written by system.set_ssh_sandbox_mode.
// A var for tests.
var syslogFlagFile = "/etc/jabali/ssh-sandbox-syslog"

func main() {
	if err := run(); err != nil {
		// Best-effort surface a one-liner so SSH client sees a
		// clean rejection. nologin's own message lands when we
		// exec to it; this stderr line is for the cases where
		// nologin itself isn't found (defensive — every Debian/
		// Ubuntu host ships /usr/sbin/nologin).
		fmt.Fprintf(os.Stderr, "jabali-ssh-shell: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	// GH #2878: a background worker unit runs `jabali-ssh-shell --exec-spec`
	// with its command in JABALI_EXEC_SPEC (from a root-only EnvironmentFile),
	// so no argv or env value is in the unit. First, before the uid-0 branch:
	// root must be refused here, not handed a login shell.
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "--exec-spec":
			return runExecSpec(os.Args[2:])
		case "--exec-root-line":
			return runRootLine(os.Args[2:], os.Getuid(), syscall.Exec)
		}
	}

	// GH #1458: Run now invokes `jabali-ssh-shell --exec <argv...>` to
	// run one validated command inside the SAME per-user sandbox as SSH, so a
	// cron that shells out (php passthru, python os.system, node child_process,
	// wp eval) stays confined instead of escaping to an unsandboxed shell as the
	// tenant uid. Non-interactive: no login shell, no bash re-parse.
	var execArgv []string
	if len(os.Args) >= 3 && os.Args[1] == "--exec" {
		execArgv = os.Args[2:]
	}

	// GH #658: uid 0 (root) must never be trapped in the tenant sandbox. If
	// this wrapper is ever root's login shell — e.g. a mis-created "root"
	// panel user (GH #429) chsh'd root here — hand root a real login shell
	// instead of the sandbox/nologin path, so a chsh mistake can't lock the
	// operator out of SSH. The sandbox is only ever for hosting tenants; a root
	// cron (admin, RunAsRoot) runs its command directly, unsandboxed by design.
	if os.Getuid() == 0 {
		if execArgv != nil {
			return execArgvDirect(execArgv)
		}
		return execRootLoginShell()
	}
	return dispatchMode(execArgv, nil, execNologin)
}

// dispatchMode enters the sandbox the mode file names. spec is set for
// --exec-spec (GH #2878); fail is what a bubblewrap setup error does.
func dispatchMode(execArgv []string, spec *execspec.Spec, fail func(string) error) error {
	mode, err := readMode()
	if err != nil {
		return execNologin(fmt.Sprintf("read mode: %v", err))
	}
	switch mode {
	case modeBubblewrap:
		return dispatchBubblewrap(execArgv, spec, fail)
	case modeNspawn:
		// nspawn has no worker support: dispatchNspawn ends in nologin.
		return dispatchNspawn(execArgv)
	default:
		return execNologin(fmt.Sprintf("unrecognised mode %q in %s (allowed: %s, %s)",
			mode, modeFile, modeBubblewrap, modeNspawn))
	}
}

// runExecSpec runs a worker or cron spec in the account's sandbox. Every error is
// returned as "exec-spec: <reason>" (main prints it and exits 1); nothing
// runs outside the sandbox.
func runExecSpec(extra []string) error {
	spec, err := execSpecPreflight(extra, os.Getuid(), currentUser)
	if err != nil {
		return execSpecFail(err.Error())
	}
	return dispatchMode(nil, &spec, execSpecFail)
}

func execSpecFail(reason string) error {
	return fmt.Errorf("exec-spec: %s", reason)
}

// execSpecPreflight accepts an unindexed worker spec or one indexed cron
// command. Both use the real uid and its passwd home, never $HOME.
func execSpecPreflight(extra []string, uid int, lookup func() (string, int, int, string, error)) (execspec.Spec, error) {
	var raw string
	var err error
	validate := execspec.Validate
	if len(extra) == 0 {
		validate = execspec.ValidateWorker
		var found bool
		raw, found = os.LookupEnv(execspec.EnvVar)
		_ = os.Unsetenv(execspec.EnvVar)
		if !found {
			err = fmt.Errorf("%s is not set", execspec.EnvVar)
		}
	} else {
		raw, err = execspec.TakeCronValue(execspec.EnvVar, extra)
	}
	if uid == 0 {
		return execspec.Spec{}, errors.New("refusing to run as root")
	}
	if err != nil {
		return execspec.Spec{}, err
	}
	spec, err := execspec.Decode(raw)
	if err != nil {
		return execspec.Spec{}, err
	}
	_, _, _, home, err := lookup()
	if err != nil {
		return execspec.Spec{}, fmt.Errorf("resolve current user: %w", err)
	}
	if err := validate(spec, home); err != nil {
		return execspec.Spec{}, err
	}
	return spec, nil
}

// Root cron jobs retain their original /bin/sh -c execution.
func runRootLine(args []string, uid int, execFn func(string, []string, []string) error) error {
	raw, err := execspec.TakeCronValue(execspec.RootCron, args)
	if uid != 0 {
		return errors.New("exec-root-line: requires root")
	}
	if err != nil {
		return fmt.Errorf("exec-root-line: %w", err)
	}
	line, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(line) == 0 || len(line) > 4096 || strings.ContainsAny(string(line), "\x00\r\n") {
		return errors.New("exec-root-line: invalid command")
	}
	return execFn("/bin/sh", []string{"/bin/sh", "-c", string(line)}, os.Environ())
}

// execArgvDirect resolves argv[0] on PATH and execs it (root --exec cron path,
// unsandboxed by design). Returns an error only if the binary can't be found.
func execArgvDirect(argv []string) error {
	bin := argv[0]
	if !strings.Contains(bin, "/") {
		resolved, err := exec.LookPath(bin)
		if err != nil {
			return fmt.Errorf("exec %q: %w", bin, err)
		}
		bin = resolved
	}
	return syscall.Exec(bin, argv, os.Environ())
}

// sandboxSyslogOn reports whether the admin opted in to the log socket: the
// flag file is a regular file holding "on". Anything else, a read error
// included, is off.
func sandboxSyslogOn() bool {
	fi, err := os.Lstat(syslogFlagFile)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(syslogFlagFile)
	return err == nil && strings.TrimSpace(string(raw)) == "on"
}

// readMode pulls the single-line mode from /etc/jabali/ssh-sandbox-mode.
// Missing file → defaults to bubblewrap (plan §0 #2). Empty file or
// trim-only-whitespace → bubblewrap. Other content → returned
// verbatim for the dispatch switch to recognize / reject.
func readMode() (string, error) {
	raw, err := os.ReadFile(modeFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return modeBubblewrap, nil
		}
		return "", err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return modeBubblewrap, nil
	}
	return trimmed, nil
}

// dispatchBubblewrap exec's /usr/bin/bwrap with the per-user jail
// (M13 Step 2). The sandbox binds a read-only system (/usr + the
// usr-merged symlinks), a filtered /etc/passwd + /etc/group (system
// users + the connecting user only — no tenant enumeration), the
// user's own /home/<user> rw, fresh tmpfs at /tmp /run /var, an
// isolated PID namespace, and shared networking (egress stays open for
// git/composer/wp-cli). Hidden by omission: /etc/shadow, /etc/jabali,
// /etc/ssh, every other tenant's /home, and every host Unix socket
// (/run is a fresh tmpfs). On any setup error we fall back to nologin —
// never an unsandboxed shell.
func resolveBwrap() (string, error) {
	fi, err := os.Stat(bwrapPath)
	if err != nil || fi.IsDir() || fi.Mode()&0111 == 0 {
		return "", fmt.Errorf("bwrap not available at %s (apt install bubblewrap)", bwrapPath)
	}
	return bwrapPath, nil
}

// dispatchBubblewrap builds the per-user jail and execs into it. execArgv is
// nil for an SSH login (interactive shell or an sshd `-c` command); for a cron
// / run-now invocation (GH #1458) it is the validated command run directly.
// spec, for --exec-spec (GH #2878), replaces execArgv. fail handles a setup
// error: nologin for a login or --exec, an exec-spec error for a worker.
func dispatchBubblewrap(execArgv []string, spec *execspec.Spec, fail func(string) error) error {
	bw, err := resolveBwrap()
	if err != nil {
		return fail(err.Error())
	}

	name, _, _, home, err := currentUser()
	if err != nil {
		return fail(fmt.Sprintf("resolve current user: %v", err))
	}
	// Defense-in-depth: this wrapper is only ever a hosting user's login
	// shell, whose home is /home/<user>. Refuse to bind anything else —
	// a non-/home home (root, a system account) must never reach a shell
	// through this path.
	if home != "/home/"+name {
		return fail(fmt.Sprintf("refusing sandbox: user %q home %q is not /home/%s", name, home, name))
	}
	if fi, err := os.Stat(home); err != nil || !fi.IsDir() {
		return fail(fmt.Sprintf("home %q missing or not a directory", home))
	}

	passwdData, err := filterPasswd(name)
	if err != nil {
		return fail(fmt.Sprintf("build filtered passwd: %v", err))
	}
	groupData, err := filterGroup(name)
	if err != nil {
		return fail(fmt.Sprintf("build filtered group: %v", err))
	}

	// Feed the filtered files to bwrap over pipe FDs (--ro-bind-data) so
	// nothing touches the host filesystem. The read ends must outlive
	// syscall.Exec, so keep the *os.File refs alive (keepAlive) until the
	// exec replaces us, and clear FD_CLOEXEC so the fds survive it.
	passwdFD, f1, err := bindDataFD(passwdData)
	if err != nil {
		return fail(fmt.Sprintf("passwd bind-data fd: %v", err))
	}
	groupFD, f2, err := bindDataFD(groupData)
	if err != nil {
		return fail(fmt.Sprintf("group bind-data fd: %v", err))
	}
	keepAlive := []*os.File{f1, f2}

	shell := pickShell()
	var argv []string
	if spec != nil {
		// The spec's env reaches bwrap through --args on a memfd, never its
		// command line: /proc/<pid>/cmdline and process lists show that.
		envFD := -1
		if len(spec.Env) > 0 {
			data, err := envArgsData(spec.Env)
			if err != nil {
				return fail(err.Error())
			}
			f, err := envArgsFD(data)
			if err != nil {
				return fail(fmt.Sprintf("env args fd: %v", err))
			}
			keepAlive = append(keepAlive, f)
			if err := clearCloexec(f.Fd()); err != nil {
				return fail(fmt.Sprintf("env args fd: %v", err))
			}
			envFD = int(f.Fd())
		}
		argv = buildSpecBwrapArgv(name, home, passwdFD, groupFD, envFD, shell, sandboxSyslogOn(), *spec)
	} else {
		inner := execArgv
		if inner == nil {
			inner = interactiveInner(shell, os.Args[1:])
		}
		argv = buildBwrapArgv(name, home, passwdFD, groupFD, shell, sandboxSyslogOn(), inner)
	}

	err = syscall.Exec(bw, argv, sandboxBwrapEnv())
	// Exec only returns on failure. Reference keepAlive past the exec so
	// the compiler/GC can't close the pipe fds before bwrap reads them.
	runtimeKeepAlive(keepAlive)
	return fail(fmt.Sprintf("exec bwrap: %v", err))
}

// buildBwrapArgv assembles the bwrap command line. `inner` is the command to
// run inside the jail after bwrap's `--`: a login shell (`<shell> -l`), an
// sshd-forwarded command (`<shell> -c "<cmd>"`), or — for a cron/run-now
// invocation (GH #1458) — the validated cron argv run directly with no shell.
// The caller computes `inner`; buildBwrapArgv only assembles the jail around it.
// syslog puts the system log socket at /dev/log (ADR-0177).
func buildBwrapArgv(name, home string, passwdFD, groupFD uintptr, shell string, syslog bool, inner []string) []string {
	return buildJailArgv(name, home, home, nil, passwdFD, groupFD, shell, syslog, inner)
}

// buildSpecBwrapArgv is the jail of a worker's --exec-spec (GH #2878): the
// same as --exec's but started in the spec's workdir. envFD, unless -1, is
// the memfd holding the spec's env (envArgsData), read with `--args` after
// the fixed --setenv list, so the values are never on the command line.
func buildSpecBwrapArgv(name, home string, passwdFD, groupFD uintptr, envFD int, shell string, syslog bool, spec execspec.Spec) []string {
	var extra []string
	if envFD >= 0 {
		extra = []string{"--args", strconv.Itoa(envFD)}
	}
	return buildJailArgv(name, home, spec.Workdir, extra, passwdFD, groupFD, shell, syslog, spec.Argv)
}

// envArgsData is a spec's env as bwrap --args data: one NUL-separated
// "--setenv NAME VALUE" triple per entry, in name order. A NUL inside a name
// or value would split it into extra bwrap options, so it is refused here
// too, whatever Validate said.
func envArgsData(env map[string]string) ([]byte, error) {
	names := make([]string, 0, len(env))
	for k := range env {
		names = append(names, k)
	}
	sort.Strings(names)
	var b []byte
	for _, k := range names {
		if strings.IndexByte(k, 0) >= 0 || strings.IndexByte(env[k], 0) >= 0 {
			return nil, errors.New("env contains a NUL byte")
		}
		b = append(b, "--setenv\x00"...)
		b = append(b, k...)
		b = append(b, 0)
		b = append(b, env[k]...)
		b = append(b, 0)
	}
	return b, nil
}

// envArgsFD puts data in a memfd (MFD_CLOEXEC; the caller clears that just
// before exec) at offset 0, where bwrap's --args reads it. A memfd, not a
// pipe: the env can fill a pipe's buffer and nothing writes after exec.
func envArgsFD(data []byte) (*os.File, error) {
	fd, err := unix.MemfdCreate("jabali-exec-spec-env", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("memfd_create: %w", err)
	}
	f := os.NewFile(uintptr(fd), "jabali-exec-spec-env")
	if _, err := f.Write(data); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// clearCloexec lets fd survive syscall.Exec.
func clearCloexec(fd uintptr) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_SETFD, 0); errno != 0 {
		return fmt.Errorf("clear cloexec: %v", errno)
	}
	return nil
}

// buildJailArgv is the one bwrap command line builder: chdir is where the
// inner command starts; extra are options added after the fixed --setenv
// list, before `--` (nil for none).
func buildJailArgv(name, home, chdir string, extra []string, passwdFD, groupFD uintptr, shell string, syslog bool, inner []string) []string {
	argv := []string{
		"bwrap",
		"--ro-bind", "/usr", "/usr",
		// usr-merged layout (Debian 12+/Ubuntu): /bin /sbin /lib /lib64
		// are symlinks into /usr. Recreate them so the dynamic linker
		// and #!-shebangs resolve.
		"--symlink", "usr/bin", "/bin",
		"--symlink", "usr/sbin", "/sbin",
		"--symlink", "usr/lib", "/lib",
		"--symlink", "usr/lib64", "/lib64",
		// Minimal read-only system config a shell needs.
		"--ro-bind-try", "/etc/ssl", "/etc/ssl",
		"--ro-bind-try", "/etc/ca-certificates", "/etc/ca-certificates",
		"--ro-bind-try", "/etc/ca-certificates.conf", "/etc/ca-certificates.conf",
		"--ro-bind-try", "/etc/resolv.conf", "/etc/resolv.conf",
		"--ro-bind-try", "/etc/hosts", "/etc/hosts",
		"--ro-bind-try", "/etc/hostname", "/etc/hostname",
		"--ro-bind-try", "/etc/nsswitch.conf", "/etc/nsswitch.conf",
		"--ro-bind-try", "/etc/localtime", "/etc/localtime",
		"--ro-bind-try", "/etc/profile", "/etc/profile",
		"--ro-bind-try", "/etc/profile.d", "/etc/profile.d",
		"--ro-bind-try", "/etc/bash.bashrc", "/etc/bash.bashrc",
		"--ro-bind-try", "/etc/alternatives", "/etc/alternatives",
		// /etc/php carries the CLI php.ini + conf.d extension config for every
		// installed version. Without it the jailed `php` (and Composer / wp-cli)
		// loads ZERO conf.d extensions — the binary + .so files live under the
		// already-bound /usr, but PHP can't find its config, so a tenant sees a
		// minimal module set while root sees the full one (GH #277). Read-only;
		// php config holds no tenant secrets.
		"--ro-bind-try", "/etc/php", "/etc/php",
		// /opt/wp-cli holds the wp-cli phar; /usr/local/bin/wp (on PATH, under
		// the already-bound /usr) is a symlink into it. Without this bind the
		// symlink dangles inside the jail and `wp` is "command not found" even
		// though the host link is healthy — the tenant-visible half of GH #298.
		// Read-only; the phar is not a tenant secret.
		"--ro-bind-try", "/opt/wp-cli", "/opt/wp-cli",
		// Snuffleupagus (loaded by the php conf.d above) hard-fails if it can't
		// read its ruleset, so bind ONLY that subdir of the otherwise-hidden
		// /etc/jabali (bwrap auto-creates the /etc/jabali parent empty — panel.env
		// and the rest stay invisible). The rules aren't tenant secrets. Without
		// this, binding /etc/php would make CLI php FATAL instead of work (#277).
		"--ro-bind-try", "/etc/jabali/snuffleupagus", "/etc/jabali/snuffleupagus",
		"--ro-bind-data", strconv.Itoa(int(passwdFD)), "/etc/passwd",
		"--ro-bind-data", strconv.Itoa(int(groupFD)), "/etc/group",
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",
		"--tmpfs", "/run",
		"--tmpfs", "/var",
		// Mirror the host's /var/run -> /run symlink (GH #333). PHP's
		// mysqli/pdo_mysql default_socket is /var/run/mysqld/mysqld.sock on
		// Debian; without this symlink the bound /run/mysqld/mysqld.sock is
		// unreachable via that path inside the fresh /var tmpfs, so CLI PHP
		// (cron scripts, `php app.php`) fails mysqli_connect with "No such file
		// or directory" even though the same app works under FPM on the web.
		"--symlink", "/run", "/var/run",
		// Expose ONLY the MariaDB socket on the fresh /run tmpfs so a tenant can
		// run `mysql -u <dbuser> -p <db>` / import a .sql from the shell (GH #285).
		// The socket is world-connectable but MariaDB auth gates access, so a
		// tenant still needs valid DB credentials and only reaches DBs their user
		// is granted — same path phpMyAdmin uses. Nothing else under /run leaks.
		"--ro-bind-try", "/run/mysqld/mysqld.sock", "/run/mysqld/mysqld.sock",
		// The panel Redis socket, for CLI and cron apps (queue workers,
		// artisan, wp-cli with the object cache) that FPM can already reach as
		// the same uid (GH #2059). Redis auth gates it like MariaDB's: the
		// `default` user is off (ADR-0148), so a connection needs a tenant's
		// own ACL credential (t_<user>, GH #1016) and reaches only its keys.
		// The socket's group ACL (jabali-redis-clients) still applies.
		"--ro-bind-try", "/run/redis/redis.sock", "/run/redis/redis.sock",
	}
	if syslog {
		// ADR-0177, the admin's opt-in: journald's syslog socket at /dev/log,
		// so syslog() from jailed PHP (PHP Defense's incident lines) reaches
		// the journal. Only the socket; journald stamps each line with the
		// sender's uid, which the incident reader trusts (GH #2262), not the
		// text. After --dev, or the fresh /dev would hide it.
		argv = append(argv, "--ro-bind-try", sandboxLogSocket, "/dev/log")
	}
	argv = append(argv,
		"--bind", home, home,
		"--chdir", chdir,
		// Isolate everything, then re-share only the network so egress
		// (git/composer/wp-cli) keeps working. PID-namespace isolation
		// is what hides other tenants' processes.
		"--unshare-all",
		"--share-net",
		"--die-with-parent",
		// Build the sandbox env explicitly — don't leak the host's.
		"--clearenv",
		"--setenv", "HOME", home,
		"--setenv", "USER", name,
		"--setenv", "LOGNAME", name,
		"--setenv", "SHELL", shell,
		// Per-user CLI php wrapper first so `php`/Composer/wp-cli use the
		// user's pinned PHP version (GH #184), then the normal dirs.
		"--setenv", "PATH", home+"/.jabali/bin:/usr/local/bin:/usr/bin:/bin",
		"--setenv", "TERM", envOr("TERM", "xterm"),
	)
	if lang := os.Getenv("LANG"); lang != "" {
		argv = append(argv, "--setenv", "LANG", lang)
	}
	argv = append(argv, extra...)
	argv = append(argv, "--")
	argv = append(argv, inner...)
	return argv
}

// interactiveInner returns the post-`--` command for an SSH login: an
// sshd-forwarded command (`<shell> -c "<cmd>"`, used by scp/rsync/git-over-ssh
// and `ssh host cmd`) when invoked as `-c "<cmd>"`, else an interactive login
// shell. invokedArgs is os.Args[1:].
func interactiveInner(shell string, invokedArgs []string) []string {
	if len(invokedArgs) >= 2 && invokedArgs[0] == "-c" {
		return []string{shell, "-c", invokedArgs[1]}
	}
	return []string{shell, "-l"}
}

// filterPasswd returns /etc/passwd reduced to system accounts (uid <
// 1000) plus the connecting user's own row. Hides other tenants from
// enumeration inside the sandbox while keeping `id`, prompt expansion,
// and tool uid->name lookups working.
func filterPasswd(username string) ([]byte, error) {
	return filterColonFile("/etc/passwd", func(fields []string) bool {
		if len(fields) < 3 {
			return false
		}
		if fields[0] == username {
			return true
		}
		uid, err := strconv.Atoi(fields[2])
		return err == nil && uid < 1000
	})
}

// filterGroup returns /etc/group reduced to system groups (gid < 1000)
// plus the user's own group, www-data (the SSH-mode home group), and any
// group listing the user as a member.
func filterGroup(username string) ([]byte, error) {
	return filterColonFile("/etc/group", func(fields []string) bool {
		if len(fields) < 4 {
			return false
		}
		if fields[0] == username || fields[0] == "www-data" {
			return true
		}
		if gid, err := strconv.Atoi(fields[2]); err == nil && gid < 1000 {
			return true
		}
		for _, m := range strings.Split(fields[3], ",") {
			if m == username {
				return true
			}
		}
		return false
	})
}

// filterColonFile reads a colon-delimited file (passwd/group) and keeps
// only the lines whose split fields satisfy keep. Preserves order and a
// trailing newline.
func filterColonFile(path string, keep func(fields []string) bool) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		if keep(strings.Split(line, ":")) {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return []byte(b.String()), nil
}

// bindDataFD writes content into a pipe, closes the write end (so bwrap's
// --ro-bind-data read sees EOF), clears FD_CLOEXEC on the read end so it
// survives syscall.Exec, and returns the read-end fd. The caller MUST
// keep the returned *os.File alive until after exec — otherwise the GC
// finalizer closes the fd. passwd/group are far below the 64 KiB pipe
// buffer, so the single Write never blocks.
func bindDataFD(content []byte) (uintptr, *os.File, error) {
	if len(content) > 60000 {
		return 0, nil, fmt.Errorf("bind-data content too large (%d bytes)", len(content))
	}
	r, w, err := os.Pipe()
	if err != nil {
		return 0, nil, err
	}
	if _, err := w.Write(content); err != nil {
		r.Close()
		w.Close()
		return 0, nil, err
	}
	if err := w.Close(); err != nil {
		r.Close()
		return 0, nil, err
	}
	fd := r.Fd()
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_SETFD, 0); errno != 0 {
		r.Close()
		return 0, nil, fmt.Errorf("clear cloexec: %v", errno)
	}
	return fd, r, nil
}

// pickShell returns the interactive shell to run inside the sandbox.
// The user's /etc/passwd shell is this wrapper, so it can't be the
// source; prefer bash, fall back to sh.
func pickShell() string {
	for _, sh := range []string{"/bin/bash", "/usr/bin/bash", "/bin/sh"} {
		if fi, err := os.Stat(sh); err == nil && !fi.IsDir() {
			return sh
		}
	}
	return "/bin/sh"
}

// sandboxBwrapEnv is the env handed to the bwrap PROCESS itself (not the
// sandboxed shell — that one is built via --clearenv/--setenv). Kept
// minimal so bwrap inherits nothing sensitive.
func sandboxBwrapEnv() []string {
	return []string{"PATH=/usr/bin:/bin"}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// runtimeKeepAlive is a no-op that references the pipe files so the
// compiler can't consider them dead before syscall.Exec runs.
func runtimeKeepAlive(files []*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Fd()
		}
	}
}

// dispatchNspawn will read /etc/jabali/users/<username>/nspawn-
// image (per-user image pin) and sudo into the M13-shipped
// jabali-nspawn-enter helper. Step 3 follow-up.
func dispatchNspawn(_ []string) error {
	if fi, err := os.Stat("/usr/bin/systemd-nspawn"); err != nil || fi.IsDir() || fi.Mode()&0111 == 0 {
		return execNologin(fmt.Sprintf("systemd-nspawn not available at /usr/bin/systemd-nspawn (apt install systemd-container): %v", err))
	}
	if fi, err := os.Stat("/usr/bin/sudo"); err != nil || fi.IsDir() || fi.Mode()&0111 == 0 {
		return execNologin(fmt.Sprintf("sudo not available at /usr/bin/sudo: %v", err))
	}
	username, err := currentUsername()
	if err != nil {
		return execNologin(fmt.Sprintf("resolve current user: %v", err))
	}
	pinPath := filepath.Join("/etc/jabali/users", username, "nspawn-image")
	pinRaw, err := os.ReadFile(pinPath)
	if err != nil {
		return execNologin(fmt.Sprintf("read image pin %s: %v", pinPath, err))
	}
	image := strings.TrimSpace(string(pinRaw))
	if image == "" {
		return execNologin(fmt.Sprintf("image pin %s is empty", pinPath))
	}
	// TODO(M13 Step 3): sudo /usr/local/bin/jabali-nspawn-enter
	// <image>; the helper validates image against the allowlist
	// scan of /var/lib/jabali-nspawn/images/ + exec's
	// systemd-nspawn --ephemeral --image=<path> --bind=/home/<u>.
	return execNologin("M13 Step 1: nspawn dispatch not yet wired (Step 3 ships sudo bridge)")
}

// currentUser resolves the connecting identity from the real uid via
// /etc/passwd — deliberately NOT from $USER. The home-dir bind is keyed
// off this name, so trusting a client-settable env var could let one
// tenant bind another's home. sshd doesn't normally let the client set
// $USER, but the sandbox must not depend on that.
func currentUser() (name string, uid, gid int, home string, err error) {
	uid = os.Getuid()
	gid = os.Getgid()
	pw, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return "", uid, gid, "", err
	}
	want := strconv.Itoa(uid)
	for _, line := range strings.Split(string(pw), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < 6 {
			continue
		}
		if fields[2] == want {
			return fields[0], uid, gid, fields[5], nil
		}
	}
	return "", uid, gid, "", fmt.Errorf("uid %d not in /etc/passwd", uid)
}

// currentUsername returns just the login name (nspawn path). uid-derived
// for the same reason as currentUser — no $USER trust.
func currentUsername() (string, error) {
	name, _, _, _, err := currentUser()
	return name, err
}

// rootShellArgv builds the argv for root's real login shell, preserving
// sshd's invocation: a remote command (`shell -c "cmd"`, len(osArgs) > 1) keeps
// its args under a plain argv0; an interactive login gets a leading-dash argv0.
func rootShellArgv(base string, osArgs []string) []string {
	if len(osArgs) > 1 {
		return append([]string{base}, osArgs[1:]...)
	}
	return []string{"-" + base}
}

// execRootLoginShell replaces the process with a real root login shell
// (GH #658). Prefers /bin/bash, falls back to /bin/sh.
func execRootLoginShell() error {
	shell, base := "/bin/bash", "bash"
	if _, err := os.Stat(shell); err != nil {
		shell, base = "/bin/sh", "sh"
	}
	return syscall.Exec(shell, rootShellArgv(base, os.Args), os.Environ())
}

// execNologin replaces the current process with /usr/sbin/nologin.
// The reason string is logged to stderr so an operator inspecting
// auth.log sees why the wrapper bailed.
//
// Returns nil on successful exec replacement (which doesn't return
// at all). Returns the underlying error when nologin can't be
// invoked (missing binary; rare). Caller's main() prints the
// fallback-of-fallback diagnostic.
func execNologin(reason string) error {
	if reason != "" {
		fmt.Fprintf(os.Stderr, "jabali-ssh-shell: %s — falling back to nologin\n", reason)
	}
	if _, err := os.Stat(nologin); err != nil {
		// Belt-and-braces — write 'no shell' to STDERR (never
		// stdout) so the SSH client sees an explicit message even
		// when the system's nologin is broken. Critically, stderr
		// keeps this OFF the channel's data stream: an SFTP/scp
		// client that ended up running the shell (server's
		// `Subsystem sftp` didn't catch the request, so the client
		// fell back to sftp-over-shell) would otherwise read this
		// text as a binary protocol frame and die with "Received
		// message too long" (GH #211). stderr → the transfer fails
		// cleanly instead.
		_, _ = io.WriteString(os.Stderr, "This account is not configured for shell access.\n")
		return fmt.Errorf("nologin missing at %s: %w", nologin, err)
	}
	return syscall.Exec(nologin, []string{nologin}, os.Environ())
}
