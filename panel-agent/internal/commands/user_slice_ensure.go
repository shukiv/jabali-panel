package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// userSliceUsernameRegex validates the strict username format: ^[a-z][a-z0-9_-]{0,31}$
// (no leading underscore, unlike the general POSIX regex)
var userSliceUsernameRegex = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// userSliceEnsureParams is the input shape for user.slice.ensure.
type userSliceEnsureParams struct {
	Username string `json:"username"`
}

// userSliceEnsureResponse is the output shape for user.slice.ensure.
type userSliceEnsureResponse struct {
	Username        string `json:"username"`
	SliceUnitPath   string `json:"slice_unit_path"`
	FPMDropinPath   string `json:"fpm_dropin_path"`
	LoginDropinPath string `json:"login_dropin_path"`
	UID             int    `json:"uid"`
	NoChange        bool   `json:"no_change,omitempty"`
	// LegacySlicePending is true while the pre-escaping slice of a dash-named
	// account still holds tasks, so its cleanup is waiting for a later tick.
	LegacySlicePending bool `json:"legacy_slice_pending,omitempty"`
}

// testMutex protects runCmd and systemdRoot variables for test isolation.
var testMutex sync.Mutex

// runCmd can be overridden in tests. In production, it dispatches to the OS.
var runCmd = func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	cmd := execCommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// systemdRoot can be overridden in tests via JABALI_SYSTEMD_ROOT env var.
var systemdRoot = func() string {
	if root := os.Getenv("JABALI_SYSTEMD_ROOT"); root != "" {
		return root
	}
	return "/etc/systemd/system"
}

func userSliceEnsureHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p userSliceEnsureParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	// Validate username format: ^[a-z][a-z0-9_-]{0,31}$
	// (note: slightly stricter than usernameRegex which allows leading _)
	if !userSliceUsernameRegex.MatchString(p.Username) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("invalid username %q: must match ^[a-z][a-z0-9_-]{0,31}$", p.Username),
		}
	}

	userLock, err := acquireUserLifecycleLock(p.Username, false)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("user lifecycle lock failed: %v", err)}
	}
	defer userLock.Close()
	if !osUserExists(p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: fmt.Sprintf("user %s does not exist", p.Username)}
	}

	// Resolve uid via id -u
	testMutex.Lock()
	runCmdFn := runCmd
	testMutex.Unlock()

	stdout, _, err := runCmdFn(ctx, "id", "-u", p.Username)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeNotFound,
			Message: fmt.Sprintf("user %s does not exist on the host", p.Username),
		}
	}

	uid, err := strconv.Atoi(strings.TrimSpace(string(stdout)))
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("failed to parse uid: %v", err),
		}
	}

	// #430: tenants must NOT be in the shared www-data group (cross-tenant read).
	// Self-healing: remove the membership every reconcile so a tenant created on an
	// older build is migrated out. Best-effort — gpasswd -d errors if not a member,
	// which is the desired end state anyway.
	if _, _, gErr := runCmdFn(ctx, "gpasswd", "-d", p.Username, "www-data"); gErr != nil {
		_ = gErr
	}

	// GH #410 follow-up: ensure every tenant is in jabali-redis-clients so its
	// php-fpm workers can open /run/redis/redis.sock for the jabali-cache object
	// cache. Membership grants ONLY the right to attempt a connection — ADR-0148
	// locks the default Redis user, so nothing is reachable without the per-site
	// ACL user — hence it is safe for all tenants. Self-healing here fixes
	// migrated / reprovisioned accounts that dropped out of the one-shot
	// cache-enable path and silently hit "Permission denied" on the socket.
	// Group membership is fixed at fpm-master start, so restart the master ONLY
	// when we just added it (never per tick).
	if out, _, idErr := runCmdFn(ctx, "id", "-nG", p.Username); idErr == nil {
		inRedisGroup := false
		for _, g := range strings.Fields(string(out)) {
			if g == "jabali-redis-clients" {
				inRedisGroup = true
				break
			}
		}
		if !inRedisGroup {
			_, _, _ = runCmdFn(ctx, "groupadd", "-f", "jabali-redis-clients")
			if _, _, uErr := runCmdFn(ctx, "usermod", "-aG", "jabali-redis-clients", p.Username); uErr == nil {
				_, _, _ = runCmdFn(ctx, "systemctl", "restart", "jabali-fpm@"+p.Username+".service")
			}
		}
	}

	testMutex.Lock()
	systemdRootFn := systemdRoot
	testMutex.Unlock()
	root := systemdRootFn()

	// Compute paths
	sliceUnitPath := filepath.Join(root, agentwire.UserSliceName(p.Username))
	fpmDropinDir := filepath.Join(root, fmt.Sprintf("jabali-fpm@%s.service.d", p.Username))
	fpmDropinPath := filepath.Join(fpmDropinDir, "slice.conf")
	loginDropinDir := filepath.Join(root, fmt.Sprintf("user@%d.service.d", uid))
	loginDropinPath := filepath.Join(loginDropinDir, "jabali.conf")

	sliceContent := buildSliceUnitContent(p.Username)
	fpmDropinContent := buildFPMDropinContent(p.Username)

	// Refuse system accounts; hosting accounts only.
	if p.Username == "root" || uid < 1000 {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "hosting accounts only"}
	}

	changed := false

	// Write slice unit
	if !filesMatch(sliceUnitPath, []byte(sliceContent)) {
		if err := writeFileAtomically(sliceUnitPath, []byte(sliceContent), 0644); err != nil {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("failed to write slice unit: %v", err),
			}
		}
		changed = true
	}

	// A dash-named account that predates the escaped slice name keeps its
	// limits: copy them into the new slice BEFORE anything points at it.
	legacySlice, hasLegacy := legacyUserSliceName(p.Username)
	if hasLegacy {
		copied, err := copyLegacyLimits(root, legacySlice, agentwire.UserSliceName(p.Username))
		if err != nil {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("failed to copy legacy slice limits: %v", err),
			}
		}
		if copied {
			changed = true
		}
	}

	// Write FPM dropin
	fpmChanged := false
	if !filesMatch(fpmDropinPath, []byte(fpmDropinContent)) {
		if err := os.MkdirAll(fpmDropinDir, 0755); err != nil {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("failed to create FPM dropin directory: %v", err),
			}
		}
		if err := writeFileAtomically(fpmDropinPath, []byte(fpmDropinContent), 0644); err != nil {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("failed to write FPM dropin: %v", err),
			}
		}
		changed = true
		fpmChanged = true
	}

	// Remove the login drop-in and its dir (no per-user systemd manager).
	if err := os.Remove(loginDropinPath); err == nil {
		changed = true
	}
	os.Remove(loginDropinDir)

	// Disable linger (idempotent; already-disabled is success).
	if _, stderr, lErr := runCmdFn(ctx, "loginctl", "disable-linger", p.Username); lErr != nil {
		if !strings.Contains(string(stderr), "already") {
			slog.WarnContext(ctx, "loginctl disable-linger failed", "username", p.Username, "stderr", strings.TrimSpace(string(stderr)), "err", lErr)
		}
	}

	// Mask user@<uid>.service → symlink to /dev/null.
	maskPath := filepath.Join(root, fmt.Sprintf("user@%d.service", uid))
	maskNeeded := true
	if target, err := os.Readlink(maskPath); err == nil && target == "/dev/null" {
		maskNeeded = false
	}
	if maskNeeded {
		tmpSymlink := maskPath + ".tmp"
		_ = os.Remove(tmpSymlink)
		if err := os.Symlink("/dev/null", tmpSymlink); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("mask %s: %v", maskPath, err)}
		}
		if err := os.Rename(tmpSymlink, maskPath); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("rename mask %s: %v", maskPath, err)}
		}
		changed = true
	}

	// Stop user@<uid>.service when active.
	if _, _, err := runCmdFn(ctx, "systemctl", "is-active", "--quiet", fmt.Sprintf("user@%d.service", uid)); err == nil {
		if _, _, err := runCmdFn(ctx, "systemctl", "stop", fmt.Sprintf("user@%d.service", uid)); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("stop user@%d.service: %v", uid, err)}
		}
		changed = true
	}

	if changed {
		if _, _, err := runCmdFn(ctx, "systemctl", "daemon-reload"); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("daemon-reload: %v", err)}
		}
	}

	// The running master still sits in the old cgroup; restart it (only when
	// it runs) so it moves into the new slice.
	if fpmChanged {
		if _, _, err := runCmdFn(ctx, "systemctl", "try-restart", "jabali-fpm@"+p.Username+".service"); err != nil {
			slog.WarnContext(ctx, "try-restart of the FPM master failed", "username", p.Username, "err", err)
		}
	}

	pending := false
	if hasLegacy {
		pending = cleanupLegacySlice(ctx, runCmdFn, root, legacySlice)
		if pending {
			// The master may still sit in the legacy cgroup when the
			// try-restart above failed or the agent stopped before it ran.
			restartLegacyFPMMasters(ctx, runCmdFn, legacySlice)
		}
	}

	return &userSliceEnsureResponse{
		Username:           p.Username,
		SliceUnitPath:      sliceUnitPath,
		FPMDropinPath:      fpmDropinPath,
		LoginDropinPath:    "",
		UID:                uid,
		NoChange:           !changed,
		LegacySlicePending: pending,
	}, nil
}

// legacyUserSliceName is the slice name accounts with a "-" had before names
// were escaped. A dashless name has no legacy form. A legacy name has a raw
// "-" after the prefix, so it can never equal any UserSliceName.
func legacyUserSliceName(username string) (string, bool) {
	if !strings.Contains(username, "-") {
		return "", false
	}
	return "jabali-user-" + username + ".slice", true
}

// copyLegacyLimits copies the legacy slice's limits.conf byte for byte into
// the new slice's drop-in dir when the legacy slice exists and the new
// limits.conf does not. It never overwrites an existing new file.
func copyLegacyLimits(root, legacy, current string) (bool, error) {
	newPath := filepath.Join(root, current+".d", "limits.conf")
	if _, err := os.Lstat(newPath); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	data, err := os.ReadFile(filepath.Join(root, legacy+".d", "limits.conf"))
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(newPath), 0755); err != nil {
		return false, err
	}
	if err := writeFileAtomically(newPath, data, 0644); err != nil {
		return false, err
	}
	return true, nil
}

// cleanupLegacySlice removes the legacy slice once it holds no tasks. It
// returns true while the legacy slice still has tasks or could not be checked
// or removed, so the next tick tries again. Only the exact legacy file names
// are touched, and the drop-in dir is removed only when empty.
func cleanupLegacySlice(ctx context.Context, run func(context.Context, string, ...string) ([]byte, []byte, error), root, legacy string) (pending bool) {
	slicePath := filepath.Join(root, legacy)
	dropinDir := slicePath + ".d"
	limitsPath := filepath.Join(dropinDir, "limits.conf")
	if _, err := os.Lstat(slicePath); err != nil {
		if _, lerr := os.Lstat(limitsPath); lerr != nil {
			return false
		}
	}
	if !legacySliceIdle(ctx, run, legacy) {
		return true
	}
	if _, _, err := run(ctx, "systemctl", "stop", legacy); err != nil {
		return true
	}
	for _, path := range []string{slicePath, limitsPath} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			slog.WarnContext(ctx, "legacy slice file not removed", "path", path, "err", err)
			return true
		}
	}
	_ = os.Remove(dropinDir) // not recursive: stays when it holds another file
	_, _, _ = run(ctx, "systemctl", "daemon-reload")
	return false
}

// legacyCgroupRoot is the cgroup2 mount; a var so tests can swap it.
var legacyCgroupRoot = "/sys/fs/cgroup"

var legacyFPMUnitRegex = regexp.MustCompile(`^jabali-fpm@[A-Za-z0-9_.@-]+\.service$`)

// restartLegacyFPMMasters try-restarts every FPM unit that sits directly in
// the busy legacy slice's cgroup, once per call, so it lands in the escaped
// slice its drop-in names. Nested .slice dirs belong to other accounts and
// every other unit kind is left alone. Failures are warnings only.
func restartLegacyFPMMasters(ctx context.Context, run func(context.Context, string, ...string) ([]byte, []byte, error), legacy string) {
	out, _, err := run(ctx, "systemctl", "show", "-p", "ControlGroup", "--value", legacy)
	cg := strings.TrimSpace(string(out))
	if err != nil || cg == "" {
		return
	}
	entries, err := os.ReadDir(filepath.Join(legacyCgroupRoot, filepath.Clean("/"+cg)))
	if err != nil {
		slog.WarnContext(ctx, "legacy slice cgroup not listed", "slice", legacy, "err", err)
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !legacyFPMUnitRegex.MatchString(name) {
			continue
		}
		if _, _, rerr := run(ctx, "systemctl", "try-restart", name); rerr != nil {
			slog.WarnContext(ctx, "try-restart of a legacy-slice FPM master failed", "unit", name, "err", rerr)
		}
	}
}

func buildSliceUnitContent(username string) string {
	return fmt.Sprintf(`[Unit]
Description=Jabali hosted user %s
Before=slices.target

[Slice]
CPUAccounting=yes
MemoryAccounting=yes
TasksAccounting=yes
`, username)
}

func buildFPMDropinContent(username string) string {
	return fmt.Sprintf(`[Service]
Slice=%s
User=%s
Group=%s
`, agentwire.UserSliceName(username), username, username)
}

// filesMatch checks if a file exists and its content matches expected.
func filesMatch(path string, expected []byte) bool {
	content, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return bytes.Equal(content, expected)
}

// writeFileAtomically writes to a temp file and renames it atomically.
func writeFileAtomically(path string, content []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}

func init() {
	Default.Register("user.slice.ensure", userSliceEnsureHandler)
}

func ensureUserSliceAndMaskAfterRestore(ctx context.Context, username string) error {
	ensureParams, _ := json.Marshal(map[string]string{"username": username})
	_, err := userSliceEnsureHandler(ctx, ensureParams)
	return err
}

// legacySliceIdle reports whether the legacy slice, with every slice nested
// under it, holds no task (a parent's TasksCurrent counts its children). A
// failed query counts as not idle. Stopping a slice that is not idle would
// also stop the nested slices of other accounts.
func legacySliceIdle(ctx context.Context, run func(context.Context, string, ...string) ([]byte, []byte, error), legacy string) bool {
	out, _, err := run(ctx, "systemctl", "show", "-p", "TasksCurrent", "--value", legacy)
	if err != nil {
		return false
	}
	tasks := strings.TrimSpace(string(out))
	if tasks == "0" {
		return true
	}
	// An inactive slice reports no counter; it holds no process either.
	if tasks != "[not set]" && tasks != "18446744073709551615" {
		return false
	}
	state, _, serr := run(ctx, "systemctl", "show", "-p", "ActiveState", "--value", legacy)
	return serr == nil && strings.TrimSpace(string(state)) == "inactive"
}
