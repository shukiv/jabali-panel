package commands

import (
	"errors"
	"path/filepath"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

var errNotWholeHomeSnapshot = errors.New("this backup was made from a folder selection by an older version and can't be downloaded or restored; delete it and make a new backup")

// wholeHomeSnapshot returns nil only for a snapshot whose single target is an
// account home. A home snapshot with any other target list came from the old
// folder-pick code and is refused before it is restored.
func wholeHomeSnapshot(s *backup.Snapshot) error {
	if s == nil || len(s.Paths) != 1 {
		return errNotWholeHomeSnapshot
	}
	p := s.Paths[0]
	if filepath.Clean(p) != p || filepath.Dir(p) != "/home" || !agentwire.IsAccountUsername(filepath.Base(p)) {
		return errNotWholeHomeSnapshot
	}
	return nil
}
