package commands

import (
	"context"
	"io"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// accountsRunner is a repo with one account manifest whose home snapshot has
// the given paths.
type accountsRunner struct {
	manifest []byte
	homePath string
	restored []string
}

func (r *accountsRunner) Run(_ context.Context, _ string, args []string, _ []string, _ io.Reader) ([]byte, []byte, error) {
	for i, a := range args {
		switch a {
		case "snapshots":
			last := args[len(args)-1]
			if last == "bbbbbbbb22222222" {
				return []byte(`[{"id":"bbbbbbbb22222222","paths":["` + r.homePath + `"],"tags":["stage=home"]}]`), nil, nil
			}
			return []byte(`[{"id":"aaaaaaaa11111111","time":"2026-12-20T00:00:00Z","tags":["kind=account_backup","stage=manifest","user-id=01J5USR"]}]`), nil, nil
		case "dump":
			return r.manifest, nil, nil
		case "restore":
			r.restored = append(r.restored, args[i+1])
			return nil, nil, nil
		}
	}
	return nil, nil, nil
}

func runAccountsRestore(t *testing.T, homePath string) (*accountsRunner, []string) {
	t.Helper()
	m := backup.AccountManifest{JobID: "01J5JOB", User: backup.ManifestUser{ID: "01J5USR", Username: "u"},
		Stages: []backup.ManifestStage{{Name: backup.StageHome, Status: backup.StageStatusOK, SnapshotID: "bbbbbbbb22222222"}}}
	b, err := m.ToBytes()
	if err != nil {
		t.Fatal(err)
	}
	r := &accountsRunner{manifest: b, homePath: homePath}
	c := backup.New(backup.ResticConfig{Repo: "/r", PasswordFile: "/p", Bin: "restic", Runner: r})
	_, warns := restoreAccounts(context.Background(), c, "job", t.TempDir(), false)
	return r, warns
}

func TestRestoreAccounts_HomeGuard(t *testing.T) {
	r, warns := runAccountsRestore(t, "/home/u/x")
	if len(r.restored) != 0 {
		t.Fatalf("folder-selection home snapshot was restored: %v", r.restored)
	}
	if !strings.Contains(strings.Join(warns, "\n"), "user-id=01J5USR stage=home: ") {
		t.Errorf("warnings: %v", warns)
	}
	r, _ = runAccountsRestore(t, "/home/u")
	if len(r.restored) != 1 {
		t.Errorf("whole-home snapshot not restored: %v", r.restored)
	}
}
