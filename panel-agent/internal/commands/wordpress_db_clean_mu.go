package commands

// wordpress_db_clean_mu.go: moving a must-use plugin file out of a WordPress
// install, and putting it back. Both work on a held descriptor of
// <install>/wp-content/mu-plugins, opened beneath the install with no
// symbolic link anywhere on the way; the file itself is opened and removed by
// name in that directory, never by path.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

// wpCleanMUDir opens the install's mu-plugins directory.
func wpCleanMUDir(scope *filesafe.Scope, root string) (*os.File, error) {
	base, err := scope.OpenDirInScope(root)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	fd, err := unix.Openat2(int(base.Fd()), "wp-content/mu-plugins", &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "mu-plugins"), nil
}

// wpCleanMUQuarantine copies the file named in entry to dest (a new file in
// the run's directory, root only), then removes it from the site. Only a
// regular file of at most budget bytes is taken. It fills in the entry's
// mode and checksum, and returns the bytes written to dest.
func wpCleanMUQuarantine(scope *filesafe.Scope, root string, entry *wpCleanRunEntry, dest string, budget int64) (int64, error) {
	dir, err := wpCleanMUDir(scope, root)
	if err != nil {
		return 0, errors.New("the mu-plugins folder can't be opened without following a link")
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), entry.Name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return 0, errors.New("the file is no longer there")
		}
		return 0, errors.New("not a regular file")
	}
	f := os.NewFile(uintptr(fd), entry.Name)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return 0, errors.New("not a regular file")
	}
	limit := int64(wpRepairMaxOriginalBytes)
	if budget < limit {
		limit = budget
	}
	if st.Size > limit {
		return 0, errors.New("the file is too large to save")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return 0, fmt.Errorf("read the file: %w", err)
	}
	if int64(len(data)) > limit {
		return 0, errors.New("the file is too large to save")
	}
	if err := wpCleanWriteFile(dest, data); err != nil {
		_ = os.Remove(dest)
		return 0, fmt.Errorf("save the file: %w", err)
	}
	// Remove the name only while it still is the file that was copied.
	var now unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), entry.Name, &now, unix.AT_SYMLINK_NOFOLLOW); err != nil || now.Dev != st.Dev || now.Ino != st.Ino {
		_ = os.Remove(dest)
		return 0, errors.New("the file changed while it was saved")
	}
	if err := unix.Unlinkat(int(dir.Fd()), entry.Name, 0); err != nil {
		_ = os.Remove(dest)
		return 0, fmt.Errorf("remove the file: %w", err)
	}
	entry.Mode, entry.OldSHA = st.Mode&0o777, wpCleanSHA(data)
	return int64(len(data)), nil
}

// wpCleanMURestore puts a moved file back as a new file owned by the
// tenant, with the mode it had. It refuses when the name is taken.
func wpCleanMURestore(scope *filesafe.Scope, root, osUser string, e wpCleanRunEntry, data []byte) error {
	u, err := wpRepairLookupUser(osUser)
	if err != nil {
		return errors.New("the account can't be looked up")
	}
	uid, e1 := strconv.Atoi(u.Uid)
	gid, e2 := strconv.Atoi(u.Gid)
	if e1 != nil || e2 != nil || uid <= 0 || gid <= 0 {
		return errors.New("the account's ids are not usable")
	}
	dir, err := wpCleanMUDir(scope, root)
	if err != nil {
		return errors.New("the mu-plugins folder can't be opened without following a link")
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), e.Name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		if errors.Is(err, syscall.EEXIST) {
			return errors.New("a file with this name is there now")
		}
		return fmt.Errorf("create the file: %w", err)
	}
	f := os.NewFile(uintptr(fd), e.Name)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = wpRepairFchown(f, uid, gid)
	}
	if err == nil {
		err = f.Chmod(os.FileMode(e.Mode & 0o777))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = unix.Unlinkat(int(dir.Fd()), e.Name, 0)
		return fmt.Errorf("write the file: %w", err)
	}
	return nil
}
