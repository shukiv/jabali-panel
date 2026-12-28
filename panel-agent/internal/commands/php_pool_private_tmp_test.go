package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testHostNS = "mnt:[4026531841]"

type privTmpUnit struct {
	pid        int
	privateTmp string // "yes" / "no"
	reload     string // "yes" / "no"
	ns         string // mount namespace of the master
	restartErr error
}

// privTmpFake stands in for systemctl and /proc.
type privTmpFake struct {
	mu        sync.Mutex
	units     map[string]*privTmpUnit
	order     []string
	listRaw   []string // extra raw list-units lines
	hostNS    string
	hostErr   error
	verbs     []string
	restarts  []string
	onRestart func(slug string) // runs inside try-restart, before it returns
}

func (f *privTmpFake) add(slug string, u privTmpUnit) {
	if f.units == nil {
		f.units = map[string]*privTmpUnit{}
	}
	if u.privateTmp == "" {
		u.privateTmp = "yes"
	}
	if u.reload == "" {
		u.reload = "no"
	}
	if u.ns == "" {
		u.ns = testHostNS
	}
	f.units[slug] = &u
	f.order = append(f.order, slug)
}

func (f *privTmpFake) systemctl(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(args) == 0 {
		return "", errors.New("no verb")
	}
	f.verbs = append(f.verbs, args[0])
	switch args[0] {
	case "list-units":
		var b strings.Builder
		for _, s := range f.order {
			fmt.Fprintf(&b, "jabali-fpm@%s.service loaded active running PHP-FPM\n", s)
		}
		for _, l := range f.listRaw {
			b.WriteString(l + "\n")
		}
		return b.String(), nil
	case "show":
		for _, s := range f.order {
			if args[1] == "jabali-fpm@"+s+".service" {
				u := f.units[s]
				return fmt.Sprintf("MainPID=%d\nPrivateTmp=%s\nNeedDaemonReload=%s\n", u.pid, u.privateTmp, u.reload), nil
			}
		}
		return "", errors.New("unknown unit " + args[1])
	case "try-restart":
		for _, s := range f.order {
			if args[1] == "jabali-fpm@"+s+".service" {
				f.restarts = append(f.restarts, s)
				if f.onRestart != nil {
					f.onRestart(s)
				}
				return "", f.units[s].restartErr
			}
		}
		return "", errors.New("unknown unit " + args[1])
	}
	return "", errors.New("unexpected verb " + args[0])
}

func (f *privTmpFake) readlink(path string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if path == "/proc/1/ns/mnt" {
		return f.hostNS, f.hostErr
	}
	for _, u := range f.units {
		if path == "/proc/"+strconv.Itoa(u.pid)+"/ns/mnt" && u.pid > 0 {
			return u.ns, nil
		}
	}
	return "", errors.New("no such process")
}

func runPrivTmp(t *testing.T, f *privTmpFake) string {
	t.Helper()
	if f.hostNS == "" && f.hostErr == nil {
		f.hostNS = testHostNS
	}
	oldSys, oldRL, oldPause, oldUser, oldLock := fpmPrivateTmpSystemctl, fpmReadlink, fpmPrivateTmpPause, osUserExists, poolApplyLockDir
	fpmPrivateTmpSystemctl, fpmReadlink, fpmPrivateTmpPause = f.systemctl, f.readlink, 0
	osUserExists = func(string) bool { return true }
	poolApplyLockDir = t.TempDir()
	t.Cleanup(func() {
		fpmPrivateTmpSystemctl, fpmReadlink, fpmPrivateTmpPause, osUserExists, poolApplyLockDir = oldSys, oldRL, oldPause, oldUser, oldLock
	})
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ConvergeFPMPrivateTmp(ctx, log)
	return buf.String()
}

func TestConvergeFPMPrivateTmpRestartsHostNamespacePool(t *testing.T) {
	f := &privTmpFake{}
	f.add("alice", privTmpUnit{pid: 100})
	runPrivTmp(t, f)
	if len(f.restarts) != 1 || f.restarts[0] != "alice" {
		t.Fatalf("restarts = %v, want [alice]", f.restarts)
	}
}

func TestConvergeFPMPrivateTmpSkipsPoolInOwnNamespace(t *testing.T) {
	f := &privTmpFake{}
	f.add("alice", privTmpUnit{pid: 100, ns: "mnt:[4026532999]"})
	runPrivTmp(t, f)
	if len(f.restarts) != 0 {
		t.Fatalf("restarts = %v, want none", f.restarts)
	}
}

func TestConvergeFPMPrivateTmpSkipsPoolWithoutMaster(t *testing.T) {
	f := &privTmpFake{}
	f.add("alice", privTmpUnit{pid: 0})
	runPrivTmp(t, f)
	if len(f.restarts) != 0 {
		t.Fatalf("restarts = %v, want none", f.restarts)
	}
}

func TestConvergeFPMPrivateTmpNothingLoadedPrivate(t *testing.T) {
	f := &privTmpFake{}
	f.add("alice", privTmpUnit{pid: 100, privateTmp: "no"})
	f.add("bob", privTmpUnit{pid: 101, privateTmp: "no"})
	out := runPrivTmp(t, f)
	if len(f.restarts) != 0 {
		t.Fatalf("restarts = %v, want none", f.restarts)
	}
	if !strings.Contains(out, "not converging") {
		t.Fatalf("missing info line: %s", out)
	}
}

func TestConvergeFPMPrivateTmpOneInstanceDoesNotVouchForOthers(t *testing.T) {
	f := &privTmpFake{}
	f.add("pma", privTmpUnit{pid: 100, privateTmp: "yes"})
	f.add("alice", privTmpUnit{pid: 101, privateTmp: "no"})
	runPrivTmp(t, f)
	for _, s := range f.restarts {
		if s == "alice" {
			t.Fatalf("alice restarted although its own unit has PrivateTmp=no: %v", f.restarts)
		}
	}
}

func TestConvergeFPMPrivateTmpSkipsPoolNeedingDaemonReload(t *testing.T) {
	f := &privTmpFake{}
	f.add("alice", privTmpUnit{pid: 100})
	f.add("bob", privTmpUnit{pid: 101, reload: "yes"})
	runPrivTmp(t, f)
	if len(f.restarts) != 1 || f.restarts[0] != "alice" {
		t.Fatalf("restarts = %v, want [alice]", f.restarts)
	}
}

func TestConvergeFPMPrivateTmpHostNamespaceUnreadable(t *testing.T) {
	f := &privTmpFake{hostErr: errors.New("denied")}
	f.add("alice", privTmpUnit{pid: 100})
	runPrivTmp(t, f)
	if len(f.restarts) != 0 {
		t.Fatalf("restarts = %v, want none", f.restarts)
	}
}

func TestConvergeFPMPrivateTmpOneFailureDoesNotStopTheRest(t *testing.T) {
	f := &privTmpFake{}
	f.add("alice", privTmpUnit{pid: 100})
	f.add("bob", privTmpUnit{pid: 101, restartErr: errors.New("boom")})
	f.add("carol", privTmpUnit{pid: 102})
	out := runPrivTmp(t, f)
	if len(f.restarts) != 3 {
		t.Fatalf("restarts = %v, want all three tried", f.restarts)
	}
	for _, want := range []string{"restarted=2", "failed=1", "bob"} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary lacks %q: %s", want, out)
		}
	}
}

func TestConvergeFPMPrivateTmpIgnoresInvalidSlug(t *testing.T) {
	f := &privTmpFake{}
	f.add("alice", privTmpUnit{pid: 100})
	f.listRaw = []string{"jabali-fpm@../x.service loaded active running PHP-FPM"}
	runPrivTmp(t, f)
	if len(f.restarts) != 1 || f.restarts[0] != "alice" {
		t.Fatalf("restarts = %v, want [alice]", f.restarts)
	}
}

func TestConvergeFPMPrivateTmpOnlyTryRestart(t *testing.T) {
	f := &privTmpFake{}
	f.add("alice", privTmpUnit{pid: 100})
	f.add("bob", privTmpUnit{pid: 101})
	runPrivTmp(t, f)
	for _, v := range f.verbs {
		switch v {
		case "list-units", "show", "try-restart":
		default:
			t.Fatalf("unexpected systemctl verb %q in %v", v, f.verbs)
		}
	}
	if len(f.restarts) != 2 {
		t.Fatalf("restarts = %v", f.restarts)
	}
}

func TestConvergeFPMPrivateTmpSkipsPoolOfGoneAccount(t *testing.T) {
	f := &privTmpFake{}
	f.add("alice", privTmpUnit{pid: 100})
	f.add("bob", privTmpUnit{pid: 101})
	runPrivTmp(t, f)
	f.restarts = nil
	f.hostNS = testHostNS
	osUserExists = func(u string) bool { return u != "alice" }
	var buf bytes.Buffer
	ConvergeFPMPrivateTmp(context.Background(), slog.New(slog.NewTextHandler(&buf, nil)))
	if len(f.restarts) != 1 || f.restarts[0] != "bob" {
		t.Fatalf("restarts = %v, want [bob]", f.restarts)
	}
	out := buf.String()
	for _, want := range []string{"restarted=1 ", "skipped_no_account=1", "restarted_slugs=bob "} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary lacks %q: %s", want, out)
		}
	}
}

func TestConvergeFPMPrivateTmpHostPoolWithoutOSUserNotCountedRestarted(t *testing.T) {
	f := &privTmpFake{}
	f.add("pma", privTmpUnit{pid: 100})
	runPrivTmp(t, f)
	f.restarts = nil
	osUserExists = func(string) bool { return false }
	var buf bytes.Buffer
	ConvergeFPMPrivateTmp(context.Background(), slog.New(slog.NewTextHandler(&buf, nil)))
	if len(f.restarts) != 0 {
		t.Fatalf("restarts = %v, want none", f.restarts)
	}
	out := buf.String()
	for _, want := range []string{"restarted=0 ", "skipped_no_account=1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary lacks %q: %s", want, out)
		}
	}
	if strings.Contains(out, "restarted_slugs=pma") {
		t.Fatalf("pma listed as restarted: %s", out)
	}
}

func TestConvergeFPMPrivateTmpCancelDuringPauseStops(t *testing.T) {
	f := &privTmpFake{hostNS: testHostNS}
	f.add("alice", privTmpUnit{pid: 100})
	f.add("bob", privTmpUnit{pid: 101})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onRestart = func(string) { time.AfterFunc(20*time.Millisecond, cancel) } // lands inside the pause
	oldSys, oldRL, oldPause, oldUser, oldLock := fpmPrivateTmpSystemctl, fpmReadlink, fpmPrivateTmpPause, osUserExists, poolApplyLockDir
	fpmPrivateTmpSystemctl, fpmReadlink, fpmPrivateTmpPause = f.systemctl, f.readlink, 2*time.Second
	osUserExists = func(string) bool { return true }
	poolApplyLockDir = t.TempDir()
	t.Cleanup(func() {
		fpmPrivateTmpSystemctl, fpmReadlink, fpmPrivateTmpPause, osUserExists, poolApplyLockDir = oldSys, oldRL, oldPause, oldUser, oldLock
	})
	var buf bytes.Buffer
	ConvergeFPMPrivateTmp(ctx, slog.New(slog.NewTextHandler(&buf, nil)))
	if len(f.restarts) != 1 || f.restarts[0] != "alice" {
		t.Fatalf("restarts = %v, want only [alice]", f.restarts)
	}
	out := buf.String()
	for _, want := range []string{"restarted=1 ", "failed=0 ", "restarted_slugs=alice ", "failed_slugs=\"\""} {
		if !strings.Contains(out, want) {
			t.Fatalf("summary lacks %q: %s", want, out)
		}
	}
}
