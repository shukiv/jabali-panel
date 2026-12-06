package commands

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// nodeRuntimeMaxBytes caps what a release tarball unpacks to (about
	// 190 MB today).
	nodeRuntimeMaxBytes = int64(1) << 30
	// nodeRuntimeMaxEntries caps its entries (about 6,000 today).
	nodeRuntimeMaxEntries = 50_000
)

// extractNodeRuntime unpacks a Node.js release tarball (gzip) into destRoot,
// an empty directory, dropping the release's top directory (topDir, e.g.
// node-v24.23.0-linux-x64). It is stricter than the backup extractor
// (extractTarStream), whose callers it leaves alone, because the tree runs
// every app on that major:
//   - every entry must sit under topDir; none may be absolute or hold "..";
//   - only directories, regular files and symlinks (no hardlinks, devices
//     or fifos), and a symlink must be relative and stay inside the tree;
//   - nothing is chowned to the archive's owner: the files belong to whoever
//     extracts them (the agent, root);
//   - directories end 0755, and a file keeps its own mode without setuid,
//     setgid, sticky or group/other write;
//   - files are created O_EXCL|O_NOFOLLOW, under directories made one
//     component at a time without following a symlink.
func extractNodeRuntime(src, destRoot, topDir string) error {
	if !filepath.IsAbs(destRoot) || destRoot != filepath.Clean(destRoot) {
		return fmt.Errorf("destRoot must be an absolute clean path")
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("not a gzip archive: %w", err)
	}
	defer gz.Close()
	if err := extractNodeRuntimeTar(gz, destRoot, topDir); err != nil {
		return err
	}
	// Each link passed a lexical check on its own, but links can chain (a
	// link through another link). Resolve every one for real and require it
	// to land inside the tree.
	root, err := filepath.EvalSymlinks(destRoot)
	if err != nil {
		return err
	}
	return filepath.WalkDir(destRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.Chmod(path, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			target, err := filepath.EvalSymlinks(path)
			if err != nil {
				return fmt.Errorf("symlink %s does not resolve: %w", path, err)
			}
			if rel, err := filepath.Rel(root, target); err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
				return fmt.Errorf("symlink %s leaves the tree", path)
			}
		}
		return nil
	})
}

func extractNodeRuntimeTar(r io.Reader, destRoot, topDir string) error {
	tr := tar.NewReader(r)
	var written int64
	for entries := 1; ; entries++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		if entries > nodeRuntimeMaxEntries {
			return fmt.Errorf("archive has more than %d entries", nodeRuntimeMaxEntries)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		rel, err := safeRelPath(hdr.Name)
		if err != nil {
			return fmt.Errorf("unsafe entry %q: %w", hdr.Name, err)
		}
		if rel == topDir && hdr.Typeflag == tar.TypeDir {
			continue
		}
		rest, ok := strings.CutPrefix(rel, topDir+"/")
		if !ok || rest == "" {
			return fmt.Errorf("entry %q is outside %s/", hdr.Name, topDir)
		}
		rel = rest
		dest := filepath.Join(destRoot, rel)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := safeMkdirAll(destRoot, rel, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := safeMkdirAll(destRoot, filepath.Dir(rel), 0o755); err != nil {
				return err
			}
			// Perm() has no setuid/setgid/sticky bits; group/other write
			// goes too.
			mode := hdr.FileInfo().Mode().Perm() &^ 0o022
			n, err := writeRegularNoFollow(dest, tr, mode, nodeRuntimeMaxBytes-written)
			written += n
			if err != nil {
				return fmt.Errorf("write %q: %w", rel, err)
			}
			// The file was just created O_EXCL|O_NOFOLLOW under directories
			// that hold no symlink, so this chmod reaches it. It sets the
			// mode whatever the process umask is.
			if err := os.Chmod(dest, mode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := nodeRuntimeLinkInTree(rel, hdr.Linkname); err != nil {
				return fmt.Errorf("symlink %q: %w", rel, err)
			}
			if err := safeMkdirAll(destRoot, filepath.Dir(rel), 0o755); err != nil {
				return err
			}
			if err := safeSymlink(destRoot, rel, hdr.Linkname); err != nil {
				return fmt.Errorf("symlink %q: %w", rel, err)
			}
		default:
			return fmt.Errorf("refusing entry %q of type %q", hdr.Name, string(hdr.Typeflag))
		}
	}
}

// nodeRuntimeLinkInTree accepts a symlink target only if it is relative and
// resolves, lexically from the link's own directory, inside the tree.
func nodeRuntimeLinkInTree(rel, target string) error {
	if target == "" || filepath.IsAbs(target) {
		return fmt.Errorf("target %q is not a relative path", target)
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(rel), target))
	if resolved == ".." || strings.HasPrefix(resolved, "../") || resolved == "." {
		return fmt.Errorf("target %q leaves the tree", target)
	}
	return nil
}
