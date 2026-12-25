package commands

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path"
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
// the processes that still carry the group: restart their unit first, signal
// only what is left.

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

// sweepTermGrace is how long a process gets after SIGTERM before SIGKILL.
const sweepTermGrace = 10 * time.Second

var sweepUnitRe = regexp.MustCompile(`^[A-Za-z0-9:_.@\\-]+\.service$`)

// Seams for tests.
var (
	sweepProcRoot   = "/proc"
	sweepGroupFile  = "/etc/group"
	sweepLookupGID  = lookupGroup
	sweepLookupUID  = lookupUserUID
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
	seen := map[string]bool{}
	for _, n := range p.Usernames {
		if !usernameRegex.MatchString(n) {
			return nil, sweepInvalid("invalid username %q", n)
		}
		if _, protected := sweepProtectedAccounts[n]; protected {
			return nil, sweepInvalid("account %q is not a hosting account", n)
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		uid, err := sweepLookupUID(n)
		if err != nil {
			continue // not on this host
		}
		if uid < sweepMinUID {
			return nil, sweepInvalid("account %q has uid %d below %d", n, uid, sweepMinUID)
		}
		uids[uid] = n
		names = append(names, n)
	}
	resp := &userGroupSweepResponse{Removed: []string{}, RestartedUnits: []string{}, SignalledPIDs: []int{}}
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

	// Restart units first.
	restarted := map[string]bool{}
	for _, c := range sweepScan(uids, gid) {
		if c.unit == "" || restarted[c.unit] {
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

	// Signal what is left.
	for _, c := range sweepScan(uids, gid) {
		if sweepTerminate(ctx, c, uids, gid) {
			resp.SignalledPIDs = append(resp.SignalledPIDs, c.pid)
		}
	}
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
// gid, and whether it is gone or a zombie.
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
		case strings.HasPrefix(line, "Groups:"):
			for _, g := range strings.Fields(line[7:]) {
				if v, err := strconv.Atoi(g); err == nil && v == gid {
					hasGroup = true
				}
			}
		case strings.HasPrefix(line, "State:"):
			if strings.Contains(line, "Z") {
				alive = false
			}
		}
	}
	return uid, hasGroup, alive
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
		if _, listed := uids[uid]; !listed {
			continue
		}
		out = append(out, sweepProc{pid: pid, uid: uid, unit: sweepUnitOf(pid)})
	}
	return out
}

// sweepUnitOf returns the systemd service unit a pid runs in, or "".
func sweepUnitOf(pid int) string {
	b, err := os.ReadFile(filepath.Join(sweepProcRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		i := strings.LastIndex(line, ":")
		if i < 0 {
			continue
		}
		// A unit under a per-user manager is not the system manager's to restart.
		if strings.Contains(line[i+1:], "user@") {
			return ""
		}
		base := path.Base(line[i+1:])
		if sweepUnitRe.MatchString(base) {
			return base
		}
	}
	return ""
}

// sweepTerminate ends one process through a pidfd, so a reused pid is never
// hit: the uid and group are checked again after the pidfd is open.
func sweepTerminate(ctx context.Context, c sweepProc, uids map[int]string, gid int) bool {
	fd, err := sweepPidfdOpen(c.pid)
	if err != nil {
		return false
	}
	defer sweepPidfdClose(fd)

	still := func() bool {
		uid, has, alive := sweepStatus(c.pid, gid)
		_, listed := uids[uid]
		return alive && has && listed && uid == c.uid
	}
	if !still() {
		return false
	}
	account := uids[c.uid]
	if err := sweepPidfdKill(fd, syscall.SIGTERM); err != nil {
		slog.Warn("user.group_sweep: SIGTERM failed", "account", account, "pid", c.pid, "unit", c.unit, "err", err)
		return false
	}
	slog.Info("user.group_sweep: sent SIGTERM to a process holding the web server group", "account", account, "pid", c.pid, "unit", c.unit)

	deadline := sweepNow().Add(sweepTermGrace)
	for still() && ctx.Err() == nil && sweepNow().Before(deadline) {
		sweepSleep(ctx, 100*time.Millisecond)
	}
	if still() {
		if err := sweepPidfdKill(fd, syscall.SIGKILL); err != nil {
			slog.Warn("user.group_sweep: SIGKILL failed", "account", account, "pid", c.pid, "unit", c.unit, "err", err)
		} else {
			slog.Info("user.group_sweep: sent SIGKILL to a process holding the web server group", "account", account, "pid", c.pid, "unit", c.unit)
		}
	}
	return true
}

func init() {
	Default.Register("user.group_sweep", userGroupSweepHandler)
}
