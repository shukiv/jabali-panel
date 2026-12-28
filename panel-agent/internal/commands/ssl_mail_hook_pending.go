package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// A mail certificate whose deploy hook failed on the first issue is still
// "issued" on the panel side, and every later reissue is a certbot Skip that
// does not run the hook. A root-only marker per domain remembers the failed
// hook so the next Skipped run retries it.
var (
	mailCertHookPendingDir = "/var/lib/jabali/mail-cert-hook-pending"
	// mailCertHookPendingUID is the owner the marker directory must have;
	// tests point it at the test user.
	mailCertHookPendingUID = 0
)

func mailCertHookMarkerPath(domainID string) (string, error) {
	if !isValidULID(domainID) {
		return "", fmt.Errorf("domain_id %q is not a ULID", domainID)
	}
	return filepath.Join(mailCertHookPendingDir, domainID), nil
}

// ensureMailCertHookDir creates the marker directory (0700) and requires a
// real directory, not a symlink, owned by mailCertHookPendingUID.
func ensureMailCertHookDir() error {
	if err := os.MkdirAll(mailCertHookPendingDir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", mailCertHookPendingDir, err)
	}
	fi, err := os.Lstat(mailCertHookPendingDir)
	if err != nil {
		return fmt.Errorf("stat %s: %w", mailCertHookPendingDir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", mailCertHookPendingDir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != mailCertHookPendingUID {
		return fmt.Errorf("%s is not owned by uid %d", mailCertHookPendingDir, mailCertHookPendingUID)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(mailCertHookPendingDir, 0o700); err != nil {
			return fmt.Errorf("chmod %s: %w", mailCertHookPendingDir, err)
		}
	}
	return nil
}

// setMailCertHookPending writes the marker atomically: temp file (0600) in the
// same directory, then rename.
func setMailCertHookPending(domainID string) error {
	path, err := mailCertHookMarkerPath(domainID)
	if err != nil {
		return err
	}
	if err := ensureMailCertHookDir(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(mailCertHookPendingDir, ".marker-*")
	if err != nil {
		return fmt.Errorf("create marker: %w", err)
	}
	tmpName := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close marker: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("write marker: %w", err)
	}
	return nil
}

// mailCertHookPending reports whether a regular marker file exists.
func mailCertHookPending(domainID string) bool {
	path, err := mailCertHookMarkerPath(domainID)
	if err != nil {
		return false
	}
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

// clearMailCertHookPending removes the marker. Best effort: a marker that stays
// only costs one extra hook run.
func clearMailCertHookPending(domainID string) {
	if path, err := mailCertHookMarkerPath(domainID); err == nil {
		_ = os.Remove(path)
	}
}
