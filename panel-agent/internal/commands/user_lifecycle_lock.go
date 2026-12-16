package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const userLifecycleLockTimeout = 30 * time.Second

// acquireUserLifecycleLock coordinates operations that may write into a user's
// home or tear the account down. Shared holders may provision concurrently.
func acquireUserLifecycleLock(username string, exclusive bool) (*os.File, error) {
	if err := os.MkdirAll(poolApplyLockDir, 0o700); err != nil {
		return nil, fmt.Errorf("create user lifecycle lock dir: %w", err)
	}
	path := filepath.Join(poolApplyLockDir, "user-lifecycle-"+username+".lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open user lifecycle lock: %w", err)
	}
	op := unix.LOCK_SH
	if exclusive {
		op = unix.LOCK_EX
	}
	deadline := time.Now().Add(userLifecycleLockTimeout)
	for {
		err = unix.Flock(int(file.Fd()), op|unix.LOCK_NB)
		if err == nil {
			return file, nil
		}
		if err != unix.EWOULDBLOCK && err != unix.EAGAIN {
			_ = file.Close()
			return nil, fmt.Errorf("acquire user lifecycle flock: %w", err)
		}
		if time.Now().After(deadline) {
			_ = file.Close()
			return nil, fmt.Errorf("user lifecycle lock acquisition timeout (30s)")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
