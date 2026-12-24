package commands

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// backupHomeRoot is the directory that holds account homes. A var so tests can
// stand a temp dir in.
var backupHomeRoot = "/home"

const (
	maxHomePicks       = 100
	maxHomePickBytes   = 4096
	maxHomePickPart    = 255
	maxBackupIgnoreLen = 256 * 1024
)

// parseHomePicks validates folder picks and returns each as its components
// under the home. whole is true when a pick names the home itself. This check
// is the authoritative one; the panel-api check is a second line.
func parseHomePicks(homePath string, folders []string) (picks [][]string, whole bool, err error) {
	if len(folders) > maxHomePicks {
		return nil, false, fmt.Errorf("at most %d folders", maxHomePicks)
	}
	for _, f := range folders {
		if f == "" || len(f) > maxHomePickBytes {
			return nil, false, fmt.Errorf("folder %q is empty or too long", truncForErr(f))
		}
		for _, r := range f {
			if r < 0x20 || r == 0x7f {
				return nil, false, fmt.Errorf("folder %q has a control character", truncForErr(f))
			}
		}
		for _, part := range strings.Split(f, "/") {
			if part == ".." {
				return nil, false, fmt.Errorf("folder %q has a '..' component", truncForErr(f))
			}
		}
		rel := f
		if filepath.IsAbs(f) {
			c := filepath.Clean(f)
			switch {
			case c == homePath:
				rel = "."
			case strings.HasPrefix(c, homePath+"/"):
				rel = strings.TrimPrefix(c, homePath+"/")
			default:
				return nil, false, fmt.Errorf("folder %q is outside the account home", truncForErr(f))
			}
		}
		rel = filepath.Clean(rel)
		if rel == "." {
			whole = true
			continue
		}
		parts := strings.Split(rel, "/")
		for _, p := range parts {
			if len(p) > maxHomePickPart {
				return nil, false, fmt.Errorf("folder %q has a component over %d bytes", truncForErr(f), maxHomePickPart)
			}
			// restic trims each exclude-file line, and a component ends a line.
			if r := []rune(p); unicode.IsSpace(r[len(r)-1]) {
				return nil, false, fmt.Errorf("folder %q has a component that ends in whitespace", truncForErr(f))
			}
		}
		picks = append(picks, parts)
	}
	return picks, whole, nil
}

func truncForErr(s string) string {
	if len(s) > 64 {
		return s[:64] + "..."
	}
	return s
}

// existingHomePicks keeps the picks that exist, walking each one with Lstat so
// a symlink is never followed. This is a courtesy (missing folders are skipped
// rather than failing the backup), not the boundary: the boundary is that the
// only restic target is the home and the picks are exclude patterns.
func existingHomePicks(homePath string, picks [][]string) [][]string {
	var out [][]string
next:
	for _, parts := range picks {
		cur := homePath
		for i, p := range parts {
			cur = filepath.Join(cur, p)
			fi, err := os.Lstat(cur)
			if err != nil || (i < len(parts)-1 && !fi.IsDir()) {
				continue next
			}
		}
		out = append(out, parts)
	}
	return out
}

type pickNode struct {
	whole bool
	kids  map[string]*pickNode
}

// homePickPatterns turns picks into exclude-file lines that keep only the
// picked paths. Picks are merged into one tree first: a second "<dir>/*" per
// pick would exclude the earlier picks again, because the last match wins.
func homePickPatterns(homePath string, picks [][]string) []string {
	root := &pickNode{kids: map[string]*pickNode{}}
	for _, parts := range picks {
		cur := root
		for i, p := range parts {
			kid := cur.kids[p]
			if kid != nil && kid.whole {
				break
			}
			if i == len(parts)-1 {
				cur.kids[p] = &pickNode{whole: true}
				break
			}
			if kid == nil {
				kid = &pickNode{kids: map[string]*pickNode{}}
				cur.kids[p] = kid
			}
			cur = kid
		}
	}
	var lines []string
	var emit func(dir string, n *pickNode)
	emit = func(dir string, n *pickNode) {
		names := make([]string, 0, len(n.kids))
		for k := range n.kids {
			names = append(names, k)
		}
		sort.Strings(names)
		lines = append(lines, dir+"/*")
		for _, k := range names {
			lines = append(lines, "!"+dir+"/"+excludeEscape(k))
		}
		for _, k := range names {
			if !n.kids[k].whole {
				emit(dir+"/"+excludeEscape(k), n.kids[k])
			}
		}
	}
	emit(excludeEscapeDir(homePath), root)
	return lines
}

// excludeEscape makes a path component literal in a restic exclude pattern:
// backslash before the glob characters, then $ doubled because restic expands
// environment variables in every exclude-file line and its environment holds
// the repository credentials.
func excludeEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '*', '?', '[', ']':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '$':
			b.WriteString("$$")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func excludeEscapeDir(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = excludeEscape(s)
	}
	return strings.Join(parts, "/")
}

// writeRootTemp writes content to a new root-only temp file and returns its path.
func writeRootTemp(pattern string, content []byte) (string, error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// copyHomeBackupIgnore reads <home>/.backupignore without following links and
// writes a root-owned copy with every $ doubled. The tenant owns the original,
// so restic must never be handed its path. Absent or unusable => ("", false).
func copyHomeBackupIgnore(homePath string) (string, bool) {
	dfd, err := unix.Open(filepath.Clean(homePath), unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	defer unix.Close(dfd)
	fd, err := unix.Openat(dfd, BackupIgnoreFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	f := os.NewFile(uintptr(fd), BackupIgnoreFile)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size > maxBackupIgnoreLen {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBackupIgnoreLen+1))
	if err != nil || len(data) > maxBackupIgnoreLen {
		return "", false
	}
	// restic decodes an exclude file (UTF-16 by BOM, UTF-8 BOM stripped) before
	// it expands variables, so doubling $ bytewise is only right for plain
	// UTF-8. Anything else is skipped.
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if bytes.HasPrefix(data, []byte{0xFF, 0xFE}) || bytes.HasPrefix(data, []byte{0xFE, 0xFF}) ||
		bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", false
	}
	p, err := writeRootTemp("jabali-backupignore-*", bytes.ReplaceAll(data, []byte("$"), []byte("$$")))
	if err != nil {
		return "", false
	}
	return p, true
}

// buildHomeBackupOpts returns the restic options for one home backup and a
// cleanup that removes the temp exclude files. The only target is the home;
// folder picks become exclude patterns, read first so the global list and the
// tenant's list still win over them.
func buildHomeBackupOpts(homePath string, folders []string, globalExclude string, tags []backup.Tag) (backup.BackupOpts, func(), error) {
	var files []string
	cleanup := func() {
		for _, f := range files {
			os.Remove(f)
		}
	}
	opts := backup.BackupOpts{Paths: []string{homePath}, Tags: tags}
	if len(folders) > 0 {
		picks, whole, err := parseHomePicks(homePath, folders)
		if err != nil {
			return opts, cleanup, bkInvalidArg(err.Error())
		}
		if !whole {
			if picks = existingHomePicks(homePath, picks); len(picks) == 0 {
				return opts, cleanup, bkInvalidArg("no valid folders to back up")
			}
			pf, err := writeRootTemp("jabali-picks-*", []byte(strings.Join(homePickPatterns(homePath, picks), "\n")+"\n"))
			if err != nil {
				return opts, cleanup, bkInternal("write folder patterns", err)
			}
			files = append(files, pf)
			opts.ExcludeFile = pf
		}
	}
	add := func(p string) {
		if opts.ExcludeFile == "" {
			opts.ExcludeFile = p
		} else {
			opts.ExtraExcludeFiles = append(opts.ExtraExcludeFiles, p)
		}
	}
	if globalExclude != "" {
		if _, err := os.Stat(globalExclude); err == nil {
			add(globalExclude)
		}
	}
	// GH #454: the tenant's own ~/.backupignore layers on top of the global list.
	if p, ok := copyHomeBackupIgnore(homePath); ok {
		files = append(files, p)
		add(p)
	}
	return opts, cleanup, nil
}
