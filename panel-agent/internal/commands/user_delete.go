package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
)

// userDeleteParams is the input shape for user.delete.
type userDeleteParams struct {
	Username    string  `json:"username"`
	RemoveHome  bool    `json:"remove_home"`
	ExpectedUID *uint32 `json:"expected_uid"`
}

// userDeleteResponse is the output shape for user.delete.
type userDeleteResponse struct {
	Username    string `json:"username"`
	RemovedHome bool   `json:"removed_home"`
	// SliceLeftovers are per-user unit files the slice removal could not
	// delete (path → error). The account is still removed; the files stay.
	SliceLeftovers map[string]string `json:"slice_leftovers,omitempty"`
}

// userDeleteHomeRoot is the parent directory of tenant home directories.
// A var so tests can move it.
var userDeleteHomeRoot = "/home"

// protectedUsers is a hardcoded deny list of users that must never be deleted.
var protectedUsers = map[string]bool{
	"root":   true,
	"jabali": true,
	// Add the service user name here if different from "jabali"
}

func userDeleteHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p userDeleteParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	// Validate username format.
	if !usernameRegex.MatchString(p.Username) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("invalid username %q: must match ^[a-z_][a-z0-9_-]{0,31}$", p.Username),
		}
	}

	// Serialize the complete teardown against all per-user provisioning. Pool
	// applies hold this lock shared; deletion holds it exclusive through home
	// removal (including every failure/early-return path).
	userLock, err := acquireUserLifecycleLock(p.Username, true)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("user lifecycle lock failed: %v", err)}
	}
	defer userLock.Close()

	// Check policy before performing teardown. If the account is already gone,
	// only reap the jabali-owned PHP artifacts; never run userdel or remove its
	// former home on this path.
	if _, err := verifyOwnedUser(ctx, p.Username, p.ExpectedUID); err != nil {
		var ae *agentwire.AgentError
		if errors.As(err, &ae) && ae.Code == agentwire.CodeNotFound {
			reapUserFPMPools(ctx, p.Username)
			// A retry after userdel still removes leftover workers (GH #2878).
			removeUserWorkerUnits(ctx, p.Username)
			// Username-keyed leftovers only: nothing here may use the old UID,
			// which can already belong to another account.
			removeUserCronUnits(ctx, p.Username)
			malRestoreRemoveUserDir(ctx, p.Username)
		}
		return nil, err
	}
	if err := execCommandContext(ctx, "usermod", "--lock", "--expiredate", "1", p.Username).Run(); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("lock user account: %v", err)}
	}

	// GH #686: tear down the user's FPM pool(s) before removing the account so
	// no orphaned version-pin file / jabali-fpm@<user> master is left behind (a
	// stale pin file inflates the PHP Manager "FPM workers" count). Best-effort;
	// the reconciler's orphan reaper (php.pool.reap-orphans) is the backstop.
	reapUserFPMPools(ctx, p.Username)

	// JAB-225: tear down the legacy per-user PHP nspawn unit
	// (systemd-nspawn@<user>-php.service). Best-effort; the install.sh
	// converger reap_orphan_nspawn_php_units is the self-heal backstop for
	// units orphaned before this shipped.
	reapUserNspawnPHPUnit(ctx, p.Username)

	// GH #357: Python app builds run in the background as the user. Stop them
	// before userdel frees the UID, so no pip keeps running under a UID the
	// system may later hand to a new account.
	cancelPythonBuildsForUser(p.Username, 15*time.Second)

	// GH #2878: stop and remove the account's background workers (run by
	// User= name) before userdel, so none is left enabled to start later as
	// whoever next takes the name.
	removeUserWorkerUnits(ctx, p.Username)

	// Remove the per-user slice BEFORE userdel so systemd can still resolve the UID
	// while stopping user@<uid>.service.
	sliceParams, _ := json.Marshal(map[string]string{"username": p.Username}) // GH #694: Marshal, not string-concat
	sliceResp, sliceErr := userSliceRemoveHandler(ctx, sliceParams)
	if sliceErr != nil {
		var ae *agentwire.AgentError
		if ok := errors.As(sliceErr, &ae); ok {
			slog.InfoContext(ctx, "slice removal failed; aborting user deletion",
				"username", p.Username, "slice_error", ae.Message)
		} else {
			slog.InfoContext(ctx, "slice removal failed; aborting user deletion",
				"username", p.Username, "slice_error", sliceErr.Error())
		}
		return nil, sliceErr
	}
	var sliceLeftovers map[string]string
	if r, ok := sliceResp.(*userSliceRemoveResponse); ok && len(r.Failed) > 0 {
		sliceLeftovers = r.Failed
		slog.WarnContext(ctx, "user slice removed except unit files left on the host",
			"username", p.Username, "failed", r.Failed)
	} else {
		slog.InfoContext(ctx, "user slice removed successfully", "username", p.Username)
	}

	// Disable systemd-user linger so userdel can clean up the user-systemd
	// state. user.create enables linger; without disabling here, userdel
	// trips on the /var/lib/systemd/linger/<user> flag and exits 12
	// ("can't remove home directory") even after slice removal (mx scar
	// 2026-04-30).
	if err := execCommandContext(ctx, "loginctl", "disable-linger", p.Username).Run(); err != nil {
		// Best-effort. Linger may already be off.
		slog.InfoContext(ctx, "loginctl disable-linger failed (best-effort)",
			"username", p.Username, "err", err.Error())
	}

	// Delete user. Capture stderr for diagnostics.
	stderr, err := runUserdel(ctx, p.Username, p.RemoveHome)
	if err != nil {
		// userdel(8) exit 12 = "can't remove home directory". The /etc/passwd
		// + /etc/shadow + /etc/group entries are already gone by the time
		// userdel reaches the home-removal step. Fall back to manual rm so
		// the operator's --purge intent is honored.
		var exitErr *exec.ExitError
		if p.RemoveHome && errors.As(err, &exitErr) && exitErr.ExitCode() == 12 {
			home := filepath.Join(userDeleteHomeRoot, p.Username)
			if rmErr := os.RemoveAll(home); rmErr != nil {
				return nil, &agentwire.AgentError{
					Code: agentwire.CodeInternal,
					Message: fmt.Sprintf("userdel exit 12; manual rm %s failed: %v (stderr=%q)",
						home, rmErr, stderr.String()),
				}
			}
			slog.InfoContext(ctx, "userdel exit 12; home removed via fallback rm",
				"username", p.Username, "home", home, "userdel_stderr", stderr.String())
		} else {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("userdel failed: %v (stderr=%q)", err, stderr.String()),
			}
		}
	}

	// Remove the manager-mask symlink for this uid (only when it is the
	// /dev/null symlink). UIDs get reused; a non-symlink or a different
	// target stays.
	maskPath := filepath.Join(systemdRoot(), fmt.Sprintf("user@%d.service", *p.ExpectedUID))
	if target, err := os.Readlink(maskPath); err == nil && target == "/dev/null" {
		_ = os.Remove(maskPath)
	}

	// Clean up any cron units left for this account under /etc/systemd/system.
	removeUserCronUnits(ctx, p.Username)

	// Remove the account's malware restore folder (plans and stored originals).
	malRestoreRemoveUserDir(ctx, p.Username)
	ftpJailRemoveTenantDir(ctx, p.Username)

	return userDeleteResponse{
		Username:       p.Username,
		RemovedHome:    p.RemoveHome,
		SliceLeftovers: sliceLeftovers,
	}, nil
}

// malRestoreRemoveUserDir removes the per-user folder under malRestoreRoot
// after userdel succeeded. Only a real directory is removed; a symlink or a
// file is left and logged. A failure is logged and does not fail the delete.
func malRestoreRemoveUserDir(ctx context.Context, username string) {
	if !usernameRegex.MatchString(username) {
		return
	}
	p := filepath.Join(malRestoreRoot, username)
	if filepath.Clean(p) != p || filepath.Dir(p) != filepath.Clean(malRestoreRoot) {
		return
	}
	st, err := os.Lstat(p)
	if err != nil {
		return
	}
	if st.Mode()&os.ModeSymlink != 0 {
		slog.WarnContext(ctx, "backup restore staging is a symlink, not removed", "path", p, "username", username)
		return
	}
	if !st.IsDir() {
		slog.WarnContext(ctx, "backup restore staging is not a directory, not removed", "path", p, "username", username)
		return
	}
	if err := os.RemoveAll(p); err != nil {
		slog.WarnContext(ctx, "removing backup restore staging failed", "path", p, "username", username, "err", err)
	}
}

// ftpJailRemoveTenantDir uses Rmdir because RemoveAll could delete customer files through a live bind mount.
func ftpJailRemoveTenantDir(ctx context.Context, username string) {
	if !usernameRegex.MatchString(username) {
		return
	}
	root := filepath.Clean(ftpJailRoot())
	p := filepath.Join(root, username)
	if filepath.Dir(p) != root || p == root {
		return
	}
	st, err := os.Lstat(p)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.WarnContext(ctx, "checking FTP jail folder failed", "path", p, "username", username, "err", err)
		}
		return
	}
	if st.Mode()&os.ModeSymlink != 0 {
		slog.WarnContext(ctx, "FTP jail folder is a symlink, not removed", "path", p, "username", username)
		return
	}
	if !st.IsDir() {
		slog.WarnContext(ctx, "FTP jail path is not a directory, not removed", "path", p, "username", username)
		return
	}
	switch err := unix.Rmdir(p); err {
	case nil, unix.ENOENT:
		return
	case unix.ENOTEMPTY, unix.EEXIST:
		slog.WarnContext(ctx, "left FTP jail folder in place because an FTP sub-account jail is still inside", "path", p, "username", username)
	default:
		slog.WarnContext(ctx, "removing FTP jail folder failed", "path", p, "username", username, "err", err)
	}
}

var loginDefsPath = "/etc/login.defs"

func verifyOwnedUser(ctx context.Context, username string, expected *uint32) (uint32, error) {
	if expected == nil || *expected == 0 {
		return 0, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "expected_uid is required"}
	}
	if protectedUsers[username] || accountguard.IsReservedAccount(username) {
		return 0, &agentwire.AgentError{Code: agentwire.CodePermissionDenied, Message: fmt.Sprintf("cannot modify reserved or protected user %q", username)}
	}
	uid, err := currentOwnedUID(ctx, username)
	if err != nil {
		if errors.Is(err, errUserNotFound) {
			return 0, &agentwire.AgentError{Code: agentwire.CodeNotFound, Message: fmt.Sprintf("user %q does not exist", username)}
		}
		return 0, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("look up user %q: %v", username, err)}
	}
	uidMin := readUIDMin()
	if uid != *expected {
		return 0, &agentwire.AgentError{Code: agentwire.CodePermissionDenied, Message: fmt.Sprintf("user %q has UID %d, expected UID %d; account left untouched", username, uid, *expected)}
	}
	if uid < uidMin {
		return 0, &agentwire.AgentError{Code: agentwire.CodePermissionDenied, Message: fmt.Sprintf("user %q has system UID %d below UID_MIN %d; account left untouched", username, uid, uidMin)}
	}
	return uid, nil
}

// errUserNotFound is returned by currentOwnedUID only when id ran and reported
// that the account does not exist.
var errUserNotFound = errors.New("user not found")

var currentOwnedUID = func(ctx context.Context, username string) (uint32, error) {
	uidOutput, err := execCommandContext(ctx, "id", "-u", username).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if ctx.Err() == nil && errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return 0, errUserNotFound
		}
		return 0, fmt.Errorf("id -u: %w", err)
	}
	uid, err := strconv.ParseUint(strings.TrimSpace(string(uidOutput)), 10, 32)
	if err != nil {
		return 0, fmt.Errorf("parse id output: %w", err)
	}
	return uint32(uid), nil
}

func readUIDMin() uint32 {
	data, err := os.ReadFile(loginDefsPath)
	if err != nil {
		return 1000
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(strings.SplitN(line, "#", 2)[0])
		if len(fields) == 2 && fields[0] == "UID_MIN" {
			if n, err := strconv.ParseUint(fields[1], 10, 32); err == nil {
				return uint32(n)
			}
		}
	}
	return 1000
}

// userdelAttempts is how many times runUserdel runs userdel while the account
// is still in use; userdelRetryWait is the pause between two runs.
const userdelAttempts = 3

var userdelRetryWait = time.Second

// runUserdel runs userdel for username and returns its stderr. The exclusive
// user lifecycle lock held by userDeleteHandler prevents the panel reconciler
// from starting this user's PHP pools between the initial reap and userdel
// (JAB-388). Retries still handle unrelated processes using the account.
func runUserdel(ctx context.Context, username string, removeHome bool) (*bytes.Buffer, error) {
	args := []string{username}
	if removeHome {
		args = []string{"--remove", username}
	}
	for attempt := 1; ; attempt++ {
		var stderr bytes.Buffer
		cmd := execCommandContext(ctx, "userdel", args...)
		cmd.Stderr = &stderr
		err := cmd.Run()
		var exitErr *exec.ExitError
		if err == nil || !errors.As(err, &exitErr) || exitErr.ExitCode() != 8 || attempt == userdelAttempts {
			return &stderr, err
		}
		slog.InfoContext(ctx, "userdel: account still in use; stopping its processes and trying again",
			"username", username, "attempt", attempt, "userdel_stderr", stderr.String())
		reapUserFPMPools(ctx, username)
		// pkill exits 1 when nothing matched; that is fine.
		_ = execCommandContext(ctx, "pkill", "-KILL", "-u", username).Run()
		select {
		case <-ctx.Done():
			return &stderr, err
		case <-time.After(userdelRetryWait):
		}
	}
}

func init() {
	Default.Register("user.delete", userDeleteHandler)
}
