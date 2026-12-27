package commands

// GH #2878: an account's background workers. Each is a system unit
// jabali-worker-<ULID>.service that runs `jabali-ssh-shell --exec-spec` as
// the account, in the same sandbox as its SSH shell and cron jobs. The
// command (argv, env, workdir) is in the root-only spec file
// <workersDir>/<ULID>.spec, never in the unit, so env values (secrets) stay
// root-only at rest.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// workersDir holds the spec files, root:root 0700. A var for tests.
var workersDir = "/etc/jabali/workers"

const workerUnitPrefix = "jabali-worker-"

func workerUnitName(jobID string) string { return workerUnitPrefix + jobID + ".service" }

func workerUnitPath(jobID string) string { return filepath.Join(systemdRoot(), workerUnitName(jobID)) }

func workerSpecPath(jobID string) string { return filepath.Join(workersDir, jobID+".spec") }

// workerPendingPath marks a change systemd has not taken yet (see worker.apply).
func workerPendingPath(jobID string) string { return filepath.Join(workersDir, jobID+".pending") }

// workerAccount checks the username every worker verb takes: the tenant
// shape, not root, an existing account, uid 1000 or above.
func workerAccount(username string) (*user.User, error) {
	if !usernameRe.MatchString(username) || username == "root" {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid username"}
	}
	u, err := lookupCronUser(username)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: fmt.Sprintf("user %s not found", username)}
	}
	if uid, err := strconv.Atoi(u.Uid); err != nil || uid < 1000 {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("user %s is not a hosting account (uid below 1000)", username)}
	}
	return u, nil
}

// workerJobAccount runs the job id and username checks of a per-job verb.
func workerJobAccount(jobID, username string) (*user.User, error) {
	if !ulidRE.MatchString(jobID) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "job_id must be a 26-char ULID"}
	}
	return workerAccount(username)
}

// workerUnitOwner returns the User= of a worker's unit file, as
// tenantCronUnitOwner does for a cron unit: exists is false when there is
// no file; a symlink or other non-regular file is an error.
func workerUnitOwner(jobID string) (owner string, exists bool, err error) {
	path := workerUnitPath(jobID)
	info, lerr := os.Lstat(path)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return "", false, nil
		}
		return "", false, lerr
	}
	if info.Mode()&os.ModeType != 0 {
		return "", false, errors.New("worker unit file is not a regular file")
	}
	data, rerr := os.ReadFile(path)
	if rerr != nil {
		return "", false, rerr
	}
	return userLineForUnit(data), true, nil
}

// workerOwnerCheck refuses a job whose unit belongs to another account.
func workerOwnerCheck(jobID, username string) (exists bool, err error) {
	owner, exists, oerr := workerUnitOwner(jobID)
	if oerr != nil {
		return false, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("read unit: %v", oerr)}
	}
	if exists && owner != username {
		return false, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "job id is in use by another account"}
	}
	return exists, nil
}

// scanWorkerUnits walks the systemd root and returns every regular
// jabali-worker-<ULID>.service file with the User= it names, in name order.
//
// A unit file that cannot be read is skipped, unless strict: then it is an
// error, for callers that must not miss a unit (a name about to be reused).
func scanWorkerUnits(strict bool) ([]agentwire.WorkerUnit, error) {
	units := []agentwire.WorkerUnit{}
	entries, err := os.ReadDir(systemdRoot())
	if err != nil {
		if os.IsNotExist(err) {
			return units, nil
		}
		return nil, err
	}
	for _, e := range entries {
		name := e.Name()
		id, ok := strings.CutPrefix(name, workerUnitPrefix)
		if !ok {
			continue
		}
		id, ok = strings.CutSuffix(id, ".service")
		if !ok || !ulidRE.MatchString(id) || !e.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(systemdRoot(), name))
		if err != nil {
			if strict {
				return nil, fmt.Errorf("read %s: %w", name, err)
			}
			continue
		}
		units = append(units, agentwire.WorkerUnit{JobID: id, Username: userLineForUnit(data)})
	}
	return units, nil
}

// listAllWorkerUnits returns every worker unit on the host and its owner.
func listAllWorkerUnits() ([]agentwire.WorkerUnit, error) { return scanWorkerUnits(false) }

// listWorkerJobIDs returns the job ids of the account's worker units, by
// the User= of each regular jabali-worker-<ULID>.service file, in name order.
func listWorkerJobIDs(username string) ([]string, error) {
	return listWorkerJobIDsStrict(username, false)
}

func listWorkerJobIDsStrict(username string, strict bool) ([]string, error) {
	ids := []string{}
	units, err := scanWorkerUnits(strict)
	if err != nil {
		return nil, err
	}
	for _, u := range units {
		if u.Username == username {
			ids = append(ids, u.JobID)
		}
	}
	return ids, nil
}

// workerUnitOpts is what a worker's unit is rendered from. It has no argv,
// env or workdir field on purpose: those live only in the spec file.
type workerUnitOpts struct {
	JobID       string
	Username    string
	Group       string
	SpecPath    string
	Restart     string
	RestartSec  int
	MemoryMaxMB *int
	CPUQuotaPct *int
}

// renderWorkerUnit renders a worker's system unit. User=, Group= and Slice=
// are built as cron.apply builds them for a tenant cron job. ConditionPathExists
// keeps a unit started at boot or by Restart= from running without its PAM file:
// PAM would fall back to pam.d/other, whose pam_systemd moves the process out of
// the worker's cgroup.
func renderWorkerUnit(o workerUnitOpts) string {
	var limits strings.Builder
	if o.MemoryMaxMB != nil {
		fmt.Fprintf(&limits, "MemoryMax=%dM\n", *o.MemoryMaxMB)
	}
	if o.CPUQuotaPct != nil {
		fmt.Fprintf(&limits, "CPUQuota=%d%%\n", *o.CPUQuotaPct)
	}
	return fmt.Sprintf(`[Unit]
Description=Jabali background worker %s
After=network-online.target mariadb.service redis-server.service
Wants=network-online.target
ConditionPathExists=%s
StartLimitIntervalSec=300
StartLimitBurst=10

[Service]
Type=simple
User=%s
Group=%s
Slice=%s
EnvironmentFile=%s
ExecStart=%s --exec-spec
Restart=%s
RestartSec=%d
KillMode=control-group
TimeoutStopSec=30
NoNewPrivileges=yes
InaccessiblePaths=-/run/dbus/system_bus_socket
InaccessiblePaths=-/run/php
PAMName=jabali-cron
SyslogIdentifier=%s
%s
[Install]
WantedBy=multi-user.target
`, o.JobID,
		pamCronConfigPath,
		escapeSystemdSpecifiers(o.Username), escapeSystemdSpecifiers(o.Group), escapeSystemdSpecifiers(agentwire.UserSliceName(o.Username)),
		escapeSystemdSpecifiers(o.SpecPath),
		cronSandboxWrapper,
		o.Restart, o.RestartSec,
		strings.TrimSuffix(workerUnitName(o.JobID), ".service"),
		limits.String())
}

// workerSpecFile is the spec file's content: one EnvironmentFile= line.
func workerSpecFile(b64 string) []byte {
	return []byte("JABALI_EXEC_SPEC=" + b64 + "\n")
}

// ensureWorkersDir makes the spec directory root-only (the agent runs as
// root) and refuses one that is a symlink or not a directory.
func ensureWorkersDir() error {
	if err := os.MkdirAll(workersDir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(workersDir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", workersDir)
	}
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(workersDir, 0o700)
	}
	return nil
}

// writeWorkerFile writes content to path through a temp file and a rename,
// unless a regular file with that content and mode is there already. On any
// error the temp file is removed and path is left as it was.
func writeWorkerFile(path string, content []byte, perm os.FileMode) (changed bool, err error) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm() == perm && filesMatch(path, content) {
		return false, nil
	}
	// CreateTemp makes the file 0600, so a spec is never readable by others.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-worker-")
	if err != nil {
		return false, err
	}
	name := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Chmod(name, perm); err != nil {
		return false, err
	}
	if err := os.Rename(name, path); err != nil {
		return false, err
	}
	done = true
	return true, nil
}

// workerSystemctl runs `systemctl <args>` and wraps a failure with its output
// (systemd's own text: the unit holds no secrets).
func workerSystemctl(ctx context.Context, args ...string) error {
	if out, err := execCommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// workerActiveState is the unit's ActiveState, or "" when it can't be read.
func workerActiveState(ctx context.Context, jobID string) string {
	props, err := cronUnitProps(ctx, systemCronScope(), workerUnitName(jobID), "ActiveState")
	if err != nil {
		return ""
	}
	return props["ActiveState"]
}

// removeWorkerUnit stops and disables a worker, deletes its unit, spec and
// pending marker (those exact names) and reloads systemd. removed says
// whether any file was there. A unit systemd no longer knows is not an
// error; another stop or disable failure is returned after the cleanup.
func removeWorkerUnit(ctx context.Context, jobID string) (removed bool, err error) {
	name := workerUnitName(jobID)
	stopErr := workerSystemctl(ctx, "stop", name)
	disableErr := workerSystemctl(ctx, "disable", name)
	for _, path := range []string{workerUnitPath(jobID), workerSpecPath(jobID), workerPendingPath(jobID)} {
		switch err := os.Remove(path); {
		case err == nil:
			removed = removed || path != workerPendingPath(jobID)
		case !errors.Is(err, os.ErrNotExist):
			return removed, fmt.Errorf("remove %s: %w", path, err)
		}
	}
	if err := workerSystemctl(ctx, "daemon-reload"); err != nil {
		return removed, err
	}
	for _, err := range []error{stopErr, disableErr} {
		if !workerUnitGone(err) {
			return removed, err
		}
	}
	return removed, nil
}

// removeUserWorkerUnits removes every worker unit whose User= is username,
// so none keeps running, or starts at boot, under a name another account
// can later take (user.delete, user.rename). Best effort: failures are logged.
func removeUserWorkerUnits(ctx context.Context, username string) {
	if err := removeUserWorkerUnitsStrict(ctx, username); err != nil {
		slog.Default().Warn("removeUserWorkerUnits: incomplete", "error", err)
	}
}

// removeUserWorkerUnitsStrict is removeUserWorkerUnits for a name about to be
// given to an account (user.create, user.rename): it returns an error when
// the units cannot be listed or read, or one cannot be removed, so the caller
// can refuse instead of letting an old unit run as the new account.
func removeUserWorkerUnitsStrict(ctx context.Context, username string) error {
	ids, err := listWorkerJobIDsStrict(username, true)
	if err != nil {
		return fmt.Errorf("list worker units: %w", err)
	}
	var failed []error
	for _, id := range ids {
		// Stop first and keep the files when it fails: removeWorkerUnit
		// deletes them even then, and a retry that no longer finds the unit
		// would let it run on as the new account.
		if err := workerSystemctl(ctx, "stop", workerUnitName(id)); !workerUnitGone(err) {
			failed = append(failed, fmt.Errorf("stop worker %s: %w", id, err))
			continue
		}
		if _, err := removeWorkerUnit(ctx, id); err != nil {
			failed = append(failed, fmt.Errorf("remove worker %s: %w", id, err))
		}
	}
	return errors.Join(failed...)
}

// workerUnitGone reports whether a systemctl failure only says the unit is
// not there, which remove treats as done.
func workerUnitGone(err error) bool {
	if err == nil {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "not loaded") || strings.Contains(s, "does not exist")
}
