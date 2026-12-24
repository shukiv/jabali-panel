package commands

import (
	"context"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// beforeLinkDescend, when set, runs between seeing a directory entry and
// opening it. Tests use it to swap the entry, as a racing tenant would.
var beforeLinkDescend func(dfd int, name string)

// linkTree hard-links the tree under the held directory src into the held
// directory dst, working only by descriptor: no path is looked up twice, so a
// directory swapped for a link while the copy runs is never entered.
//
//   - a directory is made in dst (same owner, mode and times) and entered with
//     O_NOFOLLOW;
//   - anything else (file, link, fifo…) is linked as itself, never opened;
//   - an entry that vanished is skipped; a directory that became something
//     else before it was opened is linked as that entry.
//
// dst's own owner, mode and times are left as they are.
func linkTree(ctx context.Context, src, dst int) error {
	return linkTreeDepth(ctx, src, dst, 0)
}

// maxLinkTreeDepth bounds the walk: each level holds two descriptors in the
// agent process, so one deep tree must not use them all.
const maxLinkTreeDepth = 1024

func linkTreeDepth(ctx context.Context, src, dst, depth int) error {
	if depth > maxLinkTreeDepth {
		return fmt.Errorf("docroot nested deeper than %d folders", maxLinkTreeDepth)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("link tree: %w", err)
	}
	// A fresh description of the directory, so reading it never moves the
	// offset of the caller's descriptor.
	rfd, err := unix.Openat(src, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open directory: %w", err)
	}
	d := os.NewFile(uintptr(rfd), "dir")
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return fmt.Errorf("list directory: %w", err)
	}
	for i, name := range names {
		if i%256 == 255 {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("link tree: %w", err)
			}
		}
		var st unix.Stat_t
		if err := unix.Fstatat(src, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return fmt.Errorf("stat %s: %w", name, err)
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			if beforeLinkDescend != nil {
				beforeLinkDescend(src, name)
			}
			done, err := linkSubdir(ctx, src, dst, name, depth)
			if err != nil {
				return err
			}
			if done {
				continue
			}
			// No longer a directory: link the entry itself below.
		}
		if err := unix.Linkat(src, name, dst, name, 0); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return fmt.Errorf("link %s: %w", name, err)
		}
	}
	return nil
}

// linkSubdir copies the directory name. done is false when name is no longer
// a directory (or is gone) and so was not entered.
func linkSubdir(ctx context.Context, src, dst int, name string, depth int) (done bool, err error) {
	sfd, err := unix.Openat(src, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ENOENT) {
			return false, nil
		}
		return false, fmt.Errorf("open %s: %w", name, err)
	}
	defer unix.Close(sfd)
	var st unix.Stat_t
	if err := unix.Fstat(sfd, &st); err != nil {
		return false, fmt.Errorf("stat %s: %w", name, err)
	}
	if err := unix.Mkdirat(dst, name, 0o700); err != nil {
		return false, fmt.Errorf("mkdir %s: %w", name, err)
	}
	dfd, err := unix.Openat(dst, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, fmt.Errorf("open new %s: %w", name, err)
	}
	defer unix.Close(dfd)
	if err := linkTreeDepth(ctx, sfd, dfd, depth+1); err != nil {
		return false, err
	}
	// Last, so a read-only directory mode never blocks filling it.
	if err := unix.Fchown(dfd, int(st.Uid), int(st.Gid)); err != nil {
		return false, fmt.Errorf("chown %s: %w", name, err)
	}
	if err := unix.Fchmod(dfd, st.Mode&0o7777); err != nil {
		return false, fmt.Errorf("chmod %s: %w", name, err)
	}
	ts := []unix.Timespec{st.Atim, st.Mtim}
	if err := unix.UtimesNanoAt(dfd, ".", ts, 0); err != nil {
		return false, fmt.Errorf("times %s: %w", name, err)
	}
	return true, nil
}
