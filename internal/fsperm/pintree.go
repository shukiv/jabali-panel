package fsperm

import (
	"context"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// pinTreeMaxDepth bounds the number of directories traversed below root.
var pinTreeMaxDepth = 4096

// PinnedEntry is a directory or regular file under the walked root, held by an
// O_PATH|O_NOFOLLOW descriptor.
type PinnedEntry struct {
	File *os.File
	Dir  bool
}

// PinTree walks the tree under root by descriptor and calls visit with batches
// of at most batchSize entries. root itself is the first entry.
func PinTree(ctx context.Context, root *os.File, keep func(uid uint32) bool, batchSize int, visit func([]PinnedEntry) error) error {
	if ctx == nil {
		return errors.New("nil context")
	}
	if root == nil {
		return errors.New("nil root descriptor")
	}
	if keep == nil || visit == nil || batchSize <= 0 {
		return errors.New("keep, visit, and positive batch size are required")
	}
	var rootStat unix.Stat_t
	if err := unix.Fstat(int(root.Fd()), &rootStat); err != nil {
		return fmt.Errorf("stat root: %w", err)
	}
	if rootStat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New("root descriptor is not a directory")
	}
	state := pinTreeState{ctx: ctx, dev: rootStat.Dev, keep: keep, batchSize: batchSize, visit: visit}
	defer state.closeBatch()
	if keep(rootStat.Uid) {
		rootEntry := state.pinExisting(root, true, rootStat)
		if rootEntry == nil {
			return errors.New("pin root descriptor")
		}
		state.batch = append(state.batch, *rootEntry)
		if len(state.batch) == batchSize {
			if err := state.flush(); err != nil {
				return err
			}
		}
	}
	if err := state.walk(root, 0); err != nil {
		return err
	}
	return state.flush()
}

type pinTreeState struct {
	ctx       context.Context
	dev       uint64
	keep      func(uint32) bool
	batchSize int
	visit     func([]PinnedEntry) error
	batch     []PinnedEntry
}

func (s *pinTreeState) pinExisting(src *os.File, dir bool, st unix.Stat_t) *PinnedEntry {
	fd, err := unix.Openat(int(src.Fd()), ".", unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	var pinned unix.Stat_t
	if err := unix.Fstat(fd, &pinned); err != nil || pinned.Dev != st.Dev || pinned.Ino != st.Ino {
		_ = unix.Close(fd)
		return nil
	}
	return &PinnedEntry{File: os.NewFile(uintptr(fd), "pinned"), Dir: dir}
}

func (s *pinTreeState) walk(dir *os.File, depth int) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if depth > pinTreeMaxDepth {
		return fmt.Errorf("directory depth exceeds %d", pinTreeMaxDepth)
	}
	names, err := readEntryNames(int(dir.Fd()))
	if err != nil {
		return fmt.Errorf("read directory: %w", err)
	}
	for _, name := range names {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		if name == "." || name == ".." {
			continue
		}
		fd, err := unix.Openat(int(dir.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ESTALE) {
				continue
			}
			return fmt.Errorf("pin entry %q: %w", name, err)
		}
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			_ = unix.Close(fd)
			if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ESTALE) {
				continue
			}
			return fmt.Errorf("stat pinned entry %q: %w", name, err)
		}
		kind := st.Mode & unix.S_IFMT
		if kind != unix.S_IFDIR && kind != unix.S_IFREG {
			_ = unix.Close(fd)
			continue
		}
		var child *os.File
		if kind == unix.S_IFDIR && st.Dev == s.dev {
			if depth >= pinTreeMaxDepth {
				_ = unix.Close(fd)
				return fmt.Errorf("directory depth exceeds %d", pinTreeMaxDepth)
			}
			readFD, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				_ = unix.Close(fd)
				if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ESTALE) {
					continue
				}
				return fmt.Errorf("open directory %q: %w", name, err)
			}
			var readStat unix.Stat_t
			if err := unix.Fstat(readFD, &readStat); err != nil || readStat.Dev != st.Dev || readStat.Ino != st.Ino {
				_ = unix.Close(readFD)
				_ = unix.Close(fd)
				continue
			}
			child = os.NewFile(uintptr(readFD), name)
		}
		entry := PinnedEntry{File: os.NewFile(uintptr(fd), name), Dir: kind == unix.S_IFDIR}
		if st.Dev == s.dev && s.keep(st.Uid) {
			s.batch = append(s.batch, entry)
			if len(s.batch) == s.batchSize {
				if err := s.flush(); err != nil {
					if child != nil {
						_ = child.Close()
					}
					return err
				}
			}
		} else {
			_ = entry.File.Close()
		}
		if child != nil {
			err = s.walk(child, depth+1)
			_ = child.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *pinTreeState) flush() error {
	if len(s.batch) == 0 {
		return nil
	}
	if err := s.ctx.Err(); err != nil {
		s.closeBatch()
		return err
	}
	batch := s.batch
	s.batch = nil
	err := s.visit(batch)
	for i := range batch {
		_ = batch[i].File.Close()
	}
	if err != nil {
		return err
	}
	return s.ctx.Err()
}

func (s *pinTreeState) closeBatch() {
	for i := range s.batch {
		_ = s.batch[i].File.Close()
	}
	s.batch = nil
}
