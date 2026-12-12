package fsperm

import (
	"context"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// LinkTree fills dst with a copy of src made of hard links, as cp -al does:
// every directory is made new in dst with src's owner, mode, POSIX ACLs
// (access and default) and times, and every other entry (file, symlink,
// FIFO, ...) is hard-linked. dst itself gets src's owner, mode, ACLs and times
// last. Other extended attributes are not copied. It runs AS ROOT from a
// tenant-writable src.
//
// SECURITY: both trees are walked by file descriptor. Every entry is reached
// from its held parent by name (Fstatat, Openat with O_NOFOLLOW, Linkat
// without AT_SYMLINK_FOLLOW), never by path: a symlink is linked as the
// symlink itself, and a directory swapped for a link while the walk runs is
// skipped, so nothing outside src is reached and nothing is written outside
// dst. A tree deeper than linkTreeMaxDepth fails the call: each level holds
// two descriptors open. The walk stops with ctx's error once ctx is done.
func LinkTree(ctx context.Context, src, dst *os.File) error {
	sfd, dfd := int(src.Fd()), int(dst.Fd())
	if err := walkLink(ctx, sfd, dfd, 0); err != nil {
		return err
	}
	var st unix.Stat_t
	if err := unix.Fstat(sfd, &st); err != nil {
		return fmt.Errorf("fstat: %w", err)
	}
	return copyDirAttrs(sfd, dfd, &st)
}

// linkTreeMaxDepth bounds how deep LinkTree goes. A var so tests can lower it.
var linkTreeMaxDepth = 4096

// walkLink links or makes in dfd every entry of the directory sfd, depth
// levels below the top.
func walkLink(ctx context.Context, sfd, dfd, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > linkTreeMaxDepth {
		return fmt.Errorf("deeper than %d levels", linkTreeMaxDepth)
	}
	names, err := readEntryNames(sfd)
	if err != nil {
		return err
	}
	for _, name := range names {
		var st unix.Stat_t
		if err := unix.Fstatat(sfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue // vanished — skip
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			if err := unix.Linkat(sfd, name, dfd, name, 0); err != nil {
				return fmt.Errorf("link %s: %w", name, err)
			}
			continue
		}
		if beforeDescend != nil {
			beforeDescend(sfd, name)
		}
		cs, oerr := unix.Openat(sfd, name, openFlags, 0)
		if oerr != nil {
			continue // no longer a directory: skip, never follow
		}
		err := linkDir(ctx, cs, dfd, name, depth+1)
		unix.Close(cs)
		if err != nil {
			return err
		}
	}
	return nil
}

// linkDir makes name in dfd for the source directory cs and fills it.
func linkDir(ctx context.Context, cs, dfd int, name string, depth int) error {
	var st unix.Stat_t
	if err := unix.Fstat(cs, &st); err != nil {
		return fmt.Errorf("fstat %s: %w", name, err)
	}
	if err := unix.Mkdirat(dfd, name, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", name, err)
	}
	cd, err := unix.Openat(dfd, name, openFlags, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}
	defer unix.Close(cd)
	if err := walkLink(ctx, cs, cd, depth); err != nil {
		return err
	}
	return copyDirAttrs(cs, cd, &st)
}

// copyDirAttrs gives the directory fd the owner, mode and times in st, the
// source directory sfd's, and sfd's POSIX ACLs.
func copyDirAttrs(sfd, fd int, st *unix.Stat_t) error {
	if err := unix.Fchown(fd, int(st.Uid), int(st.Gid)); err != nil {
		return fmt.Errorf("fchown: %w", err)
	}
	// ACLs before the mode, so the mode ends as src's: setting or removing
	// an access ACL rewrites the group bits.
	if err := copyACLs(sfd, fd); err != nil {
		return err
	}
	if err := unix.Fchmod(fd, st.Mode&0o7777); err != nil {
		return fmt.Errorf("fchmod: %w", err)
	}
	tv := []unix.Timeval{unix.NsecToTimeval(st.Atim.Nano()), unix.NsecToTimeval(st.Mtim.Nano())}
	if err := unix.Futimes(fd, tv); err != nil {
		return fmt.Errorf("futimes: %w", err)
	}
	return nil
}

// aclNames are the extended attributes that hold a directory's POSIX ACLs.
var aclNames = []string{"system.posix_acl_access", "system.posix_acl_default"}

// copyACLs makes the directory fd's POSIX ACLs (access and default) those of
// the directory sfd, by descriptor: each one sfd has is set on fd, and one
// sfd has not is removed from fd (a new directory inherits its parent's
// default ACL). A filesystem without ACLs is skipped.
func copyACLs(sfd, fd int) error {
	for _, name := range aclNames {
		val, err := fgetxattr(sfd, name)
		switch {
		case errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.EOPNOTSUPP):
			return nil
		case errors.Is(err, unix.ENODATA):
			if rErr := unix.Fremovexattr(fd, name); rErr != nil && !errors.Is(rErr, unix.ENODATA) &&
				!errors.Is(rErr, unix.ENOTSUP) && !errors.Is(rErr, unix.EOPNOTSUPP) {
				return fmt.Errorf("remove %s: %w", name, rErr)
			}
		case err != nil:
			return fmt.Errorf("read %s: %w", name, err)
		default:
			if sErr := unix.Fsetxattr(fd, name, val, 0); sErr != nil &&
				!errors.Is(sErr, unix.ENOTSUP) && !errors.Is(sErr, unix.EOPNOTSUPP) {
				return fmt.Errorf("set %s: %w", name, sErr)
			}
		}
	}
	return nil
}

// fgetxattr reads the extended attribute name of fd, whatever its size.
func fgetxattr(fd int, name string) ([]byte, error) {
	for {
		n, err := unix.Fgetxattr(fd, name, nil)
		if err != nil {
			return nil, err
		}
		buf := make([]byte, n)
		n, err = unix.Fgetxattr(fd, name, buf)
		if errors.Is(err, unix.ERANGE) {
			continue // it grew since the size was read
		}
		if err != nil {
			return nil, err
		}
		return buf[:n], nil
	}
}
