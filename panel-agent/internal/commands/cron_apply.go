package commands

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/execspec"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
	"golang.org/x/sys/unix"
)

// cronApplyParams is the input for cron.apply command.
type cronApplyParams struct {
	UserID        string   `json:"user_id"`
	Username      string   `json:"username"`
	JobID         string   `json:"job_id"`
	Name          string   `json:"name"`
	Command       string   `json:"command"`
	Schedule      string   `json:"schedule"`
	OwnedDocroots []string `json:"owned_docroots"`
	OwnedDomains  []string `json:"owned_domains"`
	RunAsRoot     bool     `json:"run_as_root,omitempty"`
	// AllowShellScripts is set by the panel when the account's hosting package
	// includes SSH (GH #2290): the command may then run a .sh script inside the
	// account. Never honoured for a root job.
	AllowShellScripts bool `json:"allow_shell_scripts,omitempty"`
}

// cronShellPolicy is the command policy for a job: shell scripts only for a
// tenant job whose package includes SSH (GH #2290).
func cronShellPolicy(allow, runAsRoot bool) cronvalidate.Policy {
	return cronvalidate.Policy{ShellScripts: allow && !runAsRoot}
}

// cronSandboxWrapper runs a tenant cron command inside the same per-user
// bubblewrap/nspawn jail as SSH (GH #1458). Without it a cron that shells out
// (php passthru, python os.system, node child_process, wp eval) would reach an
// unsandboxed shell as the tenant uid, defeating the SSH sandbox's isolation.
const cronSandboxWrapper = "/usr/local/bin/jabali-ssh-shell"

// cronHomeForUser is the account's home directory — the containment root for
// python/node cron scripts (GH #1435). Tenant homes are /home/<username>; the
// root cron account is /root. Mirrors the panel-side derivation so the
// pre-accept gate and this defense-in-depth re-check agree.
func cronHomeForUser(username string) string {
	if username == "root" {
		return "/root"
	}
	return "/home/" + username
}

// cronApplyResponse is the output from cron.apply.
type cronApplyResponse struct {
	ServicePath string `json:"service_path"`
	TimerPath   string `json:"timer_path"`
	NoChange    bool   `json:"no_change,omitempty"`
}

func cronApplyHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p cronApplyParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	// Validate inputs
	if p.Username == "" {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "username required",
		}
	}
	// job_id is interpolated into root-written unit paths under
	// /etc/systemd/system (and the per-user units dir), so it must be
	// format-checked, not merely non-empty: a value like "../ssh" would make
	// this handler clobber /etc/systemd/system/ssh.service, and the remove
	// path unlink arbitrary *.service / *.timer files as root. panel-api only
	// ever passes DB-minted ULIDs today — this is the agent doing its own
	// last-line validation rather than trusting that to stay true.
	if !ulidRE.MatchString(p.JobID) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "job_id must be a 26-char ULID",
		}
	}

	// SECURITY: Validate cron name to prevent control character injection (defense-in-depth)
	if err := cronvalidate.ValidateCronName(p.Name); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("name validation failed: %v", err),
		}
	}

	if p.Command == "" {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "command required",
		}
	}
	if p.Schedule == "" {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "schedule required",
		}
	}

	// Re-validate command and schedule (defense-in-depth per spec §3 invariant).
	// ValidateAny routes curl/wget self-domain crons (GH #400 Part B) to the
	// http-trigger validator (gated on OwnedDomains); everything else stays
	// the wp/php closed set (gated on OwnedDocroots).
	cmds, err := cronvalidate.ValidateAnyMultiPolicy(p.Command, p.OwnedDocroots, p.OwnedDomains, cronHomeForUser(p.Username), cronShellPolicy(p.AllowShellScripts, p.RunAsRoot))
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("command validation failed: %v", err),
		}
	}

	if err := cronvalidate.ValidateSchedule(p.Schedule); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("schedule validation failed: %v", err),
		}
	}

	// Root cron branch (admin-only at API gate). Writes a SYSTEM-scoped
	// systemd unit at /etc/systemd/system/jabali-cron-<id>.{service,timer}
	// that runs the command as uid 0. Returns early; the per-user code
	// path below stays the canonical path for tenant crons.
	if p.RunAsRoot {
		return applyRootCron(ctx, p)
	}

	// Validate the username before touching the filesystem.
	if !usernameRe.MatchString(p.Username) || p.Username == "root" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid username"}
	}

	// Resolve user's UID
	u, err := lookupCronUser(p.Username)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeNotFound,
			Message: fmt.Sprintf("user %s not found: %v", p.Username, err),
		}
	}

	// Reject when another tenant's unit uses this job ID.
	owner, exists, oerr := tenantCronUnitOwner(p.JobID)
	if oerr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("read unit: %v", oerr)}
	}
	if exists && owner != p.Username {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "job id is in use by another job"}
	}

	groupName := p.Username
	if grp, err := user.LookupGroupId(u.Gid); err == nil {
		groupName = grp.Name
	}

	env, err := buildCronEnv(cmds, u.HomeDir)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("build cron spec: %v", err)}
	}
	service := buildCronServiceContent(p.JobID, cmds, p.Username, p.OwnedDocroots, groupName)
	return installCron(ctx, p, service, env, u)
}

var cronEnvDir = "/etc/jabali/cron"

func cronEnvPath(jobID string) string { return filepath.Join(cronEnvDir, jobID+".env") }

// The agent runs as root. As with ensureWorkersDir, never follow a symlink
// when preparing the directory for systemd's EnvironmentFile.
func ensureCronDir() error {
	if err := os.MkdirAll(cronEnvDir, 0o700); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := unix.Lstat(cronEnvDir, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("%s is not a directory", cronEnvDir)
	}
	if int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid() {
		return fmt.Errorf("unexpected owner of %s", cronEnvDir)
	}
	if st.Mode&0o7777 != 0o700 {
		return os.Chmod(cronEnvDir, 0o700)
	}
	return nil
}

// A matching existing file is reused by writeWorkerFile. Check its
// ownership too before accepting it as the agent's spec.
func writeCronEnv(path string, env []byte) (bool, error) {
	if err := ensureCronDir(); err != nil {
		return false, fmt.Errorf("prepare cron directory: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err == nil {
		if st.Mode&unix.S_IFMT == unix.S_IFREG && (int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid()) {
			return false, fmt.Errorf("unexpected owner of %s", path)
		}
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("stat cron spec: %w", err)
	}
	return writeWorkerFile(path, env, 0o600)
}

func buildCronEnv(cmds []*cronvalidate.Command, home string) ([]byte, error) {
	var env strings.Builder
	for i, cmd := range cmds {
		if cmd.Kind == cronvalidate.KindHTTPTrigger {
			fmt.Fprintf(&env, "%s_%d=%s\n", execspec.HTTPTriggerURL, i, base64.StdEncoding.EncodeToString([]byte(cmd.URL)))
			continue
		}
		spec := execspec.Spec{V: execspec.Version, Argv: cmd.Argv, Workdir: home}
		if err := execspec.Validate(spec, home); err != nil {
			return nil, fmt.Errorf("command %d: %w", i, err)
		}
		encoded, err := execspec.Encode(spec)
		if err != nil {
			return nil, fmt.Errorf("command %d: %w", i, err)
		}
		fmt.Fprintf(&env, "%s_%d=%s\n", execspec.EnvVar, i, encoded)
	}
	return []byte(env.String()), nil
}

// installCron publishes the required spec before either unit. A command
// edit can change just the spec, leaving the timer and service untouched.
func installCron(ctx context.Context, p cronApplyParams, serviceContent string, env []byte, tenant *user.User) (any, error) {
	servicePath := filepath.Join(rootCronUnitDir, cronUnitName(p.JobID))
	timerPath := filepath.Join(rootCronUnitDir, fmt.Sprintf("jabali-cron-%s.timer", p.JobID))
	timerContent, tcErr := buildCronTimerContent(p.JobID, p.Schedule)
	if tcErr != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("translate schedule %q to OnCalendar: %v", p.Schedule, tcErr),
		}
	}

	envChanged, err := writeCronEnv(cronEnvPath(p.JobID), env)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write cron spec: %v", err)}
	}
	serviceChanged, err := writeWorkerFile(servicePath, []byte(serviceContent), 0o644)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write service: %v", err)}
	}
	timerChanged, err := writeWorkerFile(timerPath, []byte(timerContent), 0o644)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write timer: %v", err)}
	}
	if tenant != nil {
		if deleteLegacyCronUnits(tenant.HomeDir, p.JobID) {
			stopLegacyUserManager(ctx, tenant)
		}
	}
	if !envChanged && !serviceChanged && !timerChanged {
		if props, err := cronUnitProps(ctx, systemCronScope(), filepath.Base(timerPath), "ActiveState", "UnitFileState"); err == nil && cronTimerHealthy(props) {
			return &cronApplyResponse{ServicePath: servicePath, TimerPath: timerPath, NoChange: true}, nil
		}
	}
	if tenant != nil {
		if err := ensurePAMCronConfig(ctx); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("ensure PAM config: %v", err)}
		}
	}

	if out, err := execCommandContext(ctx, "systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("daemon-reload: %v: %s", err, out)}
	}
	if out, err := execCommandContext(ctx, "systemctl", "enable", "--now", filepath.Base(timerPath)).CombinedOutput(); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("enable timer: %v: %s", err, out)}
	}

	return &cronApplyResponse{
		ServicePath: servicePath,
		TimerPath:   timerPath,
	}, nil
}

// systemd lets user@.service take 2 minutes to stop, longer than the panel
// gives the whole call.
var legacyUserManagerStopTimeout = 10 * time.Second

// The running user manager keeps the deleted timer in memory.
func stopLegacyUserManager(ctx context.Context, u *user.User) {
	uid, err := strconv.Atoi(u.Uid)
	if err != nil || uid < 1000 {
		return
	}
	stopCtx, cancel := context.WithTimeout(ctx, legacyUserManagerStopTimeout)
	defer cancel()
	if out, err := execCommandContext(stopCtx, "systemctl", "stop", fmt.Sprintf("user@%d.service", uid)).CombinedOutput(); err != nil {
		slog.WarnContext(ctx, "stop legacy user manager failed", "username", u.Username, "uid", uid, "err", err, "output", string(out))
	}
}

// deleteLegacyCronUnits removes a job's legacy user-unit files from the
// home directory. Every directory component is opened with
// O_NOFOLLOW|O_DIRECTORY so a symlink on the path stops the walk and
// nothing is deleted through one. Regular files and symlinks in the final
// directories are unlinked. It reports whether any unlink succeeded.
func deleteLegacyCronUnits(home, jobID string) bool {
	hf, err := os.OpenFile(home, os.O_RDONLY, 0)
	if err != nil {
		return false
	}
	defer hf.Close()

	cfgFd, err := unixOpenatDirectory(int(hf.Fd()), ".config")
	if err != nil {
		return false
	}
	defer unix.Close(cfgFd)

	sdFd, err := unixOpenatDirectory(cfgFd, "systemd")
	if err != nil {
		return false
	}
	defer unix.Close(sdFd)

	userFd, err := unixOpenatDirectory(sdFd, "user")
	if err != nil {
		return false
	}
	defer unix.Close(userFd)

	base := "jabali-cron-" + jobID
	removed := false
	for _, name := range []string{base + ".service", base + ".timer"} {
		if unlinkIfSafe(userFd, name) {
			removed = true
		}
	}

	if wantsFd, err := unixOpenatDirectory(userFd, "timers.target.wants"); err == nil {
		defer unix.Close(wantsFd)
		if unlinkIfSafe(wantsFd, base+".timer") {
			removed = true
		}
	}
	return removed
}

// unixOpenatDirectory opens name under dirfd as a directory, refusing
// symlinks. Returns the opened fd or an error.
func unixOpenatDirectory(dirfd int, name string) (int, error) {
	return unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

// unlinkIfSafe unlinks name under dirfd if it is a regular file or a
// symlink (both are safe to unlink; a symlinked directory would have
// been caught by unixOpenatDirectory above).
func unlinkIfSafe(dirfd int, name string) bool {
	var st unix.Stat_t
	if unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
		return false
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG && st.Mode&unix.S_IFMT != unix.S_IFLNK {
		return false
	}
	return unix.Unlinkat(dirfd, name, 0) == nil
}

// escapeSystemdSpecifiers doubles every % so account-supplied values do not
// expand as systemd specifiers (%u, %h, %I etc.) when placed in the unit file.
func escapeSystemdSpecifiers(s string) string {
	return strings.ReplaceAll(s, "%", "%%")
}

const pamCronConfig = `# jabali tenant cron jobs: sets the login uid only (no logind session).
auth     required  pam_deny.so
account  required  pam_permit.so
session  optional  pam_loginuid.so
`

// ensurePAMCronConfig writes /etc/pam.d/jabali-cron if it does not exist
// or its content differs from the expected config.
func ensurePAMCronConfig(ctx context.Context) error {
	existing, err := os.ReadFile(pamCronConfigPath)
	if err == nil && string(existing) == pamCronConfig {
		return nil
	}
	slog.WarnContext(ctx, "writing PAM cron config", "path", pamCronConfigPath)
	if err := writeFileAtomically(pamCronConfigPath, []byte(pamCronConfig), 0644); err != nil {
		return fmt.Errorf("write %s: %w", pamCronConfigPath, err)
	}
	return nil
}

// buildCronServiceContent generates the systemd service unit content. GH #1435:
// a job may carry several validated commands; each renders as its own ExecStart=
// line. Type=oneshot runs them in order and stops at the first failure — so a
// tenant can run an ordered sequence (generate then import) in one unit.
func buildCronServiceContent(jobID string, cmds []*cronvalidate.Command, username string, ownedDocroots []string, groupName string) string {
	var execLines []string
	// Gate the unit on every distinct owned docroot referenced across the
	// commands existing (GH #403), so a missing docroot skips the whole job
	// cleanly with no audited shell exec.
	seenDoc := map[string]bool{}
	var condDocroots []string
	for i, cmd := range cmds {
		// The HTTP validator supplies the absolute jabali CLI path. Other
		// commands run in the same per-user sandbox as Run now.
		if cmd.Kind == cronvalidate.KindHTTPTrigger {
			execLines = append(execLines, fmt.Sprintf("ExecStart=%s cron http-trigger --url-env %d", cmd.Argv[0], i))
		} else {
			execLines = append(execLines, fmt.Sprintf("ExecStart=%s --exec-spec %d", cronSandboxWrapper, i))
		}

		for i, arg := range cmd.Argv[1:] {
			// Consider bare /-paths (php script arg, two-token `--path <dir>`) and
			// the glued `--path=<dir>` form (the common wp shape) — so a deleted
			// docroot skips the whole job cleanly (GH #403) rather than erroring.
			cand := ""
			switch {
			case strings.HasPrefix(arg, "/"):
				cand = arg
			case strings.HasPrefix(arg, "--path="):
				cand = strings.TrimPrefix(arg, "--path=")
			case arg == "--path" && i+2 < len(cmd.Argv):
				cand = cmd.Argv[i+2] // i is index within Argv[1:]; +2 hits the value in Argv
			}
			if cand == "" {
				continue
			}
			for _, od := range ownedDocroots {
				if (cand == od || strings.HasPrefix(cand, od+"/")) && !seenDoc[od] {
					seenDoc[od] = true
					condDocroots = append(condDocroots, od)
				}
			}
		}
	}
	execStart := strings.Join(execLines, "\n")

	// If we have a docroot, gate the whole unit on it existing via a
	// systemd [Unit] condition (GH #403). This REPLACES the former
	// `ExecStartPre=/usr/local/libexec/jabali/cron-precheck <docroot>` bash
	// helper: that helper spawned a `bash` execve on EVERY cron fire, run
	// inside the tenant's per-user systemd manager, which
	// the M33 `jabali_susp_exec` auditd rule tagged -> a tenant with several
	// crons tripped the "Suspicious exec burst" detector with jabali's own
	// machinery. ConditionPathIsDirectory does the same docroot check in the
	// systemd manager (no exec): a missing docroot skips the unit cleanly,
	// same outcome as the precheck's exit 1, without an audited shell.
	condDocroot := ""
	for _, od := range condDocroots {
		condDocroot += "ConditionPathIsDirectory=" + escapeSystemdSpecifiers(od) + "\n"
	}

	// ExecSearchPath puts the per-user wrapper dir FIRST in systemd's binary
	// search for ExecStart= (GH #299). systemd resolves the ExecStart binary
	// against the MANAGER's path, NOT Environment=PATH — so a bare `php`
	// resolved to /usr/bin/php (system default), ignoring the user's pinned
	// version, and `php8.5` only worked because /usr/bin/php8.5 happened to
	// exist. With .jabali/bin first, bare `php` follows the user's pinned
	// wrapper (.jabali/bin/php -> their version) and `php8.5` follows
	// .jabali/bin/php8.5. A version installed NOWHERE yields a clean 203/EXEC
	// failure — never a silent wrong-version run.
	//
	// ExecSearchPath REPLACES the default search path, it does not prepend to
	// it (JAB-182). Listing only binDir therefore made every bare command that
	// is NOT a jabali wrapper unresolvable — `wp`, `git`, `rsync`, `node`,
	// `composer` — each failing 203/EXEC before the job ran a single line.
	// Measured on a host: 5,650 silent failures in 30 days. Only `php*` worked,
	// because those are exactly the names .jabali/bin provides, which is what
	// made it look like the path was falling through to /usr/bin when it was
	// not. Verified with systemd 255:
	//
	//   systemd-run --property=ExecSearchPath=/tmp/empty --wait wp --version
	//     -> 203     (and bare `git` likewise, though it is in /usr/bin)
	//   systemd-run --wait wp --version
	//     -> runs
	//
	// So the wrapper dir goes first and the standard system dirs follow — the
	// same list as Environment=PATH, built from one variable so the two cannot
	// drift apart again. Environment=PATH is still needed separately because
	// wp's `#!/usr/bin/env php` shebang reads the running process's PATH, not
	// ExecSearchPath. (GH #184, #256, #299, JAB-182.)
	binDir := "/home/" + username + "/.jabali/bin"
	searchPath := binDir + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin"
	// SyslogIdentifier= tags every line the job writes, so Run now and the
	// log find a last line written without a newline, which journald can't
	// tie to the unit (GH #2120; see systemCronScope).
	return fmt.Sprintf(`[Unit]
Description=Jabali cron job %s
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=1
StartLimitBurst=1
%s
[Service]
Type=oneshot
RemainAfterExit=no
User=%s
Group=%s
Slice=%s
ExecSearchPath=%s
Environment=PATH=%s
EnvironmentFile=%s
WorkingDirectory=~
SyslogIdentifier=%s
PAMName=jabali-cron
%s
`, jobID, condDocroot,
		escapeSystemdSpecifiers(username), escapeSystemdSpecifiers(groupName), escapeSystemdSpecifiers(agentwire.UserSliceName(username)),
		searchPath,
		searchPath,
		cronEnvPath(jobID),
		cronSyslogIdentifier(jobID),
		execStart)
}

// buildCronTimerContent generates the systemd timer unit content. The
// stored schedule is 5-field POSIX cron; systemd OnCalendar= needs
// systemd-calendar format (cron syntax yields "Loaded: bad-setting" and
// the timer never fires), so translate it via cronvalidate.
func buildCronTimerContent(jobID, schedule string) (string, error) {
	onCalendars, err := cronvalidate.CronToSystemdCalendars(schedule)
	if err != nil {
		return "", err
	}
	calendarLines := make([]string, 0, len(onCalendars))
	for _, calendar := range onCalendars {
		calendarLines = append(calendarLines, "OnCalendar="+calendar)
	}
	return fmt.Sprintf(`[Unit]
Description=Jabali cron timer for %s

[Timer]
%s
Persistent=true
Unit=jabali-cron-%s.service

[Install]
WantedBy=timers.target
`, jobID, strings.Join(calendarLines, "\n"), jobID), nil
}

func cronTimerHealthy(props map[string]string) bool {
	return props["ActiveState"] == "active" && props["UnitFileState"] == "enabled"
}

var rootCronUnitDir = "/etc/systemd/system"

var pamCronConfigPath = "/etc/pam.d/jabali-cron"

// applyRootCron renders + installs a SYSTEM-scoped systemd timer for
// an admin-created root cron. The unit lives under /etc/systemd/system/
// and runs as root (no User= directive). Idempotent: returns no_change
// when the on-disk files already match.
func applyRootCron(ctx context.Context, p cronApplyParams) (any, error) {
	// Refuse when the unit already exists and belongs to a tenant.
	if owner, exists, oerr := tenantCronUnitOwner(p.JobID); oerr != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("read unit: %v", oerr)}
	} else if exists && owner != "" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "job id is in use by a tenant job"}
	}

	// Re-run validation that the user-path also enforces. We do NOT
	// call cronvalidate.ValidateCommand with OwnedDocroots because
	// root crons don't have a tenant docroot; the validator's
	// purpose there is to block escaping into other tenants' dirs.
	// Root has no such constraint by definition.
	if err := cronvalidate.ValidateSchedule(p.Schedule); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("schedule validation failed: %v", err),
		}
	}

	lines := strings.Split(cronvalidate.NormalizeMultiCommand(p.Command), "\n")
	var env strings.Builder
	for i, line := range lines {
		fmt.Fprintf(&env, "%s_%d=%s\n", execspec.RootCron, i, base64.StdEncoding.EncodeToString([]byte(line)))
	}
	return installCron(ctx, p, buildRootCronServiceContent(p.JobID, len(lines)), []byte(env.String()), nil)
}

// buildRootCronServiceContent renders a system-scoped service that
// runs the user-supplied command as root. We deliberately do NOT add
// a User= directive; the unit inherits the system root context.
//
// Hardening:
//   - PrivateTmp=true so a cron run can't poke at another service's
//     /tmp state.
//   - ProtectSystem=strict, ProtectHome=read-only: read-only views
//     of /usr, /boot, /etc by default; writes need explicit
//     ReadWritePaths. The operator can lift those by editing the
//     unit (defaults are intentionally restrictive).
//   - NoNewPrivileges=true.
//   - Output goes to the journal (systemd's default), where the panel's
//     log view and Run now read it, as for a tenant job. It used to be
//     appended to /var/log/jabali/cron/root/<jobid>.log, a directory
//     nothing created, so every run failed with 209/STDOUT before the
//     command started.
func buildRootCronServiceContent(jobID string, count int) string {
	execLines := make([]string, count)
	for i := range execLines {
		execLines[i] = fmt.Sprintf("ExecStart=%s --exec-root-line %d", cronSandboxWrapper, i)
	}
	return fmt.Sprintf(`[Unit]
Description=Jabali root cron job %s
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
EnvironmentFile=%s
%s
PrivateTmp=true
ProtectSystem=strict
ProtectHome=read-only
NoNewPrivileges=true
ReadWritePaths=/var/log /var/lib /var/cache /tmp

[Install]
WantedBy=multi-user.target
`, jobID, cronEnvPath(jobID), strings.Join(execLines, "\n"))
}

func init() {
	Default.Register("cron.apply", cronApplyHandler)
}

// writeUnitInScope writes content to an in-home unit file via a temp file +
// renameat, all through the escape-proof filesafe scope, owned by the user
// (Gitea #475). Mirrors the .ssh/authorized_keys atomic write.
func writeUnitInScope(scope *filesafe.Scope, path string, content []byte, uid, gid int) error {
	tmp := path + ".tmp"
	_ = scope.RemoveInScope(tmp, false)
	f, err := scope.CreateExclInScope(tmp, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		_ = scope.RemoveInScope(tmp, false)
		return err
	}
	if err := f.Chown(uid, gid); err != nil {
		_ = f.Close()
		_ = scope.RemoveInScope(tmp, false)
		return err
	}
	if err := f.Close(); err != nil {
		_ = scope.RemoveInScope(tmp, false)
		return err
	}
	return scope.RenameInScope(tmp, path)
}
