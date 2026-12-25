package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The cgroup path of alice's PHP-FPM unit: its drop-in sets
// Slice=jabali-user-alice.slice, which systemd nests under jabali.slice and
// jabali-user.slice.
const sweepAliceFPM = "/jabali.slice/jabali-user.slice/jabali-user-alice.slice/jabali-fpm@alice.service"

const (
	sweepTestGID      = 4242
	sweepTestAliceUID = 2001
	sweepTestBobUID   = 2002
	sweepTestJabali   = 995
)

type sweepEnv struct {
	t       *testing.T
	proc    string
	group   string
	cmds    []string
	signals []string // "pid:SIGNAME"
	now     time.Time
	onCmd   func(args []string)
	onOpen  func(pid int)
	onKill  func(pid int, sig syscall.Signal)
	mu      sync.Mutex
}

func newSweepEnv(t *testing.T) *sweepEnv {
	t.Helper()
	e := &sweepEnv{t: t, proc: t.TempDir(), group: filepath.Join(t.TempDir(), "group"), now: time.Unix(1_000_000, 0)}
	uids := map[string]int{"alice": sweepTestAliceUID, "bob": sweepTestBobUID, "svc": 500}
	prev := []any{sweepProcRoot, sweepGroupFile, sweepLookupGID, sweepLookupUID, sweepNow, sweepSleep, sweepPidfdOpen, sweepPidfdKill, sweepPidfdClose, execCommandContext}
	sweepProcRoot, sweepGroupFile = e.proc, e.group
	sweepLookupGID = func(string) (int, error) { return sweepTestGID, nil }
	sweepLookupUID = func(n string) (int, error) {
		if u, ok := uids[n]; ok {
			return u, nil
		}
		return 0, fmt.Errorf("no such user")
	}
	sweepNow = func() time.Time { return e.now }
	sweepSleep = func(_ context.Context, d time.Duration) { e.now = e.now.Add(d) }
	sweepPidfdOpen = func(pid int) (int, error) {
		if e.onOpen != nil {
			e.onOpen(pid)
		}
		return pid, nil
	}
	sweepPidfdKill = func(fd int, sig syscall.Signal) error {
		e.signals = append(e.signals, fmt.Sprintf("%d:%v", fd, sig))
		if e.onKill != nil {
			e.onKill(fd, sig)
		}
		return nil
	}
	sweepPidfdClose = func(int) {}
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		e.cmds = append(e.cmds, name+" "+strings.Join(args, " "))
		if e.onCmd != nil {
			e.onCmd(append([]string{name}, args...))
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() {
		sweepProcRoot, sweepGroupFile = prev[0].(string), prev[1].(string)
		sweepLookupGID, sweepLookupUID = prev[2].(func(string) (int, error)), prev[3].(func(string) (int, error))
		sweepNow, sweepSleep = prev[4].(func() time.Time), prev[5].(func(context.Context, time.Duration))
		sweepPidfdOpen, sweepPidfdKill = prev[6].(func(int) (int, error)), prev[7].(func(int, syscall.Signal) error)
		sweepPidfdClose = prev[8].(func(int))
		execCommandContext = prev[9].(func(context.Context, string, ...string) *exec.Cmd)
	})
	e.setGroup("www-data:x:4242:")
	return e
}

func (e *sweepEnv) setGroup(line string) {
	e.t.Helper()
	if err := os.WriteFile(e.group, []byte(line+"\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *sweepEnv) writeProc(pid, uid int, groups []int, cgroup string) {
	e.t.Helper()
	d := filepath.Join(e.proc, strconv.Itoa(pid))
	if err := os.MkdirAll(d, 0o755); err != nil {
		e.t.Fatal(err)
	}
	var gs []string
	for _, g := range groups {
		gs = append(gs, strconv.Itoa(g))
	}
	status := fmt.Sprintf("Name:\tx\nState:\tS (sleeping)\nUid:\t%d\t%d\t%d\t%d\nGid:\t%d\t%d\t%d\t%d\nGroups:\t%s \n", uid, uid, uid, uid, uid, uid, uid, uid, strings.Join(gs, " "))
	if err := os.WriteFile(filepath.Join(d, "status"), []byte(status), 0o644); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "cgroup"), []byte("0::"+cgroup+"\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// writeProcGid is writeProc with the group only on the Gid: line.
func (e *sweepEnv) writeProcGid(pid, uid, gid int, cgroup string) {
	e.t.Helper()
	e.writeProc(pid, uid, []int{uid}, cgroup)
	status := fmt.Sprintf("Name:\tx\nState:\tS (sleeping)\nUid:\t%d\t%d\t%d\t%d\nGid:\t%d\t%d\t%d\t%d\nGroups:\t%d \n", uid, uid, uid, uid, uid, uid, gid, uid, uid)
	if err := os.WriteFile(filepath.Join(e.proc, strconv.Itoa(pid), "status"), []byte(status), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *sweepEnv) rmProc(pid int) { _ = os.RemoveAll(filepath.Join(e.proc, strconv.Itoa(pid))) }

func (e *sweepEnv) run(names ...string) (*userGroupSweepResponse, error) {
	e.t.Helper()
	p, _ := json.Marshal(userGroupSweepParams{Usernames: names})
	out, err := userGroupSweepHandler(context.Background(), p)
	if err != nil {
		return nil, err
	}
	return out.(*userGroupSweepResponse), nil
}

func TestUserGroupSweep_RestartsTheUnitAndSignalsNothing(t *testing.T) {
	e := newSweepEnv(t)
	e.writeProc(300, sweepTestAliceUID, []int{sweepTestAliceUID, sweepTestGID}, sweepAliceFPM)
	e.onCmd = func(a []string) {
		if a[0] == "systemctl" {
			e.rmProc(300)
		}
	}
	r, err := e.run("alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.RestartedUnits) != 1 || r.RestartedUnits[0] != "jabali-fpm@alice.service" {
		t.Fatalf("restarted = %v", r.RestartedUnits)
	}
	if len(e.signals) != 0 || len(r.SignalledPIDs) != 0 {
		t.Fatalf("signals = %v, want none", e.signals)
	}
	if got := e.cmds; len(got) != 1 || got[0] != "systemctl restart jabali-fpm@alice.service" {
		t.Fatalf("cmds = %v", got)
	}
}

func TestUserGroupSweep_SignalsWhatRestartLeft_TermThenKill(t *testing.T) {
	e := newSweepEnv(t)
	e.writeProc(300, sweepTestAliceUID, []int{sweepTestGID}, sweepAliceFPM)
	e.writeProc(301, sweepTestAliceUID, []int{sweepTestGID}, "/user.slice/session-1.scope") // no service unit
	r, err := e.run("alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.RestartedUnits) != 1 {
		t.Fatalf("restarted = %v", r.RestartedUnits)
	}
	want := "300:terminated,301:terminated,300:killed,301:killed"
	if got := strings.Join(e.signals, ","); got != want {
		t.Fatalf("signals = %s, want %s", got, want)
	}
	if e.now.Sub(time.Unix(1_000_000, 0)) < sweepTermGrace {
		t.Fatalf("SIGKILL came before the %v grace", sweepTermGrace)
	}
	if len(r.SignalledPIDs) != 2 {
		t.Fatalf("signalled = %v", r.SignalledPIDs)
	}
}

func TestUserGroupSweep_NoKillWhenTermWorks(t *testing.T) {
	e := newSweepEnv(t)
	e.writeProc(301, sweepTestAliceUID, []int{sweepTestGID}, "/user.slice/session-1.scope")
	e.onKill = func(pid int, sig syscall.Signal) { e.rmProc(pid) }
	if _, err := e.run("alice"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.signals, ","); got != "301:terminated" {
		t.Fatalf("signals = %s", got)
	}
}

func TestUserGroupSweep_PidReuseIsNeverSignalled(t *testing.T) {
	for name, mutate := range map[string]func(e *sweepEnv){
		"another uid": func(e *sweepEnv) { e.writeProc(301, sweepTestBobUID+10, []int{sweepTestGID}, "/x.scope") },
		"no gid":      func(e *sweepEnv) { e.writeProc(301, sweepTestAliceUID, []int{sweepTestAliceUID}, "/x.scope") },
		"gone":        func(e *sweepEnv) { e.rmProc(301) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newSweepEnv(t)
			e.writeProc(301, sweepTestAliceUID, []int{sweepTestGID}, "/user.slice/session-1.scope")
			e.onOpen = func(int) { mutate(e) }
			r, err := e.run("alice")
			if err != nil {
				t.Fatal(err)
			}
			if len(e.signals) != 0 || len(r.SignalledPIDs) != 0 {
				t.Fatalf("signals = %v", e.signals)
			}
		})
	}
}

func TestUserGroupSweep_OnlyListedAccountsWithTheGroup(t *testing.T) {
	e := newSweepEnv(t)
	e.writeProc(310, sweepTestAliceUID, []int{sweepTestAliceUID}, "/system.slice/a.service")         // listed, no gid
	e.writeProc(311, sweepTestBobUID, []int{sweepTestGID}, "/system.slice/b.service")                // not listed, gid
	e.writeProc(312, sweepTestJabali, []int{sweepTestGID}, "/system.slice/jabali-panel-api.service") // service user, gid
	r, err := e.run("alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.cmds) != 0 || len(e.signals) != 0 || len(r.RestartedUnits) != 0 {
		t.Fatalf("cmds=%v signals=%v", e.cmds, e.signals)
	}
}

func TestUserGroupSweep_RefusesProtectedAccounts(t *testing.T) {
	for _, bad := range []string{"jabali", "root", "www-data", "jabali-mail", "jabali-webmail", "jabali-mailrelay", "svc", "Bad Name"} {
		e := newSweepEnv(t)
		e.writeProc(312, sweepTestJabali, []int{sweepTestGID}, "/system.slice/jabali-panel-api.service")
		if _, err := e.run("alice", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
		if len(e.cmds) != 0 || len(e.signals) != 0 {
			t.Errorf("%q: ran %v %v", bad, e.cmds, e.signals)
		}
	}
}

func TestUserGroupSweep_RemovesMembershipOnce(t *testing.T) {
	e := newSweepEnv(t)
	e.setGroup("www-data:x:4242:jabali,alice")
	r, err := e.run("alice", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Removed) != 1 || r.Removed[0] != "alice" {
		t.Fatalf("removed = %v", r.Removed)
	}
	if len(e.cmds) != 1 || e.cmds[0] != "gpasswd -d alice www-data" {
		t.Fatalf("cmds = %v", e.cmds)
	}
	e.setGroup("www-data:x:4242:jabali")
	e.cmds = nil
	r, err = e.run("alice", "bob")
	if err != nil || len(r.Removed) != 0 || len(e.cmds) != 0 {
		t.Fatalf("second call: %v %v %v", r, err, e.cmds)
	}
}

func TestUserGroupSweep_SharedSystemUnitIsSignalledNotRestarted(t *testing.T) {
	e := newSweepEnv(t)
	e.writeProc(320, sweepTestAliceUID, []int{sweepTestGID}, "/system.slice/ssh.service")
	e.writeProc(321, sweepTestAliceUID, []int{sweepTestGID}, "/user.slice/user-2001.slice/user@2001.service/app.slice/x.service")
	e.writeProc(322, sweepTestAliceUID, []int{sweepTestGID}, "/jabali.slice/jabali-user.slice/jabali-user-bob.slice/jabali-fpm@bob.service")
	r, err := e.run("alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.cmds) != 0 || len(r.RestartedUnits) != 0 {
		t.Fatalf("restarted a unit that is not alice's: cmds=%v units=%v", e.cmds, r.RestartedUnits)
	}
	if got := strings.Join(e.signals, ","); got != "320:terminated,321:terminated,322:terminated,320:killed,321:killed,322:killed" {
		t.Fatalf("signals = %s", got)
	}
}

func TestUserGroupSweep_OwnSliceUnitIsRestarted(t *testing.T) {
	e := newSweepEnv(t)
	e.writeProc(330, sweepTestAliceUID, []int{sweepTestGID}, sweepAliceFPM)
	e.writeProc(331, sweepTestAliceUID, []int{sweepTestGID}, "/jabali.slice/jabali-user.slice/jabali-user-alice.slice/jabali-app-x.service")
	r, err := e.run("alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.RestartedUnits, ","); got != "jabali-app-x.service,jabali-fpm@alice.service" {
		t.Fatalf("restarted = %s", got)
	}
}

func TestUserGroupSweep_GidLineCounts(t *testing.T) {
	e := newSweepEnv(t)
	e.writeProcGid(340, sweepTestAliceUID, sweepTestGID, "/user.slice/session-1.scope")
	r, err := e.run("alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.SignalledPIDs) != 1 || r.SignalledPIDs[0] != 340 {
		t.Fatalf("signalled = %v, signals = %v", r.SignalledPIDs, e.signals)
	}
}

func TestUserGroupSweep_OneTermPassOneWaitThenKillOnlyTheStubborn(t *testing.T) {
	e := newSweepEnv(t)
	for _, pid := range []int{350, 351, 352} {
		e.writeProc(pid, sweepTestAliceUID, []int{sweepTestGID}, "/user.slice/session-1.scope")
	}
	var order []string
	e.onKill = func(pid int, sig syscall.Signal) {
		if sig == syscall.SIGTERM && pid != 351 {
			e.rmProc(pid)
		}
	}
	sweepSleep = func(_ context.Context, d time.Duration) {
		if len(order) == 0 || order[len(order)-1] != "wait" {
			order = append(order, "wait")
		}
		e.now = e.now.Add(d)
	}
	start := e.now
	r, err := e.run("alice")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.signals, ","); got != "350:terminated,351:terminated,352:terminated,351:killed" {
		t.Fatalf("signals = %s", got)
	}
	if len(order) != 1 {
		t.Fatalf("waits = %v, want one", order)
	}
	if d := e.now.Sub(start); d > sweepTermGrace+time.Second {
		t.Fatalf("waited %v, want at most one grace", d)
	}
	if len(r.SignalledPIDs) != 3 {
		t.Fatalf("signalled = %v", r.SignalledPIDs)
	}
}
