// Package fsperm applies group-ownership + setgid to web docroots in a
// way that is safe to run AS ROOT over a tenant-writable directory tree.
//
// jabali serves tenant files as <user>:www-data 0640 and nginx (www-data)
// reads them via the www-data group; per-user PHP-FPM writes new files as
// <user>:<user>, so docroots must be group www-data + setgid for fresh
// uploads to be readable (see feedback: docroot-setgid-www-data).
//
// SECURITY (TOCTOU): a naive `filepath.Walk` + path-based `os.Chmod`
// is exploitable here — the tenant owns the tree, so between Walk's
// Lstat and a later os.Chmod(path) they can swap a directory (or any
// intermediate path component) for a symlink and redirect the
// privileged chmod onto an arbitrary target (e.g. setgid on a dir
// outside their home). O_NOFOLLOW on the final component is not enough,
// because the *intermediate* components of a full path string are still
// resolved (and followed) by the kernel.
//
// This package therefore never passes a multi-component tenant path to a
// privileged syscall. It opens a trusted anchor (the user's home) with
// O_NOFOLLOW|O_DIRECTORY and descends one component at a time with
// openat(parentfd, name, O_NOFOLLOW|O_DIRECTORY); every chown/chmod
// targets a verified file descriptor (Fchown/Fchmod) or a single
// component relative to a verified dir fd (Fchownat AT_SYMLINK_NOFOLLOW).
// A component that was raced to a symlink/non-dir fails the openat and is
// skipped — the operation can only ever land inside the real tree.
package fsperm

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const openFlags = unix.O_NOFOLLOW | unix.O_DIRECTORY | unix.O_RDONLY | unix.O_CLOEXEC

// applyDirFd sets group=gid (owner preserved) and the setgid bit on the
// directory referenced by dfd. Operates on the fd only — no path.
func applyDirFd(dfd, gid int) error {
	if err := unix.Fchown(dfd, -1, gid); err != nil {
		return fmt.Errorf("fchown: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(dfd, &st); err != nil {
		return fmt.Errorf("fstat: %w", err)
	}
	if err := unix.Fchmod(dfd, st.Mode&0o7777|unix.S_ISGID); err != nil {
		return fmt.Errorf("fchmod: %w", err)
	}
	return nil
}

// readEntryNames lists the immediate entry names of the dir at dfd using
// a fresh openat(".") fd, so the caller's dfd offset is untouched and no
// symlink is followed.
func readEntryNames(dfd int) ([]string, error) {
	return readDirNames(dfd, -1)
}

func readDirNames(dfd, n int) ([]string, error) {
	rfd, err := unix.Openat(dfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(rfd), ".")
	defer f.Close()
	return f.Readdirnames(n)
}

// walkApply recurses the tree rooted at the directory fd dfd, applying
// group+setgid to every real directory and group-only (no setgid) to
// every other non-symlink entry. Symlinks are never touched. Entries
// raced to a symlink/non-dir between the fstatat and the openat are
// skipped, never followed.
func walkApply(dfd, gid int) error {
	if err := applyDirFd(dfd, gid); err != nil {
		return err
	}
	names, err := readEntryNames(dfd)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == "." || name == ".." {
			continue
		}
		var cst unix.Stat_t
		if err := unix.Fstatat(dfd, name, &cst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue // vanished — skip
		}
		switch cst.Mode & unix.S_IFMT {
		case unix.S_IFLNK:
			continue // never follow / touch a tenant symlink
		case unix.S_IFDIR:
			cfd, err := unix.Openat(dfd, name, openFlags, 0)
			if err != nil {
				continue // raced to symlink/non-dir — skip safely
			}
			err = walkApply(cfd, gid)
			unix.Close(cfd)
			if err != nil {
				return err
			}
		default:
			// Regular file etc: flip group only, no symlink follow.
			if err := unix.Fchownat(dfd, name, -1, gid, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return fmt.Errorf("fchownat %s: %w", name, err)
			}
		}
	}
	return nil
}

// GroupSetgidTree applies group=gid + setgid to the directory tree rooted
// at root, symlink-safely. root itself must be a real directory (opened
// O_NOFOLLOW); if it was swapped for a symlink the call fails rather than
// following it.
func GroupSetgidTree(root string, gid int) error {
	fd, err := unix.Open(root, openFlags, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", root, err)
	}
	defer unix.Close(fd)
	return walkApply(fd, gid)
}

// GroupSetgidDir is GroupSetgidTree for dir, a directory already opened
// without following a symlink.
func GroupSetgidDir(dir *os.File, gid int) error {
	return walkApply(int(dir.Fd()), gid)
}

// GroupReadTree adds group read to every regular file and group read and
// search to every directory under root, root included, AS ROOT over a
// tenant-writable tree, so nginx (www-data) can read it. root is reached
// from anchor as for ChownTree.
//
// SECURITY: the walk is by file descriptor, as walkChown. A symlink is
// never followed or changed: every entry is opened with O_NOFOLLOW, and one
// that is a symlink by then is skipped. A file is changed through its own
// descriptor (Fchmod), and only when that descriptor is a regular file.
//
// A regular file whose name is in ownerOnly (e.g. a secret config file) gets
// 0600 instead, in the same walk, as in ChmodTree: the pass never widens it.
func GroupReadTree(anchor, root string, ownerOnly ...string) error {
	fd, err := openUnder(anchor, root)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	names := make(map[string]bool, len(ownerOnly))
	for _, n := range ownerOnly {
		names[n] = true
	}
	return walkGroupRead(fd, names)
}

func walkGroupRead(dfd int, ownerOnly map[string]bool) error {
	var st unix.Stat_t
	if err := unix.Fstat(dfd, &st); err != nil {
		return fmt.Errorf("fstat: %w", err)
	}
	if err := unix.Fchmod(dfd, st.Mode&0o7777|0o050); err != nil {
		return fmt.Errorf("fchmod: %w", err)
	}
	names, err := readEntryNames(dfd)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == "." || name == ".." {
			continue
		}
		var cst unix.Stat_t
		if err := unix.Fstatat(dfd, name, &cst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue // vanished — skip
		}
		kind := cst.Mode & unix.S_IFMT
		if kind != unix.S_IFDIR && kind != unix.S_IFREG {
			continue // symlinks and special files are left alone
		}
		if beforeDescend != nil {
			beforeDescend(dfd, name)
		}
		if kind == unix.S_IFDIR {
			cfd, oerr := unix.Openat(dfd, name, openFlags, 0)
			if oerr != nil {
				continue // no longer a directory — skip
			}
			err = walkGroupRead(cfd, ownerOnly)
			unix.Close(cfd)
			if err != nil {
				return err
			}
			continue
		}
		// O_NONBLOCK: a FIFO opens without waiting, and the fstat below
		// leaves it alone.
		ffd, oerr := unix.Openat(dfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if oerr != nil {
			continue // a symlink or gone — skip
		}
		var fst unix.Stat_t
		err = unix.Fstat(ffd, &fst)
		if err == nil && fst.Mode&unix.S_IFMT == unix.S_IFREG {
			mode := fst.Mode&0o7777 | 0o040
			if ownerOnly[name] {
				mode = 0o600
			}
			err = unix.Fchmod(ffd, mode)
		}
		unix.Close(ffd)
		if err != nil {
			return fmt.Errorf("fchmod %s: %w", name, err)
		}
	}
	return nil
}

// RepairDocrootGroup makes a web docroot readable by nginx (www-data)
// without following any tenant symlink. It anchors at userHome (a
// trusted, root-or-user-owned dir that it never modifies), descends each
// path component from userHome to docroot via openat O_NOFOLLOW applying
// group+setgid to the traversal-chain dirs (so www-data keeps +x to
// reach the root), then recurses the docroot subtree.
//
// docroot must be strictly under userHome. gid is the www-data gid.
func RepairDocrootGroup(userHome, docroot string, gid int) error {
	rel, err := filepath.Rel(filepath.Clean(userHome), filepath.Clean(docroot))
	if err != nil || rel == "." || rel == "" || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return fmt.Errorf("docroot %q is not under %q", docroot, userHome)
	}

	anchor, err := unix.Open(filepath.Clean(userHome), openFlags, 0)
	if err != nil {
		return fmt.Errorf("open anchor %s: %w", userHome, err)
	}
	defer unix.Close(anchor)

	comps := strings.Split(rel, string(os.PathSeparator))
	fds := make([]int, 0, len(comps))
	defer func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
	}()

	cur := anchor
	for _, comp := range comps {
		child, oerr := unix.Openat(cur, comp, openFlags, 0)
		if oerr != nil {
			return fmt.Errorf("descend %s: %w", comp, oerr)
		}
		fds = append(fds, child)
		cur = child
	}

	// Apply to the intermediate chain dirs (everything but the docroot
	// leaf); the leaf + its subtree are handled by walkApply.
	for i := 0; i < len(fds)-1; i++ {
		if err := applyDirFd(fds[i], gid); err != nil {
			return err
		}
	}
	return walkApply(cur, gid)
}

// ChownTree sets owner uid and group gid on root and everything under it,
// AS ROOT over a tenant-writable tree. A symlink is chowned itself, never
// followed.
//
// root is reached from anchor one component at a time (openat O_NOFOLLOW),
// so a symlink planted between anchor and root fails the call instead of
// redirecting it. anchor must be a directory the tenant can't swap for a
// link (their home: /home belongs to root). root may equal anchor.
//
// SECURITY (TOCTOU): the walk is by file descriptor, the same way as
// walkApply. A directory the tenant swaps for a symlink after it was seen is
// chowned as the link (AT_SYMLINK_NOFOLLOW), and the walk never enters it.
func ChownTree(anchor, root string, uid, gid int) error {
	fd, err := openUnder(anchor, root)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return walkChown(fd, uid, gid)
}

// CheckCreatedDir refuses signs of a directory swap between mkdirat and
// openat, before the caller changes permissions or ownership. The umask can
// narrow the permissions and a setgid parent can supply the setgid bit.
func CheckCreatedDir(fd int, mkdirMode uint32) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("stat new directory: %w: %w", err, unix.EXDEV)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("expected a directory: %w", unix.EXDEV)
	}
	if st.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("unexpected owner of new directory (uid %d): %w", st.Uid, unix.EXDEV)
	}
	if st.Mode&0o777&^(mkdirMode&0o777) != 0 {
		return fmt.Errorf("new directory permissions %#o exceed mkdir mode %#o: %w", st.Mode&0o777, mkdirMode, unix.EXDEV)
	}
	names, err := readDirNames(fd, 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read new directory: %w: %w", err, unix.EXDEV)
	}
	if len(names) != 0 {
		return fmt.Errorf("new directory is not empty: %w", unix.EXDEV)
	}
	return nil
}

// ChmodTree sets dirMode on root and every directory under it, and fileMode
// on every regular file, AS ROOT over a tenant-writable tree. root is reached
// from anchor as for ChownTree. A symlink is skipped, never followed; FIFOs,
// devices and sockets are left alone.
//
// The walk is by file descriptor: a directory is chmodded through the fd it
// was opened with, a file through an O_NOFOLLOW fd checked to be a regular
// file. An entry swapped for a symlink after it was seen fails its open and
// is skipped.
//
// A regular file whose name is in ownerOnly (e.g. a secret config file) gets
// 0600 instead of fileMode, in the same walk.
func ChmodTree(anchor, root string, dirMode, fileMode uint32, ownerOnly ...string) error {
	fd, err := openUnder(anchor, root)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	names := make(map[string]bool, len(ownerOnly))
	for _, n := range ownerOnly {
		names[n] = true
	}
	return walkChmod(fd, func(_ uint32, isDir bool) uint32 {
		if isDir {
			return dirMode
		}
		return fileMode
	}, names)
}

// AddModeTree ORs dirAdd into the mode of root and every directory under it,
// and fileAdd into every regular file, AS ROOT over a tenant-writable tree.
// It walks like ChmodTree (same anchor rule, links skipped, FIFOs, devices
// and sockets left alone); the current mode is read from the same
// descriptor that is then chmodded.
func AddModeTree(anchor, root string, dirAdd, fileAdd uint32) error {
	fd, err := openUnder(anchor, root)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return walkChmod(fd, func(cur uint32, isDir bool) uint32 {
		if isDir {
			return cur | dirAdd
		}
		return cur | fileAdd
	}, nil)
}

// walkChmod chmods the directory at dfd and, recursively, what is in it. next
// maps an entry's current permission bits to the ones to set; a regular file
// named in ownerOnly gets 0600.
func walkChmod(dfd int, next func(cur uint32, isDir bool) uint32, ownerOnly map[string]bool) error {
	var dst unix.Stat_t
	if err := unix.Fstat(dfd, &dst); err != nil {
		return fmt.Errorf("fstat: %w", err)
	}
	if err := unix.Fchmod(dfd, next(dst.Mode&0o7777, true)); err != nil {
		return fmt.Errorf("fchmod: %w", err)
	}
	names, err := readEntryNames(dfd)
	if err != nil {
		return err
	}
	for _, name := range names {
		var cst unix.Stat_t
		if err := unix.Fstatat(dfd, name, &cst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue // vanished — skip
		}
		switch cst.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			if beforeDescend != nil {
				beforeDescend(dfd, name)
			}
			cfd, oerr := unix.Openat(dfd, name, openFlags, 0)
			if oerr != nil {
				continue // no longer a directory: skip, never follow
			}
			err = walkChmod(cfd, next, ownerOnly)
			unix.Close(cfd)
			if err != nil {
				return err
			}
		case unix.S_IFREG:
			fn := next
			if ownerOnly[name] {
				fn = func(uint32, bool) uint32 { return 0o600 }
			}
			if err := chmodRegularAt(dfd, name, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// afterMkdir lets tests swap a new directory before OpenDirUnder opens it.
var afterMkdir = func(parent int, name string) {}

// chmodRegularAt chmods the regular file name in the directory dfd through an
// O_NOFOLLOW descriptor. O_NONBLOCK keeps a FIFO raced in from blocking the
// open; anything that is not a regular file by then is left alone.
func chmodRegularAt(dfd int, name string, next func(cur uint32, isDir bool) uint32) error {
	fd, err := unix.Openat(dfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOENT) {
		return nil // swapped for a symlink, or gone
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("fstat %s: %w", name, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil
	}
	if err := unix.Fchmod(fd, next(st.Mode&0o7777, false)); err != nil {
		return fmt.Errorf("fchmod %s: %w", name, err)
	}
	return nil
}

// OpenDirUnder opens the directory root, reached from anchor one component
// at a time without following a symlink, and creates the components that are
// missing with mode and owner uid:gid (GH #2303). A symlink or a file on the
// way fails the call, so nothing is created or opened behind a link. anchor
// must be a directory the tenant can't swap for a link, as for ChownTree.
//
// The caller writes through the returned directory (by file descriptor, not
// by path), so swapping a component for a link afterwards changes nothing.
func OpenDirUnder(anchor, root string, mode uint32, uid, gid int) (*os.File, error) {
	anchor, root = filepath.Clean(anchor), filepath.Clean(root)
	rel, err := filepath.Rel(anchor, root)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("%q is not under %q", root, anchor)
	}
	cur, err := unix.Open(anchor, openFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", anchor, err)
	}
	if rel != "." {
		for _, comp := range strings.Split(rel, string(os.PathSeparator)) {
			child, oerr := unix.Openat(cur, comp, openFlags, 0)
			if errors.Is(oerr, unix.ENOENT) {
				created := false
				if merr := unix.Mkdirat(cur, comp, mode); merr == nil {
					created = true
					afterMkdir(cur, comp)
				} else if !errors.Is(merr, unix.EEXIST) {
					unix.Close(cur)
					return nil, fmt.Errorf("create %s under %s: %w", comp, anchor, merr)
				}
				child, oerr = unix.Openat(cur, comp, openFlags, 0)
				if oerr == nil && created {
					if err := CheckCreatedDir(child, mode); err != nil {
						unix.Close(child)
						unix.Close(cur)
						return nil, fmt.Errorf("check %s under %s: %w", comp, anchor, err)
					}
					// The umask narrowed mode; the new folder is the tenant's.
					err := unix.Fchmod(child, mode)
					if err == nil {
						err = unix.Fchown(child, uid, gid)
					}
					if err != nil {
						_ = unix.Unlinkat(cur, comp, unix.AT_REMOVEDIR)
						unix.Close(child)
						unix.Close(cur)
						return nil, fmt.Errorf("owner of %s under %s: %w", comp, anchor, err)
					}
				}
			}
			unix.Close(cur)
			if oerr != nil {
				return nil, fmt.Errorf("open %s under %s: %w", comp, anchor, oerr)
			}
			cur = child
		}
	}
	return os.NewFile(uintptr(cur), root), nil
}

// openUnder opens the directory root, descending from anchor one component
// at a time without following a symlink.
func openUnder(anchor, root string) (int, error) {
	anchor, root = filepath.Clean(anchor), filepath.Clean(root)
	rel, err := filepath.Rel(anchor, root)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return -1, fmt.Errorf("%q is not under %q", root, anchor)
	}
	cur, err := unix.Open(anchor, openFlags, 0)
	if err != nil {
		return -1, fmt.Errorf("open %s: %w", anchor, err)
	}
	if rel == "." {
		return cur, nil
	}
	for _, comp := range strings.Split(rel, string(os.PathSeparator)) {
		child, oerr := unix.Openat(cur, comp, openFlags, 0)
		unix.Close(cur)
		if oerr != nil {
			return -1, fmt.Errorf("open %s under %s: %w", comp, anchor, oerr)
		}
		cur = child
	}
	return cur, nil
}

// beforeDescend, when set, runs between seeing a directory entry and opening
// it. Tests use it to swap the entry, as a racing tenant would.
var beforeDescend func(dfd int, name string)

// walkChown chowns the directory at dfd and, recursively, every entry in it.
func walkChown(dfd, uid, gid int) error {
	if err := unix.Fchown(dfd, uid, gid); err != nil {
		return fmt.Errorf("fchown: %w", err)
	}
	names, err := readEntryNames(dfd)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == "." || name == ".." {
			continue
		}
		var cst unix.Stat_t
		if err := unix.Fstatat(dfd, name, &cst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue // vanished — skip
		}
		if cst.Mode&unix.S_IFMT == unix.S_IFDIR {
			if beforeDescend != nil {
				beforeDescend(dfd, name)
			}
			cfd, oerr := unix.Openat(dfd, name, openFlags, 0)
			if oerr == nil {
				err = walkChown(cfd, uid, gid)
				unix.Close(cfd)
				if err != nil {
					return err
				}
				continue
			}
			// No longer a directory (raced to a symlink or a file): chown
			// the entry itself below, without following it.
		}
		if err := unix.Fchownat(dfd, name, uid, gid, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return fmt.Errorf("fchownat %s: %w", name, err)
		}
	}
	return nil
}

// RemapOwnerTree gives root and every entry under it the owner that remap
// returns for the entry's current uid and gid, AS ROOT over a tree that may
// be tenant-writable. remap returns -1 for a half it leaves alone, and -1 for
// both to skip the entry. A symlink is changed itself, never followed.
//
// root is reached from anchor as for ChownTree, and the walk is by file
// descriptor like walkChown. A failed chown does not stop the walk: the
// entries that were changed are counted, and the failures come back joined
// in one error next to that count.
func RemapOwnerTree(anchor, root string, remap func(uid, gid int) (newUID, newGID int)) (int, error) {
	fd, err := openUnder(anchor, root)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	var changed int
	var errs []error
	err = walkRemap(fd, root, remap, &changed, &errs)
	if err != nil {
		errs = append(errs, err)
	}
	return changed, errors.Join(errs...)
}

func remapEntry(st *unix.Stat_t, name string, remap func(uid, gid int) (int, int), apply func(uid, gid int) error, changed *int, errs *[]error) {
	nu, ng := remap(int(st.Uid), int(st.Gid))
	if nu < 0 && ng < 0 {
		return
	}
	if err := apply(nu, ng); err != nil {
		if !errors.Is(err, unix.ENOENT) {
			*errs = append(*errs, fmt.Errorf("chown %s: %w", name, err))
		}
		return
	}
	*changed++
}

func walkRemap(dfd int, path string, remap func(uid, gid int) (int, int), changed *int, errs *[]error) error {
	var dst unix.Stat_t
	if err := unix.Fstat(dfd, &dst); err != nil {
		return fmt.Errorf("fstat: %w", err)
	}
	remapEntry(&dst, path, remap, func(u, g int) error { return unix.Fchown(dfd, u, g) }, changed, errs)
	names, err := readEntryNames(dfd)
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == "." || name == ".." {
			continue
		}
		var cst unix.Stat_t
		if err := unix.Fstatat(dfd, name, &cst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue // vanished — skip
		}
		if cst.Mode&unix.S_IFMT == unix.S_IFDIR {
			if beforeDescend != nil {
				beforeDescend(dfd, name)
			}
			if cfd, oerr := unix.Openat(dfd, name, openFlags, 0); oerr == nil {
				err = walkRemap(cfd, filepath.Join(path, name), remap, changed, errs)
				unix.Close(cfd)
				if err != nil {
					return err
				}
				continue
			}
			// raced to a link or a file: change the entry itself below.
			if err := unix.Fstatat(dfd, name, &cst, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				continue
			}
		}
		remapEntry(&cst, filepath.Join(path, name), remap, func(u, g int) error {
			return unix.Fchownat(dfd, name, u, g, unix.AT_SYMLINK_NOFOLLOW)
		}, changed, errs)
	}
	return nil
}
