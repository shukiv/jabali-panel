package commands

import (
	"context"
	"crypto/md5" // #nosec G501 -- WordPress.org publishes core checksums as md5
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const (
	wpRepairMaxFiles         = 2000
	wpRepairMaxFileBytes     = 4 << 20
	wpRepairMaxTotalBytes    = 5 << 20
	wpRepairMaxOriginalBytes = 8 << 20
)

var (
	wpRepairQuarantineRoot           = "/var/lib/jabali/wp-repair"
	wpRepairMaxQuarantineBytes int64 = 256 << 20
	wpRepairIDRe                     = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	wpRepairLookupUser               = user.Lookup
	wpRepairChown                    = os.Chown
	wpRepairFchown                   = func(f *os.File, uid, gid int) error { return f.Chown(uid, gid) }
	wpRepairQuarantineMu       sync.Mutex
)

type wpRepairManifest struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
	UID  uint32 `json:"uid"`
	GID  uint32 `json:"gid"`
	MD5  string `json:"md5"`
	Size int64  `json:"size"`
	Time string `json:"time"`
}

func wpRepairAllowed(p string, fallback bool) bool {
	if !wpSafeRel(p) || path.Clean(p) != p || strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	if p == "wp-config.php" || (fallback && p == "wp-includes/version.php") {
		return false
	}
	parts := strings.Split(p, "/")
	return (len(parts) > 1 && (parts[0] == "wp-admin" || parts[0] == "wp-includes")) ||
		(len(parts) == 1 && (strings.HasSuffix(p, ".php") || strings.HasSuffix(p, ".txt") || strings.HasSuffix(p, ".html")))
}

func wpRepairPrune(userRoot string, now time.Time) {
	entries, err := os.ReadDir(userRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !wpRepairIDRe.MatchString(e.Name()) {
			continue
		}
		p := filepath.Join(userRoot, e.Name())
		st, err := os.Lstat(p)
		if err == nil && st.IsDir() && st.ModTime().Before(now.Add(-30*24*time.Hour)) {
			_ = os.RemoveAll(p)
		}
	}
}

func wpRepairPruneExisting(root, osUser string) {
	rootInfo, err := os.Lstat(root)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return
	}
	userRoot := filepath.Join(root, osUser)
	userInfo, err := os.Lstat(userRoot)
	if err != nil || !userInfo.IsDir() || userInfo.Mode()&os.ModeSymlink != 0 {
		return
	}
	wpRepairPrune(userRoot, time.Now().UTC())
}

// wpRepairEnsureRoot creates root-only quarantine directories and rejects every
// symlink in the configured root and user/repair path.
func wpRepairEnsureRoot(root, osUser, repairID string) (string, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	cur := string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(root, string(filepath.Separator)), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if err != nil {
			return "", err
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("quarantine path is not a directory")
		}
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return "", err
	}
	if err := wpRepairChown(root, 0, 0); err != nil {
		return "", err
	}
	userRoot := filepath.Join(root, osUser)
	if err := os.MkdirAll(userRoot, 0o700); err != nil {
		return "", err
	}
	for _, p := range []string{userRoot} {
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("unsafe quarantine directory")
		}
		if err := os.Chmod(p, 0o700); err != nil {
			return "", err
		}
		if err := wpRepairChown(p, 0, 0); err != nil {
			return "", err
		}
	}
	wpRepairPrune(userRoot, time.Now().UTC())
	base := filepath.Join(userRoot, repairID)
	for _, p := range []string{base, filepath.Join(base, "files")} {
		if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		st, err := os.Lstat(p)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("unsafe quarantine directory")
		}
		if err := os.Chmod(p, 0o700); err != nil {
			return "", err
		}
		if err := wpRepairChown(p, 0, 0); err != nil {
			return "", err
		}
	}
	return base, nil
}

// wpRepairQuarantineUsage counts the stored originals under files/.
func wpRepairQuarantineUsage(root, osUser, repairID string) (int64, error) {
	userRoot := filepath.Join(root, osUser)
	base := filepath.Join(userRoot, repairID)
	files := filepath.Join(base, "files")
	for _, dir := range []string{root, userRoot, base, files} {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		if err != nil {
			return 0, fmt.Errorf("check quarantine directory: %w", err)
		}
		if !info.IsDir() {
			return 0, fmt.Errorf("unsafe quarantine directory")
		}
	}
	var used int64
	err := filepath.WalkDir(files, func(_ string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		used += info.Size()
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("count quarantined originals: %w", err)
	}
	return used, nil
}

// repairHandler validates the complete envelope before any writes, then treats
// each file independently so one refusal cannot hide later results.
func wpIntegrityRepairHandler(_ context.Context, raw json.RawMessage) (any, error) {
	var p agentwire.WPIntegrityRepairParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	root, scope, err := wpIntegrityTarget(p.InstallPath, p.OSUser)
	if err != nil {
		return nil, err
	}
	if !wpRepairIDRe.MatchString(p.RepairID) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "repair_id must be a ULID"}
	}
	if len(p.Files) > wpRepairMaxFiles {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "too many repair files"}
	}
	total := 0
	for _, f := range p.Files {
		total += len(f.Content)
	}
	if total > wpRepairMaxTotalBytes {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "repair content exceeds 5 MiB"}
	}
	versionBytes, err := scope.OpenInScope(filepath.Join(root, "wp-includes", "version.php"), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "wp-includes/version.php can't be read"}
	}
	versionInfo, statErr := versionBytes.Stat()
	if statErr != nil || !versionInfo.Mode().IsRegular() {
		_ = versionBytes.Close()
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "wp-includes/version.php can't be read"}
	}
	b, readErr := io.ReadAll(io.LimitReader(versionBytes, tenantReadMax+1))
	closeErr := versionBytes.Close()
	if readErr != nil || closeErr != nil || len(b) > tenantReadMax {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "wp-includes/version.php can't be read"}
	}
	vm, lm := wpVersionRe.FindSubmatch(b), wpLocalPackageRe.FindSubmatch(b)
	version, locale := "", ""
	if vm != nil {
		version = string(vm[1])
	}
	if lm != nil {
		locale = string(lm[1])
	}
	if vm == nil || version != p.Version || locale != p.Locale {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "WordPress version or locale changed since check"}
	}
	u, err := wpRepairLookupUser(p.OSUser)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "os_user account cannot be looked up"}
	}
	uid, e1 := strconv.Atoi(u.Uid)
	gid, e2 := strconv.Atoi(u.Gid)
	if e1 != nil || e2 != nil || uid <= 0 || gid <= 0 {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "os_user IDs are invalid"}
	}
	// Keep overlapping batches from spending the same quarantine budget.
	wpRepairQuarantineMu.Lock()
	defer wpRepairQuarantineMu.Unlock()
	wpRepairPruneExisting(wpRepairQuarantineRoot, p.OSUser)
	quarantineUsed, usageErr := wpRepairQuarantineUsage(wpRepairQuarantineRoot, p.OSUser, p.RepairID)
	rep := agentwire.WPIntegrityRepairReport{Files: make([]agentwire.WPRepairFileResult, 0, len(p.Files))}
	var quarantine string
	for _, f := range p.Files {
		res := agentwire.WPRepairFileResult{Path: f.Path, Outcome: agentwire.WPRepairRefused}
		refuse := func(reason string) { res.Reason = reason }
		if !wpRepairAllowed(f.Path, p.CoreLocaleFallback) || (f.Expect != agentwire.WPIssueModified && f.Expect != agentwire.WPIssueMissing) {
			refuse(agentwire.WPRepairNotAllowed)
			rep.Files = append(rep.Files, res)
			continue
		}
		if len(f.Content) > wpRepairMaxFileBytes {
			refuse(agentwire.WPRepairTooLarge)
			rep.Files = append(rep.Files, res)
			continue
		}
		sum := md5.Sum(f.Content)
		if hex.EncodeToString(sum[:]) != f.MD5 {
			refuse(agentwire.WPRepairChecksumMismatch)
			rep.Files = append(rep.Files, res)
			continue
		}
		target := filepath.Join(root, filepath.FromSlash(f.Path))
		li, statErr := scope.ExistsInScope(target)
		if wpRefused(statErr) {
			refuse(agentwire.WPRepairUnsafePath)
			rep.Files = append(rep.Files, res)
			continue
		}
		if statErr != nil {
			refuse(agentwire.WPRepairChanged)
			rep.Files = append(rep.Files, res)
			continue
		}
		if li != nil && !li.Mode.IsRegular() {
			refuse(agentwire.WPRepairNotRegular)
			rep.Files = append(rep.Files, res)
			continue
		}
		var old []byte
		var oldStat syscall.Stat_t
		if li == nil {
			if f.Expect != agentwire.WPIssueMissing {
				refuse(agentwire.WPRepairChanged)
				rep.Files = append(rep.Files, res)
				continue
			}
		} else {
			if li.Size > wpRepairMaxOriginalBytes {
				refuse(agentwire.WPRepairTooLarge)
				rep.Files = append(rep.Files, res)
				continue
			}
			file, oerr := scope.OpenInScope(target, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
			if wpRefused(oerr) {
				refuse(agentwire.WPRepairUnsafePath)
				rep.Files = append(rep.Files, res)
				continue
			}
			if oerr != nil {
				refuse(agentwire.WPRepairChanged)
				rep.Files = append(rep.Files, res)
				continue
			}
			st, serr := file.Stat()
			if serr != nil || !st.Mode().IsRegular() {
				_ = file.Close()
				refuse(agentwire.WPRepairNotRegular)
				rep.Files = append(rep.Files, res)
				continue
			}
			if rawStat, ok := st.Sys().(*syscall.Stat_t); ok {
				oldStat = *rawStat
			} else {
				_ = file.Close()
				refuse(agentwire.WPRepairQuarantineFailed)
				rep.Files = append(rep.Files, res)
				continue
			}
			old, oerr = io.ReadAll(io.LimitReader(file, wpRepairMaxOriginalBytes+1))
			_ = file.Close()
			if oerr != nil {
				refuse(agentwire.WPRepairQuarantineFailed)
				rep.Files = append(rep.Files, res)
				continue
			}
			if len(old) > wpRepairMaxOriginalBytes {
				refuse(agentwire.WPRepairTooLarge)
				rep.Files = append(rep.Files, res)
				continue
			}
			oldMD5 := md5.Sum(old)
			if hex.EncodeToString(oldMD5[:]) == f.MD5 {
				res.Outcome = agentwire.WPRepairAlreadyOK
				rep.Files = append(rep.Files, res)
				continue
			}
			if f.Expect != agentwire.WPIssueModified {
				refuse(agentwire.WPRepairChanged)
				rep.Files = append(rep.Files, res)
				continue
			}
			if usageErr != nil {
				refuse(agentwire.WPRepairQuarantineFailed)
				rep.Files = append(rep.Files, res)
				continue
			}
			if int64(len(old)) > wpRepairMaxQuarantineBytes-quarantineUsed {
				refuse(agentwire.WPRepairQuarantineLimit)
				rep.Files = append(rep.Files, res)
				continue
			}
			var err error
			if quarantine == "" {
				quarantine, err = wpRepairEnsureRoot(wpRepairQuarantineRoot, p.OSUser, p.RepairID)
			}
			if err == nil {
				var stored int64
				stored, err = wpRepairStore(quarantine, f.Path, old, oldStat, oldMD5)
				quarantineUsed += stored
			}
			if err != nil {
				refuse(agentwire.WPRepairQuarantineFailed)
				rep.Files = append(rep.Files, res)
				continue
			}
		}
		parent := filepath.Dir(target)
		if li == nil && (strings.HasPrefix(f.Path, "wp-admin/") || strings.HasPrefix(f.Path, "wp-includes/")) {
			if e := scope.MkdirChownInScope(parent, 0o755, true, uid, gid); e != nil {
				if wpRefused(e) {
					refuse(agentwire.WPRepairUnsafePath)
				} else {
					refuse(agentwire.WPRepairChanged)
				}
				rep.Files = append(rep.Files, res)
				continue
			}
		}
		latest, latestErr := scope.ExistsInScope(target)
		if wpRefused(latestErr) {
			refuse(agentwire.WPRepairUnsafePath)
			rep.Files = append(rep.Files, res)
			continue
		}
		if latestErr != nil {
			refuse(agentwire.WPRepairChanged)
			rep.Files = append(rep.Files, res)
			continue
		}
		if li == nil {
			if latest != nil {
				if latest.Mode.IsRegular() {
					refuse(agentwire.WPRepairChanged)
				} else {
					refuse(agentwire.WPRepairNotRegular)
				}
				rep.Files = append(rep.Files, res)
				continue
			}
		} else {
			if latest == nil {
				refuse(agentwire.WPRepairChanged)
				rep.Files = append(rep.Files, res)
				continue
			}
			if !latest.Mode.IsRegular() {
				refuse(agentwire.WPRepairNotRegular)
				rep.Files = append(rep.Files, res)
				continue
			}
			current, e := scope.OpenInScope(target, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
			if wpRefused(e) {
				refuse(agentwire.WPRepairUnsafePath)
				rep.Files = append(rep.Files, res)
				continue
			}
			if e != nil {
				refuse(agentwire.WPRepairChanged)
				rep.Files = append(rep.Files, res)
				continue
			}
			currentBytes, e := io.ReadAll(io.LimitReader(current, wpRepairMaxOriginalBytes+1))
			_ = current.Close()
			if e != nil {
				refuse(agentwire.WPRepairChanged)
				rep.Files = append(rep.Files, res)
				continue
			}
			oldSum, currentSum := md5.Sum(old), md5.Sum(currentBytes)
			if len(currentBytes) > wpRepairMaxOriginalBytes || oldSum != currentSum {
				refuse(agentwire.WPRepairChanged)
				rep.Files = append(rep.Files, res)
				continue
			}
		}
		if e := wpRepairWrite(scope, target, p.RepairID, f.Content, uid, gid, 0o644); e != nil {
			if wpRefused(e) {
				refuse(agentwire.WPRepairUnsafePath)
			} else {
				refuse(agentwire.WPRepairChanged)
			}
			rep.Files = append(rep.Files, res)
			continue
		}
		if li == nil {
			res.Outcome = agentwire.WPRepairCreated
		} else {
			res.Outcome = agentwire.WPRepairReplaced
		}
		rep.Files = append(rep.Files, res)
	}
	return rep, nil
}

// wpRepairStore returns the bytes written even if a later step fails, since
// the original or partial copy remains on disk in that case.
func wpRepairStore(base, rel string, data []byte, st syscall.Stat_t, sum [md5.Size]byte) (int64, error) {
	return wpRepairStoreEntry(base, rel, data, wpRepairManifest{Path: rel, Mode: st.Mode, UID: st.Uid, GID: st.Gid, MD5: hex.EncodeToString(sum[:]), Size: int64(len(data)), Time: time.Now().UTC().Format(time.RFC3339)})
}

// wpRepairStoreEntry copies data to base/files/rel (root, 0600, fsynced) and
// appends manifest as one line of base/manifest.jsonl. Shared with the
// restore of a flagged file from a backup, which records a sha256 instead.
func wpRepairStoreEntry(base, rel string, data []byte, manifest any) (int64, error) {
	dest := filepath.Join(base, "files", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return 0, err
	}
	filesRoot := filepath.Join(base, "files")
	var dirs []string
	for dir := filepath.Dir(dest); ; dir = filepath.Dir(dir) {
		info, e := os.Lstat(dir)
		if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return 0, fmt.Errorf("unsafe quarantine path")
		}
		dirs = append(dirs, dir)
		if dir == filesRoot {
			break
		}
		if filepath.Dir(dir) == dir {
			return 0, fmt.Errorf("unsafe quarantine path")
		}
	}
	for _, dir := range dirs {
		if err := os.Chmod(dir, 0o700); err != nil {
			return 0, err
		}
		if err := wpRepairChown(dir, 0, 0); err != nil {
			return 0, err
		}
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := f.Write(data)
	stored := int64(n)
	if err != nil {
		return stored, err
	}
	if err = f.Sync(); err != nil {
		return stored, err
	}
	if err = wpRepairFchown(f, 0, 0); err != nil {
		return stored, err
	}
	if err = f.Chmod(0o600); err != nil {
		return stored, err
	}
	if err = f.Close(); err != nil {
		return stored, err
	}
	mb, err := json.Marshal(manifest)
	if err != nil {
		return stored, err
	}
	m, err := os.OpenFile(filepath.Join(base, "manifest.jsonl"), os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return stored, err
	}
	defer m.Close()
	if _, err = m.Write(append(mb, '\n')); err != nil {
		return stored, err
	}
	return stored, m.Sync()
}

func wpRepairWrite(scope interface {
	CreateExclInScope(string, os.FileMode) (*os.File, error)
	RemoveInScope(string, bool) error
	RenameInScope(string, string) error
}, target, id string, content []byte, uid, gid int, mode os.FileMode) error {
	parent := filepath.Dir(target)
	name := filepath.Base(target)
	for n := 0; n < 100; n++ {
		tmp := filepath.Join(parent, fmt.Sprintf(".jabali-repair-%s-%d", id, n))
		f, err := scope.CreateExclInScope(tmp, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		cleanup := func() { _ = f.Close(); _ = scope.RemoveInScope(tmp, false) }
		if _, err = f.Write(content); err != nil {
			cleanup()
			return err
		}
		if err = f.Sync(); err != nil {
			cleanup()
			return err
		}
		if err = wpRepairFchown(f, uid, gid); err != nil {
			cleanup()
			return err
		}
		if err = f.Chmod(mode); err != nil {
			cleanup()
			return err
		}
		if err = f.Close(); err != nil {
			_ = scope.RemoveInScope(tmp, false)
			return err
		}
		if err = scope.RenameInScope(tmp, filepath.Join(parent, name)); err != nil {
			_ = scope.RemoveInScope(tmp, false)
			return err
		}
		return nil
	}
	return fmt.Errorf("could not allocate repair temporary file")
}

// The wpHeld helpers read and replace one file through its folder's open file
// descriptor, never by path: a tenant who swaps a folder on the path for a
// symlink after the folder was opened can't move the read or the write.

var (
	errWPHeldUnsafe     = errors.New("the file or its folder is not the account's own")
	errWPHeldNotRegular = errors.New("not a regular file")
	errWPHeldTooLarge   = errors.New("the file is too large")
	errWPHeldChanged    = errors.New("the file changed")
	// wpHeldBeforeSwap runs right before the last checks of a swap (tests).
	wpHeldBeforeSwap = func() {}
)

// wpHeldRead returns name in dir and its stat; st is nil when name is absent.
// name must be a regular file of at most max bytes, owned by uid (any owner
// when uid is negative). A symlink is refused (ELOOP, see wpRefused).
func wpHeldRead(dir *os.File, name string, uid int, max int64) (data []byte, st *unix.Stat_t, err error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", name, err)
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	st = &unix.Stat_t{}
	if err := unix.Fstat(fd, st); err != nil {
		return nil, nil, fmt.Errorf("stat %s: %w", name, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, nil, errWPHeldNotRegular
	}
	if uid >= 0 && st.Uid != uint32(uid) {
		return nil, nil, errWPHeldUnsafe
	}
	data, err = io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", name, err)
	}
	if int64(len(data)) > max {
		return nil, nil, errWPHeldTooLarge
	}
	return data, st, nil
}

// wpHeldSame checks that name in dir is still the file seen (absent when seen
// is nil) and, with still, that the folder is where the caller opened it.
func wpHeldSame(dir *os.File, name string, seen *unix.Stat_t, still func() error) error {
	wpHeldBeforeSwap()
	if still != nil {
		if err := still(); err != nil {
			return err
		}
	}
	var now unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &now, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		if seen == nil {
			return nil
		}
		return errWPHeldChanged
	}
	if err != nil {
		return fmt.Errorf("stat %s: %w", name, err)
	}
	if seen == nil || now.Dev != seen.Dev || now.Ino != seen.Ino || now.Size != seen.Size || now.Mtim != seen.Mtim {
		return errWPHeldChanged
	}
	return nil
}

// wpHeldWrite puts content at name in dir: a temporary file made there
// O_EXCL|O_NOFOLLOW, handed to uid:gid with mode, then renamed over name if
// wpHeldSame still holds. The temporary file is removed on any failure.
func wpHeldWrite(dir *os.File, name, id string, content []byte, uid, gid int, mode os.FileMode, seen *unix.Stat_t, still func() error) error {
	d := int(dir.Fd())
	for n := 0; n < 100; n++ {
		tmp := fmt.Sprintf(".jabali-repair-%s-%d", id, n)
		fd, err := unix.Openat(d, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return fmt.Errorf("create the temporary file: %w", err)
		}
		f := os.NewFile(uintptr(fd), tmp)
		if _, err = f.Write(content); err == nil {
			err = f.Sync()
		}
		if err == nil {
			err = wpRepairFchown(f, uid, gid)
		}
		if err == nil {
			err = f.Chmod(mode)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = wpHeldSame(dir, name, seen, still)
		}
		if err == nil {
			err = unix.Renameat(d, tmp, d, name)
		}
		if err != nil {
			_ = unix.Unlinkat(d, tmp, 0)
			return fmt.Errorf("write %s: %w", name, err)
		}
		return nil
	}
	return fmt.Errorf("could not allocate repair temporary file")
}

// wpHeldRemove removes name from dir if wpHeldSame still holds.
func wpHeldRemove(dir *os.File, name string, seen *unix.Stat_t, still func() error) error {
	if err := wpHeldSame(dir, name, seen, still); err != nil {
		return err
	}
	if err := unix.Unlinkat(int(dir.Fd()), name, 0); err != nil {
		return fmt.Errorf("remove %s: %w", name, err)
	}
	return nil
}

func init() { Default.Register(agentwire.WPIntegrityRepairCmd, wpIntegrityRepairHandler) }
