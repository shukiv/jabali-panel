package commands

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// A restore that stages without applying (recon mode, --apply=false) or that
// applied nothing keeps its staging folder so the operator can review it. That
// folder is a full copy of the account's files and database dumps (or, for a
// system restore, of the panel's), so it must not stay forever: when the
// restore ends the agent marks it, and the folder is removed a day later.
//
// The mark is a file next to the folder, directly under restore-staging, which
// only root can write. A restore that is still running is never marked, so the
// sweep can't remove a stage in use, and an uploaded archive extracted inside
// the folder can't plant or age a mark.
const (
	restoreKeptPrefix = ".kept-"
	restoreKeptTTL    = 24 * time.Hour
)

// keptRestoreNote is the operator-facing line for a kept staging folder.
const keptRestoreNote = "removed automatically 24 hours after this restore"

// markRestoreStagingKept marks dir, a folder directly under restore-staging,
// as kept by a restore that has ended. Best-effort: an unmarked folder is only
// never removed, as before.
func markRestoreStagingKept(dir string) {
	name := filepath.Base(dir)
	if filepath.Dir(dir) != restoreStagingRoot() || !validKeptName(name) {
		return
	}
	f, err := os.OpenFile(filepath.Join(restoreStagingRoot(), restoreKeptPrefix+name),
		os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(time.Now().UTC().Format(time.RFC3339) + "\n")
	_ = f.Close()
}

// evictKeptRestoreStages removes every staging folder marked kept at least
// restoreKeptTTL before now, then its mark.
func evictKeptRestoreStages(now time.Time) {
	root := restoreStagingRoot()
	marks, _ := filepath.Glob(filepath.Join(root, restoreKeptPrefix+"*"))
	for _, m := range marks {
		fi, err := os.Lstat(m)
		if err != nil || !fi.Mode().IsRegular() || now.Sub(fi.ModTime()) < restoreKeptTTL {
			continue
		}
		name := strings.TrimPrefix(filepath.Base(m), restoreKeptPrefix)
		if !validKeptName(name) {
			continue
		}
		if os.RemoveAll(filepath.Join(root, name)) == nil {
			_ = os.Remove(m)
		}
	}
}

// validKeptName is a staging folder name a mark may point at: one path
// element, never restore-staging itself or a mark.
func validKeptName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		!strings.ContainsRune(name, '/') && !strings.HasPrefix(name, restoreKeptPrefix)
}
