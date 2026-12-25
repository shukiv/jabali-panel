package commands

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

// A repository another server built (a Jabali-to-Jabali migration) restores
// through backup.restore with the confinement of an uploaded backup file.

// recordMariaLoads swaps the MariaDB dump loader for one that records the
// databases it was asked to load.
func recordMariaLoads(t *testing.T) *[]string {
	t.Helper()
	var loaded []string
	prev := loadRestoredMariaDBDump
	loadRestoredMariaDBDump = func(_ context.Context, db string, _ io.Reader) error {
		loaded = append(loaded, db)
		return nil
	}
	t.Cleanup(func() { loadRestoredMariaDBDump = prev })
	return &loaded
}

func dbStages(t *testing.T, root string, names []string, ext string) ([]backup.ManifestStage, []backupRestoreStage) {
	t.Helper()
	var stages []backup.ManifestStage
	var results []backupRestoreStage
	for _, n := range names {
		stages = append(stages, backup.ManifestStage{Name: backup.StageDB, Items: []string{n}})
		results = append(results, backupRestoreStage{Name: backup.StageDB, Status: backup.StageStatusOK})
		mustWrite(t, filepath.Join(root, "db", n+ext), "SELECT 1;")
	}
	return stages, results
}

// migrationParams is what the panel sends for a migration into the new
// account "newacct": nothing it owns yet, every existing name foreign.
func migrationParams(t *testing.T, extra map[string]any) json.RawMessage {
	t.Helper()
	p := map[string]any{
		"job_id":               "01HZZZZZZZZZZZZZZZZZZZZZZZ",
		"manifest_snapshot_id": "snap",
		"target_username":      "newacct",
		"mode":                 "upload",
		"allowed_db_names":     []string{},
		"foreign_db_names":     []string{"bob_shop"},
		"allowed_mail_domains": []string{"mine.org"},
		"owned_docker_slugs":   []string{},
		"foreign_docker_slugs": []string{"gitea"},
	}
	for k, v := range extra {
		if v == nil {
			delete(p, k)
		} else {
			p[k] = v
		}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestRestoreEnforcementFromParams(t *testing.T) {
	enf, err := restoreEnforcementFromParams(migrationParams(t, nil), "newacct")
	if err != nil {
		t.Fatal(err)
	}
	if !enf.upload() || enf.AllowedDBNames == nil || enf.OwnedDockerSlugs == nil || !containsString(enf.ForeignDBNames, "bob_shop") ||
		!enf.mailDomainAllowed("mine.org") || !containsString(enf.ForeignDockerSlugs, "gitea") {
		t.Errorf("enforcement %+v does not carry the params", enf)
	}

	// A disaster-recovery restore of this server's own repository sends none.
	zero, err := restoreEnforcementFromParams(json.RawMessage(`{"job_id":"x","target_username":"newacct"}`), "newacct")
	if err != nil || zero.upload() || zero.enforceDB() || zero.enforceMail() {
		t.Errorf("no params: enforcement %+v err %v, want the unconfined zero value", zero, err)
	}

	for name, raw := range map[string]json.RawMessage{
		"a list is missing":     migrationParams(t, map[string]any{"foreign_db_names": nil}),
		"a list is null":        migrationParams(t, map[string]any{"owned_docker_slugs": json.RawMessage("null")}),
		"another mode":          migrationParams(t, map[string]any{"mode": "tenant"}),
		"lists without a mode":  migrationParams(t, map[string]any{"mode": nil}),
		"upload without a user": migrationParams(t, map[string]any{"target_username": ""}),
	} {
		target := "newacct"
		if name == "upload without a user" {
			target = ""
		}
		if _, err := restoreEnforcementFromParams(raw, target); err == nil {
			t.Errorf("%s: want the restore refused", name)
		}
	}
}

// The manifest of a repository another server built decides what the stages
// name; under the migration params none of it reaches another account.
func TestApplyAccountRestore_MigrationConfinesWhatTheManifestNames(t *testing.T) {
	me := currentUsername(t)
	cmds := uploadExecRecorder(t, me+"_clash")
	loaded := recordMariaLoads(t)
	live := t.TempDir()
	prevDocker := restoreDockerRoot
	restoreDockerRoot = live
	t.Cleanup(func() { restoreDockerRoot = prevDocker })
	mustWrite(t, filepath.Join(live, "taken", "compose.yml"), "services: {}")

	enf, err := restoreEnforcementFromParams(migrationParams(t, map[string]any{"target_username": me}), me)
	if err != nil {
		t.Fatal(err)
	}
	enf.DBPrefix = me + "_"

	root := t.TempDir()
	dbs := []string{"jabali_panel", "bob_shop", "olduser_wp", me + "_wp", me + "_clash"}
	stages, results := dbStages(t, root, dbs, ".sql")
	for _, slug := range []string{"gitea", "taken", "fresh"} {
		stages = append(stages, backup.ManifestStage{Name: backup.StageDocker, Items: []string{slug}})
	}
	results = append(results, stageUpload(t, root, stages[len(dbs):])...)
	mustWrite(t, filepath.Join(root, "mail", "bob.org", "info", "cur", "1"), "x")
	mustWrite(t, filepath.Join(root, "mail", "mine.org", "info", "cur", "1"), "x")
	stages = append(stages, backup.ManifestStage{Name: backup.StageMail})
	results = append(results, backupRestoreStage{Name: backup.StageMail, Status: backup.StageStatusOK})

	_, warnings := applyAccountRestore(context.Background(), root, me, backup.ManifestUser{Username: me}, stages, results, enf)

	if strings.Join(*loaded, ",") != me+"_wp" {
		t.Errorf("loaded databases %v (warnings %v), want only the new <me>_wp", *loaded, warnings)
	}
	created := createStatements(*cmds)
	if ifNotExists, ok := created[me+"_wp"]; !ok || ifNotExists {
		t.Errorf("<me>_wp must be created without IF NOT EXISTS (created=%v ifNotExists=%v)", ok, ifNotExists)
	}
	for _, n := range []string{"jabali_panel", "bob_shop", "olduser_wp"} {
		if _, ok := created[n]; ok {
			t.Errorf("database %s was created", n)
		}
	}
	for _, want := range []string{`"jabali_panel": not restored: it is one of this server's own databases`,
		`"bob_shop": not restored: it belongs to another account`,
		`"olduser_wp": not restored: a database from an uploaded backup must be`,
		`"` + me + `_clash": not restored: a database with this name already exists`,
		"docker gitea: not restored: an app with this name belongs to another account",
		"docker taken: not restored: an app with this name already exists",
		`domain "bob.org" is not one of this account's domains`} {
		if !hasWarning(warnings, want) {
			t.Errorf("warnings %v should contain %q", warnings, want)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "mail", "bob.org")); !os.IsNotExist(err) {
		t.Errorf("bob.org's mail was kept (err %v)", err)
	}
}

// This server's own databases are never written, in any mode.
func TestApplyAccountRestore_NeverWritesTheServersOwnDatabases(t *testing.T) {
	me := currentUsername(t)
	for name, enf := range map[string]restoreEnforcement{
		"zero value": {},
		"upload":     {Mode: restoreModeUpload, DBPrefix: me + "_", AllowedDBNames: []string{"jabali_panel", "mysql"}, ForeignDBNames: []string{}},
		"tenant":     {Mode: "tenant", AllowedDBNames: []string{"jabali_panel", "mysql"}, AllowedMailDomains: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			cmds := uploadExecRecorder(t)
			loaded := recordMariaLoads(t)
			pgLoads(t)
			root := t.TempDir()
			stages, results := dbStages(t, root, []string{"jabali_panel", "mysql", "jabali_mail"}, ".sql")
			pgStages, pgResults := dbStages(t, root, []string{"jabali_pg", "postgres"}, ".pgdump")
			stages, results = append(stages, pgStages...), append(results, pgResults...)

			applied, warnings := applyAccountRestore(context.Background(), root, me, backup.ManifestUser{Username: me}, stages, results, enf)

			if len(*loaded) != 0 || len(applied) != 0 {
				t.Errorf("loaded %v applied %v: a database of this server was written", *loaded, applied)
			}
			if len(createStatements(*cmds)) != 0 {
				t.Errorf("commands %v created a database", *cmds)
			}
			for _, n := range []string{"jabali_panel", "mysql", "jabali_mail", "jabali_pg", "postgres"} {
				if !hasWarning(warnings, `"`+n+`": not restored: it is one of this server's own databases`) {
					t.Errorf("warnings %v should refuse %s", warnings, n)
				}
			}
		})
	}
}

// The database loaders refuse a reserved name themselves, so no caller can
// reach the server's own databases through them.
func TestLoadMariaDBDumpScoped_RefusesTheServersOwnDatabases(t *testing.T) {
	for _, db := range []string{"jabali_panel", "mysql", "information_schema"} {
		if err := loadMariaDBDumpScoped(context.Background(), db, strings.NewReader("SELECT 1;")); err == nil ||
			!strings.Contains(err.Error(), "own databases") {
			t.Errorf("loadMariaDBDumpScoped(%q) = %v, want a refusal", db, err)
		}
		if err := provisionScopedShadow(context.Background(), db, scopedShadowUser(db), "00"); err == nil ||
			!strings.Contains(err.Error(), "own databases") {
			t.Errorf("provisionScopedShadow(%q) = %v, want a refusal", db, err)
		}
	}
}

func TestPgLoadScoped_RefusesTheServersOwnDatabases(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "dump")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, db := range []string{"jabali_panel", "postgres", "template1"} {
		if aerr := pgLoadScoped(context.Background(), db, f, "", nil); aerr == nil || !strings.Contains(aerr.Message, "own databases") {
			t.Errorf("pgLoadScoped(%q) = %v, want a refusal", db, aerr)
		}
	}
}

// useraddArgs runs applyAccountRestore for a user that doesn't exist and
// returns the useradd argv it chose.
func useraddArgs(t *testing.T, uid uint32, enf restoreEnforcement) string {
	t.Helper()
	cmds := uploadExecRecorder(t)
	const name = "s61nosuchuser"
	applyAccountRestore(context.Background(), t.TempDir(), name, backup.ManifestUser{Username: name, UIDAtSource: uid}, nil, nil, enf)
	for _, c := range *cmds {
		if strings.HasPrefix(c, "useradd ") {
			return c
		}
	}
	t.Fatalf("no useradd in %v", *cmds)
	return ""
}

func TestApplyAccountRestore_UIDAtSource(t *testing.T) {
	for _, c := range []struct {
		name string
		uid  uint32
		enf  restoreEnforcement
		want string // "" = no --uid
	}{
		{"disaster recovery keeps a normal uid", 5000, restoreEnforcement{}, "--uid 5000"},
		{"disaster recovery ignores a system uid", 500, restoreEnforcement{}, ""},
		{"the lowest regular uid is kept", 1000, restoreEnforcement{}, "--uid 1000"},
		{"no uid in the manifest", 0, restoreEnforcement{}, ""},
		{"a migration ignores the file's uid", 5000, restoreEnforcement{Mode: restoreModeUpload}, ""},
		{"a migration ignores a system uid", 500, restoreEnforcement{Mode: restoreModeUpload}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := useraddArgs(t, c.uid, c.enf)
			if c.want == "" && strings.Contains(got, "--uid") {
				t.Errorf("%q: want no --uid", got)
			}
			if c.want != "" && !strings.Contains(got, c.want+" ") {
				t.Errorf("%q: want %q", got, c.want)
			}
		})
	}
}

func TestAgentVersion_ReportsRepoConfinement(t *testing.T) {
	out, err := agentVersionHandler(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(out.(agentVersionResponse).Capabilities, capRestoreRepoConfinement) {
		t.Errorf("capabilities %v lack %s", out.(agentVersionResponse).Capabilities, capRestoreRepoConfinement)
	}
}
