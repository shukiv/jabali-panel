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

// updateLockPath is directly in /run, where only root can create files.
// /run/lock is world-writable: any local account could create the file there
// first, hold the lock and block every update.
const updateLockPath = "/run/jabali-update.lock"

// lockFileOwnerOK is a var so tests that don't run as root can replace it.
var lockFileOwnerOK = func(st *unix.Stat_t) error {
	if st.Uid != 0 {
		return fmt.Errorf("owned by uid %d, not root", st.Uid)
	}
	return nil
}

// checkLockFile refuses a lock file that an account other than root could have
// made or can write to.
func checkLockFile(f *os.File) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return errors.New("not a regular file")
	}
	if err := lockFileOwnerOK(&st); err != nil {
		return err
	}
	if st.Mode&0o022 != 0 {
		return fmt.Errorf("group/other writable (mode %04o)", st.Mode&0o7777)
	}
	return nil
}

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
	if err := checkLockFile(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("update lock %s: %w", path, err)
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
	// write it (a full /run) must not stop the update.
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

// waitServicesActive polls until every unit has read "active" for the whole
// settle time. Any other state starts that unit's settle time again, so a unit
// that keeps restarting doesn't pass. On timeout the error names each unit that
// didn't make it, with its last state.
func waitServicesActive(ctx context.Context, state func(ctx context.Context, unit string) string, units []string, timeout, poll, settle time.Duration) error {
	deadline := time.Now().Add(timeout)
	activeSince := map[string]time.Time{}
	lastBad := map[string]string{}
	for {
		var down []string
		for _, unit := range units {
			s := state(ctx, unit)
			now := time.Now()
			if s != "active" {
				delete(activeSince, unit)
				lastBad[unit] = s
				down = append(down, fmt.Sprintf("%s is not running after the update (state: %s); see: journalctl -u %s -n 50", unit, s, unit))
				continue
			}
			since, ok := activeSince[unit]
			if !ok {
				since = now
				activeSince[unit] = now
			}
			if now.Sub(since) < settle {
				before := lastBad[unit]
				if before == "" {
					before = "none"
				}
				down = append(down, fmt.Sprintf("%s did not stay running for %s after the update (last other state: %s); see: journalctl -u %s -n 50", unit, settle, before, unit))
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
