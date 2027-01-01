package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// updateLockPath is a var so tests can point it at a temp dir.
var updateLockPath = "/run/lock/jabali-update.lock"

// acquireUpdateLock takes the lock that keeps two `jabali update` runs from
// overlapping. It never waits: when another run holds the lock it returns an
// error that names that run's pid.
func acquireUpdateLock(path string) (release func(), err error) {
	// No O_TRUNC: a second run must not wipe the pid of the run that holds the
	// lock. CLOEXEC keeps install.sh and other children from inheriting it.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open update lock: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		defer f.Close()
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		holder := "(pid unknown)"
		b, _ := io.ReadAll(io.LimitReader(f, 32))
		if pid, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && pid > 0 {
			holder = fmt.Sprintf("(pid %d)", pid)
		}
		return nil, fmt.Errorf("another update is running %s", holder)
	}
	// The pid is only for the message above; the flock is the lock. Failing to
	// write it (a full /run/lock) must not stop the update.
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
	}, nil
}

// systemdUnitState returns what `systemctl is-active` prints for the unit
// ("active", "failed", "activating", ...).
func systemdUnitState(ctx context.Context, unit string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// is-active exits non-zero for every state but "active"; the output says which.
	out, _ := exec.CommandContext(ctx, "systemctl", "is-active", unit).Output()
	if s := strings.TrimSpace(string(out)); s != "" {
		return s
	}
	return "unknown"
}

// waitServicesActive polls until every unit is active. On timeout the error
// names each unit that is not, with its last state.
func waitServicesActive(ctx context.Context, state func(ctx context.Context, unit string) string, units []string, timeout, poll time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var down []string
		for _, unit := range units {
			if s := state(ctx, unit); s != "active" {
				down = append(down, fmt.Sprintf("%s is not running after the update (state: %s); see: journalctl -u %s -n 50", unit, s, unit))
			}
		}
		if len(down) == 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return errors.New(strings.Join(down, "; "))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for services after the update: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
}
