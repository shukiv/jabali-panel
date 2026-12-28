package commands

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// guardRunner answers `snapshots --json <id>` from a table and records every call.
type guardRunner struct {
	paths map[string]string // snapshot id -> JSON paths array
	calls [][]string
}

func (r *guardRunner) Run(_ context.Context, _ string, args []string, _ []string, _ io.Reader) ([]byte, []byte, error) {
	r.calls = append(r.calls, append([]string(nil), args...))
	for i, a := range args {
		if a == "snapshots" {
			id := args[len(args)-1]
			p, ok := r.paths[id]
			if !ok || i == len(args)-1 {
				return []byte("[]"), nil, nil
			}
			return []byte(`[{"id":"` + id + `","paths":` + p + `,"tags":["stage=home"]}]`), nil, nil
		}
	}
	return nil, nil, nil
}

func (r *guardRunner) restored() bool {
	for _, c := range r.calls {
		for _, a := range c {
			if a == "restore" {
				return true
			}
		}
	}
	return false
}

func newGuardClient(r *guardRunner) *backup.Client {
	return backup.New(backup.ResticConfig{Repo: "/r", PasswordFile: "/p", Bin: "restic", Runner: r})
}

const (
	oldPicksID = "aaaaaaaa11111111"
	wholeID    = "bbbbbbbb22222222"
)

func newGuardRunner() *guardRunner {
	return &guardRunner{paths: map[string]string{
		oldPicksID: `["/home/guarduser/x"]`,
		wholeID:    `["/home/guarduser"]`,
	}}
}

func TestMaterializeRefusesFolderPickSnapshot(t *testing.T) {
	old := backup.Snapshot{ID: oldPicksID, Tags: []string{"stage=home"}, Paths: []string{"/home/u/x"}}
	whole := backup.Snapshot{ID: wholeID, Tags: []string{"stage=home"}, Paths: []string{"/home/u"}}
	db := backup.Snapshot{ID: "cccccccc33333333", Tags: []string{"stage=db"}, Paths: []string{"/tmp/dump.sql"}}

	if err := refuseOldHomeSnapshots([]backup.Snapshot{db, old}); err == nil || !strings.Contains(err.Error(), "folder selection") {
		t.Errorf("old home snapshot: %v", err)
	}
	if err := refuseOldHomeSnapshots([]backup.Snapshot{db, whole}); err != nil {
		t.Errorf("whole home + db: %v", err)
	}
	// Scope is per snapshot by stage tag: a non-home stage is never checked.
	if err := refuseOldHomeSnapshots([]backup.Snapshot{db}); err != nil {
		t.Errorf("non-home stage checked: %v", err)
	}
}

func TestBackupRestoreGuard_HomeStage(t *testing.T) {
	r := newGuardRunner()
	c := newGuardClient(r)
	err := guardHomeSnapshot(context.Background(), c, oldPicksID)
	if err == nil || !strings.Contains(err.Error(), "can't be downloaded or restored") {
		t.Fatalf("old: %v", err)
	}
	// A snapshot made by the fixed code with picks has the home as its only path.
	if err := guardHomeSnapshot(context.Background(), c, wholeID); err != nil {
		t.Fatalf("new picked-folder snapshot refused: %v", err)
	}
	// A lookup failure refuses too.
	if err := guardHomeSnapshot(context.Background(), c, "dddddddd44444444"); err == nil {
		t.Fatal("unknown snapshot passed")
	}
}

func TestRestoreSelective_HomeGuard(t *testing.T) {
	st := func(id string) *backup.ManifestStage {
		return &backup.ManifestStage{Name: backup.StageHome, SnapshotID: id}
	}
	r := newGuardRunner()
	c := newGuardClient(r)
	if w := applySelectiveHome(context.Background(), t.TempDir(), "guarduser", st(oldPicksID), c); !strings.Contains(w, "folder selection") {
		t.Errorf("home old: %q", w)
	}
	if _, w := applySelectiveDomains(context.Background(), t.TempDir(), "guarduser", []string{"example.com"}, st(oldPicksID), c, false); len(w) != 1 || !strings.Contains(w[0], "folder selection") {
		t.Errorf("domains old: %v", w)
	}
	if r.restored() {
		t.Fatal("restic restore ran for an old folder-pick snapshot")
	}

	// The new shape goes on to restore (the later user lookup fails here, which is fine).
	r = newGuardRunner()
	c = newGuardClient(r)
	if w := applySelectiveHome(context.Background(), t.TempDir(), "guarduser", st(wholeID), c); strings.Contains(w, "folder selection") {
		t.Errorf("home new refused: %q", w)
	}
	if !r.restored() {
		t.Error("whole-home snapshot did not reach restore (home)")
	}
	r = newGuardRunner()
	c = newGuardClient(r)
	if _, w := applySelectiveDomains(context.Background(), t.TempDir(), "guarduser", []string{"example.com"}, st(wholeID), c, false); len(w) > 0 && strings.Contains(w[0], "folder selection") {
		t.Errorf("domains new refused: %v", w)
	}
	if !r.restored() {
		t.Error("whole-home snapshot did not reach restore (domains)")
	}
}

func TestMaterializeRefusalIsFailedPrecondition(t *testing.T) {
	old := backup.Snapshot{ID: oldPicksID, Tags: []string{"stage=home"}, Paths: []string{"/home/u/x"}}
	err := refuseOldHomeSnapshots([]backup.Snapshot{old})
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != agentwire.CodeFailedPrecondition || ae.Message != errNotWholeHomeSnapshot.Error() {
		t.Fatalf("want FailedPrecondition with the exact text, got %#v", err)
	}
}
