package commands

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// user.group_sweep keeps hosting accounts out of the shared web server group
// (#430). The self-heal in user.slice.ensure edits /etc/group only; a process
// started while the membership existed keeps the group in its supplementary
// groups for its whole life. This verb removes the membership and then ends
// the processes that still carry the group: restart the account's own unit
// first, signal only what is left.

// sweepWebGroup is the shared group no hosting account may belong to.
const sweepWebGroup = "www-data"

// sweepProtectedAccounts are never swept, whatever the caller lists: root, the
// web server's own account, and the service users install.sh creates. The
// panel service user is a legitimate supplementary member of the web group on
// every host and runs panel-api; the others hold service secrets.
var sweepProtectedAccounts = map[string]struct{}{
	"root":             {},
	"www-data":         {},
	"jabali":           {},
	"jabali-mailrelay": {},
	"jabali-mail":      {},
	"jabali-webmail":   {},
}

// sweepMinUID: an account below it is a system account, never a hosting one.
const sweepMinUID = 1000

// sweepMaxRestarts caps unit restarts per call; the rest wait for the next call.
const sweepMaxRestarts = 20

// sweepTermGrace is how long a process gets after SIGTERM before SIGKILL.
const sweepTermGrace = 10 * time.Second

var sweepUnitRe = regexp.MustCompile(`^[A-Za-z0-9:_.@\\-]+\.service$`)

// Seams for tests.
var (
	sweepProcRoot   = "/proc"
	sweepGroupFile  = "/etc/group"
	sweepLookupGID  = lookupGroup
	sweepLookupUID  = func(name string) (int, error) { uid, _, err := lookupUserIDs(name); return uid, err }
	sweepNow        = time.Now
	sweepPidfdOpen  = func(pid int) (int, error) { return unix.PidfdOpen(pid, 0) }
	sweepPidfdKill  = func(fd int, sig syscall.Signal) error { return unix.PidfdSendSignal(fd, unix.Signal(sig), nil, 0) }
	sweepPidfdClose = func(fd int) { _ = unix.Close(fd) }
	sweepSleep      = func(ctx context.Context, d time.Duration) {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
)

type userGroupSweepParams struct {
	Usernames []string `json:"usernames"`
}

type userGroupSweepResponse struct {
	Removed        []string `json:"removed"`
	RestartedUnits []string `json:"restarted_units"`
	SignalledPIDs  []int    `json:"signalled_pids"`
	Skipped        []string `json:"skipped"`
}

type sweepProc struct {
	pid  int
	uid  int
	unit string
}

func sweepInvalid(format string, a ...any) error {
	return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf(format, a...)}
}

func userGroupSweepHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p userGroupSweepParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, sweepInvalid("failed to parse params: %v", err)
	}

	// Validate the whole list before anything runs.
	uids := map[int]string{} // uid -> account
	var names []string
	skipped := []string{}
	seen := map[string]bool{}
	// A malformed name refuses the whole call; an account that must not be
	// touched is skipped so one odd account cannot stop the sweep for the rest.
	for _, n := range p.Usernames {
		if !usernameRegex.MatchString(n) {
			return nil, sweepInvalid("invalid username %q", n)
		}
	}
	for _, n := range p.Usernames {
		if seen[n] {
			continue
		}
		seen[n] = true
		if _, protected := sweepProtectedAccounts[n]; protected {
			slog.Warn("user.group_sweep: skipping an account that is not a hosting account", "account", n)
			skipped = append(skipped, n)
			continue
		}
		uid, err := sweepLookupUID(n)
		if err != nil {
			continue // not on this host
		}
		if uid < sweepMinUID {
			slog.Warn("user.group_sweep: skipping an account with a system uid", "account", n, "uid", uid)
			skipped = append(skipped, n)
			continue
		}
		uids[uid] = n
		names = append(names, n)
	}
	resp := &userGroupSweepResponse{Removed: []string{}, RestartedUnits: []string{}, SignalledPIDs: []int{}, Skipped: skipped}
	if len(names) == 0 {
		return resp, nil
	}

	members := sweepGroupMembers(sweepGroupFile, sweepWebGroup)
	for _, n := range names {
		if !members[n] {
			continue
		}
		if out, err := execCommandContext(ctx, "gpasswd", "-d", n, sweepWebGroup).CombinedOutput(); err != nil {
			slog.Warn("user.group_sweep: gpasswd -d failed", "account", n, "err", err, "out", strings.TrimSpace(string(out)))
			continue
		}
		slog.Info("user.group_sweep: removed account from the web server group", "account", n)
		resp.Removed = append(resp.Removed, n)
	}

	gid, err := sweepLookupGID(sweepWebGroup)
	if err != nil {
		return resp, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("resolve group %s: %v", sweepWebGroup, err)}
	}

	// Restart units first, at most sweepMaxRestarts per call. A unit past the
	// cap is left for the next call, and its processes are not signalled now.
	restarted := map[string]bool{}
	deferred := map[string]bool{}
	for _, c := range sweepScan(uids, gid) {
		if c.unit == "" || restarted[c.unit] || deferred[c.unit] {
			continue
		}
		if len(restarted) >= sweepMaxRestarts {
			deferred[c.unit] = true
			continue
		}
		restarted[c.unit] = true
		if out, err := execCommandContext(ctx, "systemctl", "restart", c.unit).CombinedOutput(); err != nil {
			slog.Warn("user.group_sweep: restart failed", "account", uids[c.uid], "pid", c.pid, "unit", c.unit, "err", err, "out", strings.TrimSpace(string(out)))
			continue
		}
		slog.Info("user.group_sweep: restarted unit holding the web server group", "account", uids[c.uid], "pid", c.pid, "unit", c.unit)
		resp.RestartedUnits = append(resp.RestartedUnits, c.unit)
	}
	sort.Strings(resp.RestartedUnits)
	if len(deferred) > 0 {
		slog.Info("user.group_sweep: restart cap reached, units left for the next call", "deferred", len(deferred), "cap", sweepMaxRestarts)
	}

	// Signal what is left, except processes of units still waiting for a restart.
	var left []sweepProc
	for _, c := range sweepScan(uids, gid) {
		if !deferred[c.unit] {
			left = append(left, c)
		}
	}
	resp.SignalledPIDs = append(resp.SignalledPIDs, sweepSignal(ctx, left, uids, gid)...)
	return resp, nil
}

// sweepGroupMembers returns the member set of one group from an /etc/group file.
func sweepGroupMembers(file, group string) map[string]bool {
	out := map[string]bool{}
	f, err := os.Open(file)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) < 4 || parts[0] != group {
			continue
		}
		for _, m := range strings.Split(parts[3], ",") {
			if m = strings.TrimSpace(m); m != "" {
				out[m] = true
			}
		}
	}
	return out
}

// sweepStatus reads /proc/<pid>/status: real uid, whether the process holds
// gid (real, effective, saved, fs or supplementary), and whether it is gone
// or a zombie.
func sweepStatus(pid int, gid int) (uid int, hasGroup, alive bool) {
	b, err := os.ReadFile(filepath.Join(sweepProcRoot, strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, false, false
	}
	uid = -1
	alive = true
	for _, line := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(line, "Uid:"):
			if f := strings.Fields(line[4:]); len(f) > 0 {
				if v, err := strconv.Atoi(f[0]); err == nil {
					uid = v
				}
			}
		case strings.HasPrefix(line, "Gid:"):
			hasGroup = sweepHasGID(line[4:], gid) || hasGroup
		case strings.HasPrefix(line, "Groups:"):
			hasGroup = sweepHasGID(line[7:], gid) || hasGroup
		case strings.HasPrefix(line, "State:"):
			if strings.Contains(line, "Z") {
				alive = false
			}
		}
	}
	return uid, hasGroup, alive
}

func sweepHasGID(fields string, gid int) bool {
	for _, g := range strings.Fields(fields) {
		if v, err := strconv.Atoi(g); err == nil && v == gid {
			return true
		}
	}
	return false
}

// sweepScan lists processes of a listed account that hold gid.
func sweepScan(uids map[int]string, gid int) []sweepProc {
	ents, err := os.ReadDir(sweepProcRoot)
	if err != nil {
		return nil
	}
	var out []sweepProc
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		uid, has, alive := sweepStatus(pid, gid)
		if !alive || !has {
			continue
		}
		account, listed := uids[uid]
		if !listed {
			continue
		}
		out = append(out, sweepProc{pid: pid, uid: uid, unit: sweepUnitOf(pid, account)})
	}
	return out
}

// sweepUnitOf returns the service unit a pid runs in when, and only when, the
// unit belongs to the account: the v2 cgroup path lies under the account's own
// slice (jabali-user-<account>.slice) and ends in a .service. A shared system
// unit, a session scope or a user manager returns "": the process is then
// signalled, never restarted through its unit.
func sweepUnitOf(pid int, account string) string {
	b, err := os.ReadFile(filepath.Join(sweepProcRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return ""
	}
	slice := "jabali-user-" + account + ".slice"
	for _, line := range strings.Split(string(b), "\n") {
		cg, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue
		}
		segs := strings.Split(strings.Trim(cg, "/"), "/")
		unit := segs[len(segs)-1]
		if len(segs) < 2 || !sweepUnitRe.MatchString(unit) {
			return ""
		}
		for _, s := range segs[:len(segs)-1] {
			if strings.HasPrefix(s, "user@") {
				return ""
			}
		}
		for _, s := range segs[:len(segs)-1] {
			if s == slice {
				return unit
			}
		}
		return ""
	}
	return ""
}

// sweepTarget is one signalled process with its pidfd kept open.
type sweepTarget struct {
	c  sweepProc
	fd int
}

// sweepSignal ends the processes in two passes: SIGTERM to every one through a
// pidfd (uid and group are checked again after the pidfd is open, so a reused
// pid is never hit), one shared wait, then SIGKILL to those still holding the
// group. It returns the pids that got SIGTERM.
func sweepSignal(ctx context.Context, procs []sweepProc, uids map[int]string, gid int) []int {
	var targets []sweepTarget
	defer func() {
		for _, t := range targets {
			sweepPidfdClose(t.fd)
		}
	}()
	still := func(c sweepProc) bool {
		uid, has, alive := sweepStatus(c.pid, gid)
		_, listed := uids[uid]
		return alive && has && listed && uid == c.uid
	}

	var termed []int
	for _, c := range procs {
		fd, err := sweepPidfdOpen(c.pid)
		if err != nil {
			continue
		}
		targets = append(targets, sweepTarget{c: c, fd: fd})
		if !still(c) {
			continue
		}
		if err := sweepPidfdKill(fd, syscall.SIGTERM); err != nil {
			slog.Warn("user.group_sweep: SIGTERM failed", "account", uids[c.uid], "pid", c.pid, "unit", c.unit, "err", err)
			continue
		}
		slog.Info("user.group_sweep: sent SIGTERM to a process holding the web server group", "account", uids[c.uid], "pid", c.pid, "unit", c.unit)
		termed = append(termed, c.pid)
	}
	if len(termed) == 0 {
		return termed
	}

	signalled := map[int]bool{}
	for _, p := range termed {
		signalled[p] = true
	}
	anyLeft := func() bool {
		for _, t := range targets {
			if signalled[t.c.pid] && still(t.c) {
				return true
			}
		}
		return false
	}
	deadline := sweepNow().Add(sweepTermGrace)
	for anyLeft() && ctx.Err() == nil && sweepNow().Before(deadline) {
		sweepSleep(ctx, 100*time.Millisecond)
	}
	for _, t := range targets {
		if !signalled[t.c.pid] || !still(t.c) {
			continue
		}
		if err := sweepPidfdKill(t.fd, syscall.SIGKILL); err != nil {
			slog.Warn("user.group_sweep: SIGKILL failed", "account", uids[t.c.uid], "pid", t.c.pid, "unit", t.c.unit, "err", err)
			continue
		}
		slog.Info("user.group_sweep: sent SIGKILL to a process holding the web server group", "account", uids[t.c.uid], "pid", t.c.pid, "unit", t.c.unit)
	}
	return termed
}

func init() {
	Default.Register("user.group_sweep", userGroupSweepHandler)
}
