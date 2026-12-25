package commands

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"
)

// A pool master that cannot start must not keep its sockets: systemd holds
// them, so a client that connects waits in the backlog until nginx gives up
// (504 after fastcgi_read_timeout) instead of being refused at once (502). So
// every door that starts, restarts or reloads a pool master runs the pool's
// config test first (gateFPMStart). A pool that fails it is not started, and
// when its master is not running its sockets are stopped.

// fpmConfTestPrefix starts the message of a failed config test.
const fpmConfTestPrefix = "php-fpm config test failed: "

// fpmFailedRetryInterval is the least time between two gate-approved starts of
// a master that systemd gave up on (state "failed").
const fpmFailedRetryInterval = 10 * time.Minute

// fpmConfigTestFn is the config test; tests replace it.
var fpmConfigTestFn = runFPMConfigTest

// fpmGateNow is the gate's clock; tests replace it.
var fpmGateNow = time.Now

// fpmOwner is the account a pool master runs as: the user and primary group of
// its unit's User=, and the supplementary groups systemd gives it.
type fpmOwner struct {
	UID, GID uint32
	Groups   []uint32
}

// fpmOwnerLookup finds the OS account username; tests replace it.
var fpmOwnerLookup = func(username string) (fpmOwner, error) {
	u, err := lookupOSUser(username)
	if err != nil {
		return fpmOwner{}, err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return fpmOwner{}, fmt.Errorf("uid of %s: %w", username, err)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return fpmOwner{}, fmt.Errorf("gid of %s: %w", username, err)
	}
	o := fpmOwner{UID: uint32(uid), GID: uint32(gid)}
	ids, err := u.GroupIds()
	if err != nil {
		return fpmOwner{}, fmt.Errorf("groups of %s: %w", username, err)
	}
	for _, id := range ids {
		g, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return fpmOwner{}, fmt.Errorf("group id %q of %s: %w", id, username, err)
		}
		o.Groups = append(o.Groups, uint32(g))
	}
	return o, nil
}

// fpmErrorLogDir holds the masters' error logs, /var/log/php-fpm-<slug>.log;
// a var so tests can point it at a temp dir.
var fpmErrorLogDir = "/var/log"

// fpmFchown and fpmRunConfTest are the seams tests replace.
var fpmFchown = func(f *os.File, uid, gid int) error { return f.Chown(uid, gid) }

var fpmRunConfTest = func(cmd *exec.Cmd) ([]byte, error) { return cmd.CombinedOutput() }

// ensureFPMErrorLog makes the master's error log the way fpm-pre-start does:
// missing, it is created (0640, the owner's uid and primary gid); a regular
// file is left, pre-start fixes its owner and mode at start; anything else
// fails the test.
func ensureFPMErrorLog(slug string, o fpmOwner) error {
	path := filepath.Join(fpmErrorLogDir, "php-fpm-"+slug+".log")
	fi, err := os.Lstat(path)
	switch {
	case err == nil:
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("error log is not a regular file: %s", path)
		}
		return nil
	case !os.IsNotExist(err):
		return fmt.Errorf("error log %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o640)
	if err != nil {
		return fmt.Errorf("create error log %s: %w", path, err)
	}
	defer f.Close()
	if err := fpmFchown(f, int(o.UID), int(o.GID)); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("own error log %s: %w", path, err)
	}
	return nil
}

var fpmFailedStarts = struct {
	sync.Mutex
	last map[string]time.Time
}{last: map[string]time.Time{}}

// runFPMConfigTest runs `php-fpm<ver> -t` on slug's master config the way
// fpm-exec starts it: same scan dir, a clean environment, no shell. The
// version is the one in the slug's pin. A slug with no pin has no master to
// start (fpm-exec needs the pin too), so there is nothing to test.
func runFPMConfigTest(ctx context.Context, slug string) error {
	if !validPoolSlug(slug) {
		return fmt.Errorf("invalid pool slug %q", slug)
	}
	version, err := readVersionPinFile(slug)
	if err != nil {
		return err
	}
	if version == "" {
		return nil
	}
	if !phpVersionRegex.MatchString(version) {
		return fmt.Errorf("invalid php version %q in the pin of %s", version, slug)
	}
	// The test runs as the account the unit's User= names, as the master does:
	// it opens the log files the config names, and must not do that as root.
	owner, err := fpmOwnerLookup(usernameForSlug(slug))
	if err != nil {
		return fmt.Errorf("pool user of %s: %w", slug, err)
	}
	if owner.UID == 0 || owner.GID == 0 {
		return fmt.Errorf("pool user of %s has uid %d gid %d; the config test is not run as root", slug, owner.UID, owner.GID)
	}
	if err := ensureFPMErrorLog(slug, owner); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := execCommandContext(ctx, phpFPMBinaryPath(version), "-t", "--fpm-config", filepath.Join(fpmConfigRoot(), slug+".conf"))
	cmd.Env = []string{
		"PATH=/usr/sbin:/usr/bin:/sbin:/bin",
		"PHP_INI_SCAN_DIR=:/etc/php/" + version + "/jabali-ext/" + slug,
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: owner.UID, Gid: owner.GID, Groups: owner.Groups}}
	out, runErr := fpmRunConfTest(cmd)
	if runErr == nil {
		return nil
	}
	return fmt.Errorf("%s", fpmConfTestLine(out, runErr))
}

// fpmConfTestLine is the first ERROR line of php-fpm -t's output, from the
// word ERROR on, at most 300 bytes. Without one: the first line, or the exec
// error.
func fpmConfTestLine(out []byte, runErr error) string {
	first := ""
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if i := strings.Index(line, "ERROR:"); i >= 0 {
			return textcut.Bytes(line[i:], 300)
		}
		if first == "" {
			first = line
		}
	}
	if first == "" {
		first = runErr.Error()
	}
	return textcut.Bytes(first, 300)
}

// poolMasterState is the state systemctl is-active prints for slug's master
// ("active", "failed", "inactive", "activating", ...). When systemctl prints
// nothing, the exit status decides between "active" and "inactive".
func poolMasterState(ctx context.Context, slug string) string {
	out, err := execCommandContext(ctx, "systemctl", "is-active", poolServiceUnit(slug)).Output()
	if state := strings.TrimSpace(string(out)); state != "" {
		return state
	}
	if err == nil {
		return "active"
	}
	return "inactive"
}

// stopPoolSockets stops slug's master and every socket unit of the pool in one
// call, so its sockets are gone now (RemoveOnStop) and clients are refused at
// once. Best effort.
func stopPoolSockets(ctx context.Context, slug string) {
	args := []string{"stop", poolServiceUnit(slug), poolSocketUnit(slug)}
	ids, _ := poolSiteSocketUnits(slug)
	for _, id := range ids {
		args = append(args, siteSocketUnit(slug, id))
	}
	_ = execCommandContext(ctx, "systemctl", args...).Run()
}

// gateFPMStart is the check every door runs before it starts, restarts or
// reloads slug's master (or resets its failure). It returns nil when the
// caller may go on:
//   - The config test fails and the master is running: nothing is touched, the
//     running master keeps its old config. Error.
//   - The config test fails and the master is not running: the pool's sockets
//     are stopped. Error.
//   - The config test passes but the master is failed (systemd gave up): at
//     most one start per fpmFailedRetryInterval; a call inside it is refused
//     with CodeUnavailable and touches nothing.
func gateFPMStart(ctx context.Context, slug string) error {
	if !validPoolSlug(slug) {
		return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid slug format"}
	}
	if err := fpmConfigTestFn(ctx, slug); err != nil {
		// A master that is reloading or refreshing is running too.
		switch poolMasterState(ctx, slug) {
		case "active", "reloading", "refreshing":
		default:
			stopPoolSockets(ctx, slug)
		}
		return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: fpmConfTestPrefix + err.Error()}
	}
	if poolMasterState(ctx, slug) != "failed" {
		return nil
	}
	now := fpmGateNow()
	fpmFailedStarts.Lock()
	defer fpmFailedStarts.Unlock()
	if last, ok := fpmFailedStarts.last[slug]; ok && now.Sub(last) < fpmFailedRetryInterval {
		return &agentwire.AgentError{
			Code:    agentwire.CodeUnavailable,
			Message: "php-fpm master failed recently; next retry after " + last.Add(fpmFailedRetryInterval).UTC().Format(time.RFC3339),
		}
	}
	fpmFailedStarts.last[slug] = now
	return nil
}

// gatedPoolMasterVerb runs `systemctl <verb>` (restart or reload) on slug's
// master unless the gate refuses. Best effort: the caller goes on either way.
func gatedPoolMasterVerb(ctx context.Context, slug, verb string) {
	if gateFPMStart(ctx, slug) != nil {
		return
	}
	_ = execCommandContext(ctx, "systemctl", verb, poolServiceUnit(slug)).Run()
}

// isFPMConfTestError reports whether err is a failed config test of gateFPMStart.
func isFPMConfTestError(err error) bool {
	ae, ok := err.(*agentwire.AgentError)
	return ok && ae.Code == agentwire.CodeFailedPrecondition && strings.HasPrefix(ae.Message, fpmConfTestPrefix)
}

// poolAgentError turns a door's error into the agent error to return: a gate
// refusal keeps its code, anything else is an internal error.
func poolAgentError(err error) *agentwire.AgentError {
	if ae, ok := err.(*agentwire.AgentError); ok {
		return ae
	}
	return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
}

// fileSnapshot is a file as it was before an apply rewrote it.
type fileSnapshot struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode
}

func snapshotFiles(paths ...string) []fileSnapshot {
	snaps := make([]fileSnapshot, 0, len(paths))
	for _, p := range paths {
		s := fileSnapshot{path: p}
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			if data, err := os.ReadFile(p); err == nil {
				s.existed, s.data, s.mode = true, data, fi.Mode().Perm()
			}
		}
		snaps = append(snaps, s)
	}
	return snaps
}

// restoreFiles puts the snapshots back: a file that was there gets its old
// bytes (atomic write), one that was not is removed. It returns the paths it
// changed and the first error.
func restoreFiles(snaps []fileSnapshot) (changed []string, firstErr error) {
	for _, s := range snaps {
		cur, readErr := os.ReadFile(s.path)
		var err error
		switch {
		case s.existed && readErr == nil && bytes.Equal(cur, s.data):
			continue
		case !s.existed && os.IsNotExist(readErr):
			continue
		case s.existed:
			err = writeFileAtomically(s.path, s.data, s.mode)
		default:
			if err = os.Remove(s.path); os.IsNotExist(err) {
				err = nil
			}
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("restore %s: %w", s.path, err)
			}
			continue
		}
		changed = append(changed, s.path)
	}
	return changed, firstErr
}
