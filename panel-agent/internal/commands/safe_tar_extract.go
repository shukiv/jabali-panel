package commands

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// safe_tar_extract.go — GH #1408. Extract an UNTRUSTED, zstd-compressed tar
// (a re-uploaded account backup) into a root-owned staging dir.
//
// Unlike the restic restore path, whose input is a snapshot WE created, this tar
// is attacker-controllable: a tampered archive is extracted as root and its
// contents are later rsync'd into /home and loaded into databases. So the
// extractor is an allowlist, not a denylist:
//
//   - regular files, directories, and symlinks (preserved verbatim — a real home
//     legitimately carries absolute + out-of-tree symlinks, and the trusted
//     restic restore keeps them too).
//   - REJECT absolute entry PATHS and any ".." component (per-component, post-Clean).
//   - REJECT hardlinks (TypeLink) — a hardlink to /etc/shadow followed by an
//     entry that "overwrites" it is the classic root-extraction escape; our own
//     materialized backups never contain them.
//   - REJECT device / fifo / char / block special files.
//   - never write THROUGH a symlinked parent: every path component is created as
//     a real directory (refuse a pre-existing symlink component) and every file
//     is opened O_EXCL|O_NOFOLLOW. This — not the symlink target — is the real
//     boundary: an inert symlink is never followed during extraction, so where
//     it points can't redirect a root-side write.
//   - bounded: a max total-bytes budget (decompression bomb) and a max entry
//     count, both abort the extraction.
//
// zstd reads the archive from stdin; paths are never passed to the command.

const (
	// safeTarMaxBytes caps the total uncompressed bytes written — a
	// decompression-bomb guard. 200 GiB is generous for a full account
	// (a per-user backup this large is already an outlier) while still
	// bounding a malicious 100:1 zstd bomb.
	safeTarMaxBytes = int64(200) << 30
	// safeTarMaxEntries caps the number of members so a tar of millions of
	// empty files can't exhaust inodes / spin forever.
	safeTarMaxEntries = 2_000_000
)

// safeExtractZstdTar decompresses the zstd tar at srcPath and extracts it into
// destRoot (which must already exist). Returns the number of bytes written.
// destRoot must be an absolute, cleaned path with no symlink components — the
// caller owns creating it fresh.
func safeExtractZstdTar(ctx context.Context, srcPath, destRoot string) (int64, error) {
	return safeExtractZstdTarProgress(ctx, srcPath, destRoot, nil)
}

// safeExtractZstdTarProgress is safeExtractZstdTar that reports to onRead
// (when not nil) every chunk of srcPath the decompressor reads, so a caller
// can show how much of the archive is unpacked (GH #1993).
func safeExtractZstdTarProgress(ctx context.Context, srcPath, destRoot string, onRead func(int64)) (int64, error) {
	f, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()
	return safeExtractZstdTarFrom(ctx, f, destRoot, onRead)
}

func safeExtractZstdTarFrom(ctx context.Context, src io.Reader, destRoot string, onRead func(int64)) (int64, error) {
	if !filepath.IsAbs(destRoot) || destRoot != filepath.Clean(destRoot) {
		return 0, fmt.Errorf("destRoot must be an absolute clean path")
	}
	zstd := execCommandContext(ctx, "zstd", "-dc")
	if onRead != nil {
		// The reader wrapper reports bytes consumed by zstd.
		src = &countingReader{r: src, onRead: onRead}
	}
	zstd.Stdin = src
	stdout, err := zstd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("zstd pipe: %w", err)
	}
	zstd.Stderr = io.Discard
	if err := zstd.Start(); err != nil {
		return 0, fmt.Errorf("zstd start: %w", err)
	}
	// Always drain/kill the decompressor so a rejected archive can't leave a
	// blocked child holding the pipe.
	defer func() {
		_ = stdout.Close()
		_ = zstd.Wait()
	}()

	written, err := extractTarStream(stdout, destRoot)
	if err != nil {
		return written, err
	}
	// The archive body was accepted; make sure the decompressor itself didn't
	// fail (truncated/corrupt zstd frame the tar reader didn't notice).
	if werr := zstd.Wait(); werr != nil {
		return written, fmt.Errorf("zstd decode failed (corrupt or not a zstd archive): %w", werr)
	}
	return written, nil
}

// extractTarStream reads a plain (already-decompressed) tar from r into destRoot
// with the allowlist + budget above. Split from the zstd wrapper so tests can
// drive it with a tar built in-memory.
func extractTarStream(r io.Reader, destRoot string) (int64, error) {
	tr := tar.NewReader(r)
	var written int64
	entries := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return written, fmt.Errorf("read tar entry: %w", err)
		}
		entries++
		if entries > safeTarMaxEntries {
			return written, fmt.Errorf("archive has too many entries (> %d)", safeTarMaxEntries)
		}

		rel, rerr := safeRelPath(hdr.Name)
		if rerr != nil {
			return written, fmt.Errorf("unsafe entry %q: %w", hdr.Name, rerr)
		}
		if rel == "" {
			continue // "." / root entry — nothing to create
		}
		dest := filepath.Join(destRoot, rel)

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := safeMkdirAll(destRoot, rel, 0o750); err != nil {
				return written, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := safeMkdirAll(destRoot, filepath.Dir(rel), 0o750); err != nil {
				return written, err
			}
			n, werr := writeRegularNoFollow(dest, tr, hdr.FileInfo().Mode().Perm(), safeTarMaxBytes-written)
			written += n
			if werr != nil {
				return written, fmt.Errorf("write %q: %w", rel, werr)
			}
		case tar.TypeSymlink:
			if err := safeMkdirAll(destRoot, filepath.Dir(rel), 0o750); err != nil {
				return written, err
			}
			if err := safeSymlink(destRoot, rel, hdr.Linkname); err != nil {
				return written, fmt.Errorf("symlink %q: %w", rel, err)
			}
		case tar.TypeLink:
			return written, fmt.Errorf("refusing hardlink entry %q (target %q)", hdr.Name, hdr.Linkname)
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			return written, fmt.Errorf("refusing special (device/fifo) entry %q", hdr.Name)
		default:
			// TypeXGlobalHeader / pax extensions / unknown → skip silently.
			continue
		}
	}
	return written, nil
}

// safeExtractPlainTar extracts an UNTRUSTED plain (uncompressed) tar with the
// same allowlist as safeExtractZstdTar. Used for the full-server container,
// whose members are already-zstd inner archives (GH #1408) — the outer tar adds
// no compression, so it's read directly.
func safeExtractPlainTar(srcPath, destRoot string) (int64, error) {
	if !filepath.IsAbs(destRoot) || destRoot != filepath.Clean(destRoot) {
		return 0, fmt.Errorf("destRoot must be an absolute clean path")
	}
	f, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return safeExtractPlainTarFrom(f, destRoot)
}

// safeExtractPlainTarFrom extracts an untrusted plain tar from an already-open
// reader. extractTarStream only joins validated relative member paths to
// destRoot; it does not resolve destRoot through the filesystem.
func safeExtractPlainTarFrom(r io.Reader, destRoot string) (int64, error) {
	if !filepath.IsAbs(destRoot) || destRoot != filepath.Clean(destRoot) {
		return 0, fmt.Errorf("destRoot must be an absolute clean path")
	}
	return extractTarStream(r, destRoot)
}

// readFileFromPlainTar returns the bytes of a named member (e.g. "manifest.json")
// from a plain tar, read-only, or an error if it's absent. Bounded to 8 MiB.
func readFileFromPlainTar(srcPath, name string) ([]byte, error) {
	f, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readFileFromPlainTarReader(f, name)
}

func readFileFromPlainTarReader(r io.ReadSeeker, name string) ([]byte, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek container: %w", err)
	}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar: %w", err)
		}
		rel, rerr := safeRelPath(hdr.Name)
		if rerr != nil || rel == "" {
			continue
		}
		if rel == name && hdr.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(tr, 8<<20))
		}
	}
	return nil, fmt.Errorf("%s not found in container", name)
}

// readBundleFromZstdTar streams the zstd tar read-only (writes NOTHING) and
// returns the account manifest (<job-id>/manifest/manifest.json) and its
// metadata bundle (<job-id>/meta/metadata.json), nil when the archive has
// none. Used by the inspect step to show what a backup holds before the
// destructive apply, and by the restore preflight (GH #1993). Archive members
// come in no set order, so it reads until it has both or the archive ends.
func readBundleFromZstdTar(ctx context.Context, srcPath string) (manifest, metadata []byte, err error) {
	f, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	return readBundleFromZstdReader(ctx, f)
}

func readBundleFromZstdReader(ctx context.Context, r io.Reader) (manifest, metadata []byte, err error) {
	zstd := execCommandContext(ctx, "zstd", "-dc")
	zstd.Stdin = r
	stdout, err := zstd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	zstd.Stderr = io.Discard
	if err := zstd.Start(); err != nil {
		return nil, nil, err
	}
	defer func() {
		_ = stdout.Close()
		_ = zstd.Wait()
	}()

	tr := tar.NewReader(stdout)
	entries := 0
	// A restore reads both files under the archive's one top-level directory;
	// so does this.
	top := ""
	for manifest == nil || metadata == nil {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read tar: %w", err)
		}
		entries++
		if entries > safeTarMaxEntries {
			break
		}
		rel, rerr := safeRelPath(hdr.Name)
		if rerr != nil || rel == "" || hdr.Typeflag != tar.TypeReg {
			continue
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) != 3 || (top != "" && parts[0] != top) {
			continue
		}
		switch {
		case manifest == nil && parts[1] == "manifest" && parts[2] == "manifest.json":
			if manifest, err = io.ReadAll(io.LimitReader(tr, 8<<20)); err != nil {
				return nil, nil, fmt.Errorf("read manifest: %w", err)
			}
			top = parts[0]
		case metadata == nil && parts[1] == "meta" && parts[2] == "metadata.json":
			if metadata, err = io.ReadAll(io.LimitReader(tr, 64<<20)); err != nil {
				return nil, nil, fmt.Errorf("read metadata: %w", err)
			}
			top = parts[0]
		}
	}
	if manifest == nil {
		return nil, nil, fmt.Errorf("no manifest/manifest.json in archive")
	}
	return manifest, metadata, nil
}

// safeRelPath normalizes a tar member name to a relative path under the root, or
// errors if it is absolute or escapes via "..". Returns "" for the root itself.
func safeRelPath(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	// Reject a Windows-style or POSIX absolute path outright.
	if filepath.IsAbs(name) || strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) {
		return "", fmt.Errorf("absolute path")
	}
	clean := filepath.Clean("/" + name) // anchor, then strip — collapses any "..".
	rel := strings.TrimPrefix(clean, "/")
	if rel == "" || rel == "." {
		return "", nil
	}
	// After anchoring at "/", a Clean result can never contain "..", but check
	// the raw components too so a "foo/../../bar" that Clean would collapse to an
	// in-root path is still rejected as suspicious input.
	for _, comp := range strings.Split(filepath.ToSlash(name), "/") {
		if comp == ".." {
			return "", fmt.Errorf("contains a .. component")
		}
	}
	return rel, nil
}

// safeMkdirAll creates rel (a cleaned, escape-checked relative path) under root,
// component by component, refusing to traverse an existing symlink — so an
// earlier in-tree symlink entry can't redirect a later mkdir out of the tree.
func safeMkdirAll(root, rel string, perm os.FileMode) error {
	if rel == "" || rel == "." {
		return nil
	}
	cur := root
	for _, comp := range strings.Split(rel, string(filepath.Separator)) {
		if comp == "" {
			continue
		}
		cur = filepath.Join(cur, comp)
		fi, err := os.Lstat(cur)
		if err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing to descend through symlink component %q", cur)
			}
			if !fi.IsDir() {
				return fmt.Errorf("path component %q exists and is not a directory", cur)
			}
			continue
		}
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.Mkdir(cur, perm); err != nil {
			return err
		}
	}
	return nil
}

// writeRegularNoFollow writes a regular file, refusing to follow a symlink at the
// leaf (O_EXCL|O_NOFOLLOW), and copies at most `budget` bytes before aborting as
// a decompression-bomb guard.
func writeRegularNoFollow(dest string, src io.Reader, perm os.FileMode, budget int64) (int64, error) {
	if budget <= 0 {
		return 0, fmt.Errorf("total extraction budget (%d bytes) exceeded", safeTarMaxBytes)
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, perm&0o777)
	if err != nil {
		return 0, err
	}
	// +1 so a file exactly at the remaining budget still copies, and a file that
	// would push us over trips the guard instead of silently truncating.
	n, cerr := io.CopyN(f, src, budget+1)
	closeErr := f.Close()
	if cerr != nil && cerr != io.EOF {
		return n, cerr
	}
	if n > budget {
		return n, fmt.Errorf("total extraction budget (%d bytes) exceeded", safeTarMaxBytes)
	}
	if closeErr != nil {
		return n, closeErr
	}
	return n, nil
}

// safeSymlink creates the symlink at rel pointing to linkname, VERBATIM — a real
// home legitimately carries absolute (e.g. ~/.jabali/bin/php8.5 -> /usr/bin/
// php8.5) and out-of-tree symlinks, and the trusted restic restore preserves
// them the same way. The link target is never a write vector here: extraction
// never follows a symlink, safeMkdirAll refuses to descend through a symlink
// parent, and files open O_NOFOLLOW — so a symlink can't redirect any root-side
// write no matter where it points. The parent chain was already created as real
// directories by the caller's safeMkdirAll before this runs.
func safeSymlink(root, rel, linkname string) error {
	if linkname == "" {
		return fmt.Errorf("empty symlink target")
	}
	dest := filepath.Join(root, rel)
	// No-clobber: refuse to replace an existing leaf.
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("target already exists")
	}
	return os.Symlink(linkname, dest)
}
