package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The quota freeze restores from the live grants and the panel rows,
// never by replaying saved text.

func snapshotTestFile(t *testing.T, dir string) dbFreezeSnapshot {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, "tenant_db.json"))
	if err != nil {
		t.Fatalf("snapshot missing: %v", err)
	}
	var snap dbFreezeSnapshot
	_ = json.Unmarshal(body, &snap)
	return snap
}

// (a) A grantee dropped during the freeze fails its GRANT with 1133. The
// others still get theirs, the marker is removed and the reply says changed.
func TestDBWritesRestore_DroppedGranteeDoesNotBlockTheRest(t *testing.T) {
	fake := &fakeMySQL{
		grantees: []string{"'a'@'localhost'", "'b'@'localhost'"},
		showGrants: map[string]string{
			"'a'@'localhost'": "GRANT SELECT ON `tenant_db`.* TO `a`@`localhost`",
			"'b'@'localhost'": "GRANT SELECT ON `tenant_db`.* TO `b`@`localhost`",
		},
	}
	dir := dbwEnv(t, fake)
	callWritesSet(t, "tenant_db", true)
	fake.failOn = "TO 'b'@'localhost'"
	resp := callWritesRestore(t, "tenant_db", []map[string]string{rwRow("a"), rwRow("b")})
	if !resp.Changed || resp.Frozen {
		t.Fatalf("resp = %+v, want changed and not frozen", resp)
	}
	if len(grantsTo(fake.execd, "'a'@'localhost'")) != 1 {
		t.Fatalf("a got no write grant: %v", fake.execd)
	}
	if _, err := os.Stat(filepath.Join(dir, "tenant_db.json")); !os.IsNotExist(err) {
		t.Fatal("marker kept after a failed grant")
	}
}

// (b) A grantee added during the freeze (live, panel rw row) is revoked by
// the next freeze pass and noted in the marker, and restore gives it writes.
func TestDBWritesRestore_GranteeAddedDuringFreezeGetsWritesBack(t *testing.T) {
	fake := &fakeMySQL{
		grantees: []string{"'a'@'localhost'"},
		showGrants: map[string]string{
			"'a'@'localhost'": "GRANT SELECT ON `tenant_db`.* TO `a`@`localhost`",
			"'c'@'localhost'": "GRANT ALL PRIVILEGES ON `tenant_db`.* TO `c`@`localhost`",
		},
	}
	dir := dbwEnv(t, fake)
	callWritesSet(t, "tenant_db", true)
	fake.grantees = append(fake.grantees, "'c'@'localhost'")
	callWritesSet(t, "tenant_db", true)
	snap := snapshotTestFile(t, dir)
	if _, ok := snap.Grants["'c'@'localhost'"]; !ok {
		t.Fatalf("re-freeze did not note c: %v", snap.Grants)
	}
	if _, ok := snap.Grants["'a'@'localhost'"]; !ok {
		t.Fatalf("re-freeze lost a: %v", snap.Grants)
	}
	fake.execd = nil
	callWritesRestore(t, "tenant_db", []map[string]string{rwRow("a"), rwRow("c")})
	if len(grantsTo(fake.execd, "'c'@'localhost'")) != 1 {
		t.Fatalf("c got no write grant: %v", fake.execd)
	}
}

// (c) A grant the owner removed (not live) or lowered (ro row) during the
// freeze stays removed or lowered.
func TestDBWritesRestore_RemovedOrLoweredGrantStays(t *testing.T) {
	for _, tc := range []struct {
		name string
		live bool
		row  map[string]string
	}{
		{"gone", false, rwRow("a")},
		{"lowered to ro", true, map[string]string{"db_user_name": "a", "grant_level": "ro", "privileges": "SELECT"}},
		{"no panel row", true, rwRow("someone_else")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeMySQL{
				grantees:   []string{"'a'@'localhost'"},
				showGrants: map[string]string{"'a'@'localhost'": "GRANT SELECT, INSERT ON `tenant_db`.* TO `a`@`localhost`"},
			}
			dbwEnv(t, fake)
			callWritesSet(t, "tenant_db", true)
			if !tc.live {
				fake.grantees = nil
			}
			fake.execd = nil
			callWritesRestore(t, "tenant_db", []map[string]string{tc.row})
			for _, sql := range fake.execd {
				if strings.HasPrefix(sql, "GRANT ") {
					t.Fatalf("restored a removed or lowered grant: %s", sql)
				}
			}
		})
	}
}

// (d) A snapshot taken before the escaping fix holds the unescaped schema.
// Restore never sends it, and never sends an unescaped pattern.
func TestDBWritesRestore_LegacyUnescapedSnapshotIsNeverReplayed(t *testing.T) {
	fake := &fakeMySQL{grantees: []string{"'a'@'localhost'"}}
	dir := dbwEnv(t, fake)
	legacy := "GRANT SELECT, INSERT, UPDATE ON `tenant_db`.* TO `a`@`localhost`"
	body, _ := json.Marshal(dbFreezeSnapshot{DBName: "tenant_db", Grants: map[string]string{"'a'@'localhost'": legacy}})
	if err := os.WriteFile(filepath.Join(dir, "tenant_db.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	callWritesRestore(t, "tenant_db", []map[string]string{rwRow("a")})
	var granted bool
	for _, sql := range fake.execd {
		if !strings.HasPrefix(sql, "GRANT ") {
			continue
		}
		granted = true
		if sql == legacy || strings.Contains(sql, "`tenant_db`.*") {
			t.Fatalf("restore sent an unescaped pattern: %s", sql)
		}
	}
	if !granted {
		t.Fatal("restore granted nothing")
	}
}

// (e) A live grantee with no panel row (the phpMyAdmin shadow) gets nothing,
// and its saved text is neither run nor read.
func TestDBWritesRestore_GranteeWithoutPanelRowGetsNothing(t *testing.T) {
	fake := &fakeMySQL{grantees: []string{"'pma'@'localhost'"}}
	dir := dbwEnv(t, fake)
	const sentinel = "SENTINEL_SAVED_TEXT"
	body, _ := json.Marshal(dbFreezeSnapshot{DBName: "tenant_db", Grants: map[string]string{
		"'pma'@'localhost'": "GRANT ALL PRIVILEGES ON `tenant\\_db`.* TO `pma`@`localhost` /* " + sentinel + " */",
	}})
	if err := os.WriteFile(filepath.Join(dir, "tenant_db.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	callWritesRestore(t, "tenant_db", nil)
	for _, sql := range fake.execd {
		if strings.HasPrefix(sql, "GRANT ") || strings.Contains(sql, sentinel) {
			t.Fatalf("restore ran %q for a grantee with no panel row", sql)
		}
	}
}

// A restore without the panel rows is refused and keeps the marker.
func TestDBWritesRestore_RefusesWithoutPanelRows(t *testing.T) {
	fake := &fakeMySQL{grantees: []string{"'a'@'localhost'"}, showGrants: map[string]string{"'a'@'localhost'": "GRANT SELECT ON `tenant_db`.* TO `a`@`localhost`"}}
	dir := dbwEnv(t, fake)
	callWritesSet(t, "tenant_db", true)
	raw, _ := json.Marshal(map[string]any{"db_name": "tenant_db", "freeze": false})
	if _, err := dbWritesSetHandler(context.Background(), raw); err == nil {
		t.Fatal("restore without grants was accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "tenant_db.json")); err != nil {
		t.Fatal("marker removed by a refused restore")
	}
}

// sqlsWithWrites reports every statement in which one of the five write
// privileges is a whole privilege token (CREATE VIEW is not CREATE).
func grantHasWrite(sql string) bool {
	head, _, _ := strings.Cut(sql, " ON ")
	head = strings.TrimPrefix(head, "GRANT ")
	for _, tok := range strings.Split(head, ",") {
		switch strings.TrimSpace(tok) {
		case "INSERT", "UPDATE", "CREATE", "ALTER", "INDEX", "ALL PRIVILEGES", "ALL":
			return true
		}
	}
	return false
}

func freezeMarker(t *testing.T, name string) {
	t.Helper()
	dir := t.TempDir()
	prev := dbFreezeSnapshotDir
	dbFreezeSnapshotDir = dir
	t.Cleanup(func() { dbFreezeSnapshotDir = prev })
	if name != "" {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// (g) The phpMyAdmin shadow sync withholds the write set on a frozen
// database, other databases still get ALL, and unfrozen is unchanged.
func TestSyncGrants_FrozenDatabaseGetsNoWritePrivilege(t *testing.T) {
	run := func(t *testing.T) []string {
		sqls := grantExecRecorder(t, "", "")
		raw, _ := json.Marshal(dbMysqladminSyncGrantsParams{PanelUsername: "jq", DBNames: []string{"tenant_db", "other_db"}})
		if _, err := dbMysqladminSyncGrantsHandler(context.Background(), raw); err != nil {
			t.Fatalf("sync: %v", err)
		}
		return sqls()
	}
	t.Run("frozen", func(t *testing.T) {
		freezeMarker(t, "tenant_db")
		var sawFrozen, sawOther bool
		for _, sql := range run(t) {
			if strings.Contains(sql, "`tenant\\_db`.*") {
				sawFrozen = true
				if grantHasWrite(sql) {
					t.Fatalf("frozen db got a write privilege: %s", sql)
				}
			}
			if strings.Contains(sql, "GRANT ALL PRIVILEGES ON `other\\_db`.* TO 'jq_mysqladmin'@'localhost'") {
				sawOther = true
			}
		}
		if !sawFrozen || !sawOther {
			t.Fatalf("frozen granted=%v other granted ALL=%v", sawFrozen, sawOther)
		}
	})
	t.Run("unfrozen", func(t *testing.T) {
		freezeMarker(t, "")
		var got []string
		for _, sql := range run(t) {
			if strings.HasPrefix(sql, "GRANT ") {
				got = append(got, sql)
			}
		}
		want := "GRANT ALL PRIVILEGES ON `tenant\\_db`.* TO 'jq_mysqladmin'@'localhost'; GRANT ALL PRIVILEGES ON `other\\_db`.* TO 'jq_mysqladmin'@'localhost';"
		if len(got) != 1 || got[0] != want {
			t.Fatalf("unfrozen SQL = %q, want %q", got, want)
		}
	})
}

// (h) db_user.grant on a frozen database withholds the write set in every
// form, in one statement; unfrozen is unchanged.
func TestDbUserGrant_FrozenDatabaseWithholdsTheWriteSet(t *testing.T) {
	cases := []struct {
		name string
		p    dbUserGrantParams
		want string // the unfrozen SQL
	}{
		{"ALL", dbUserGrantParams{DBName: "tenant_db", DBUserName: "u1", Privileges: []string{"ALL"}},
			"GRANT ALL PRIVILEGES ON `tenant\\_db`.* TO 'u1'@'localhost'; FLUSH PRIVILEGES"},
		{"rw", dbUserGrantParams{DBName: "tenant_db", DBUserName: "u1", GrantLevel: "rw"},
			"GRANT ALL PRIVILEGES ON `tenant\\_db`.* TO 'u1'@'localhost'; FLUSH PRIVILEGES"},
		{"custom", dbUserGrantParams{DBName: "tenant_db", DBUserName: "u1", Privileges: []string{"SELECT", "INSERT"}},
			"GRANT SELECT,INSERT ON `tenant\\_db`.* TO 'u1'@'localhost'; FLUSH PRIVILEGES"},
	}
	for _, tc := range cases {
		raw, _ := json.Marshal(tc.p)
		t.Run(tc.name+"/unfrozen", func(t *testing.T) {
			freezeMarker(t, "")
			sqls := grantExecRecorder(t, "", "")
			if _, err := dbUserGrantHandler(context.Background(), raw); err != nil {
				t.Fatal(err)
			}
			if got := sqls(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("unfrozen SQL = %q, want %q", got, tc.want)
			}
		})
		t.Run(tc.name+"/frozen", func(t *testing.T) {
			freezeMarker(t, "tenant_db")
			sqls := grantExecRecorder(t, "", "")
			if _, err := dbUserGrantHandler(context.Background(), raw); err != nil {
				t.Fatal(err)
			}
			for _, sql := range sqls() {
				for _, stmt := range strings.Split(sql, ";") {
					if strings.Contains(stmt, "GRANT") && grantHasWrite(strings.TrimSpace(stmt)) {
						t.Fatalf("frozen db got a write privilege: %s", sql)
					}
				}
			}
		})
	}
	t.Run("only writes asked", func(t *testing.T) {
		freezeMarker(t, "tenant_db")
		sqls := grantExecRecorder(t, "", "")
		raw, _ := json.Marshal(dbUserGrantParams{DBName: "tenant_db", DBUserName: "u1", Privileges: []string{"INSERT"}})
		if _, err := dbUserGrantHandler(context.Background(), raw); err != nil {
			t.Fatal(err)
		}
		if len(sqls()) != 0 {
			t.Fatalf("sent %v, want nothing to grant", sqls())
		}
	})
}

func TestDBWrites_IsFrozenRefusesAnInvalidName(t *testing.T) {
	freezeMarker(t, "tenant_db")
	if _, err := dbIsFrozen("../etc/passwd"); err == nil {
		t.Fatal("invalid name accepted")
	}
	if ok, err := dbIsFrozen("tenant_db"); err != nil || !ok {
		t.Fatalf("frozen = %v, %v", ok, err)
	}
	if ok, err := dbIsFrozen("other_db"); err != nil || ok {
		t.Fatalf("other = %v, %v", ok, err)
	}
}

// (f) db.drop removes the marker; db.rename_db moves it.
func TestDBDelete_AndRenameDB_FollowTheMarker(t *testing.T) {
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		var sql string
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-e" {
				sql = args[i+1]
			}
		}
		out := ""
		switch {
		case strings.Contains(sql, "information_schema.schemata WHERE schema_name IN"):
			out = "old_db\n"
		case strings.Contains(sql, "COUNT(*)"):
			out = "0\n"
		case strings.Contains(sql, "default_character_set_name"):
			out = "utf8mb4\tutf8mb4_general_ci\n"
		}
		return exec.CommandContext(ctx, "printf", "%s", out)
	}
	t.Cleanup(func() { execCommandContext = prev })

	freezeMarker(t, "old_db")
	raw, _ := json.Marshal(dbRenameDBParams{OldDB: "old_db", NewDB: "new_db"})
	if _, err := dbRenameDBHandler(context.Background(), raw); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if _, err := os.Stat(dbFreezeSnapshotPath("new_db")); err != nil {
		t.Fatal("marker did not follow the rename")
	}
	if _, err := os.Stat(dbFreezeSnapshotPath("old_db")); !os.IsNotExist(err) {
		t.Fatal("old marker left behind")
	}

	raw, _ = json.Marshal(dbDropParams{DBName: "new_db"})
	if _, err := dbDropHandler(context.Background(), raw); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := os.Stat(dbFreezeSnapshotPath("new_db")); !os.IsNotExist(err) {
		t.Fatal("marker outlived the drop")
	}
}

// A shadow that already holds ALL on a frozen database loses the write set at
// the next sync: a GRANT alone would leave it.
func TestSyncGrants_FrozenDatabaseRevokesWritesTheShadowAlreadyHolds(t *testing.T) {
	freezeMarker(t, "tenant_db")
	rec := newSQLRecorder(t)
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if sql := dashE(args); strings.Contains(sql, "SELECT HEX(Db)") {
			return exec.CommandContext(ctx, "printf", "%s\n", hexUpper(`tenant\_db`))
		}
		return rec.cmd(ctx, name, args)
	}
	t.Cleanup(func() { execCommandContext = prev })
	raw, _ := json.Marshal(dbMysqladminSyncGrantsParams{PanelUsername: "jq", DBNames: []string{"tenant_db"}})
	if _, err := dbMysqladminSyncGrantsHandler(context.Background(), raw); err != nil {
		t.Fatalf("sync: %v", err)
	}
	var revoked, granted bool
	for _, sql := range rec.sqls() {
		revoked = revoked || strings.Contains(sql, "REVOKE INSERT, UPDATE, CREATE, ALTER, INDEX ON `tenant\\_db`.* FROM 'jq_mysqladmin'@'localhost'")
		if strings.HasPrefix(sql, "GRANT ") {
			granted = true
			if grantHasWrite(strings.TrimSuffix(sql, ";")) {
				t.Fatalf("frozen db granted writes: %s", sql)
			}
		}
	}
	if !revoked || !granted {
		t.Fatalf("revoked=%v granted=%v: %v", revoked, granted, rec.sqls())
	}
}

// The freeze covers the phpMyAdmin shadow (<user>_mysqladmin); only
// root and the mysql.* roles stay exempt, no name suffix does.
func TestDBWrites_FreezeRevokesThePhpMyAdminShadow(t *testing.T) {
	fake := &fakeMySQL{
		grantees: []string{
			"'alice'@'localhost'", "'alice_mysqladmin'@'localhost'",
			"'root'@'localhost'", "'mysql.sys'@'localhost'", "'alice_shadowadmin'@'localhost'",
		},
	}
	dbwEnv(t, fake)
	callWritesSet(t, "tenant_db", true)
	const shadowRevoke = "REVOKE INSERT, UPDATE, CREATE, ALTER, INDEX ON `tenant_db`.* FROM 'alice_mysqladmin'@'localhost'"
	const shadowAdminRevoke = "REVOKE INSERT, UPDATE, CREATE, ALTER, INDEX ON `tenant_db`.* FROM 'alice_shadowadmin'@'localhost'"
	var revokedShadow, revokedShadowAdmin bool
	for _, sql := range fake.execd {
		if !strings.HasPrefix(sql, "REVOKE ") {
			continue
		}
		revokedShadow = revokedShadow || sql == shadowRevoke
		revokedShadowAdmin = revokedShadowAdmin || sql == shadowAdminRevoke
		for _, exempt := range []string{"'root'@", "'mysql.sys'@"} {
			if strings.Contains(sql, exempt) {
				t.Fatalf("revoked an exempt account: %s", sql)
			}
		}
	}
	if !revokedShadow {
		t.Fatalf("shadow not revoked, want %q in %v", shadowRevoke, fake.execd)
	}
	if !revokedShadowAdmin {
		t.Fatalf("_shadowadmin name is not exempt, want %q in %v", shadowAdminRevoke, fake.execd)
	}
}

// Restore never grants to the shadow, even when a panel row carries its name.
// The next phpMyAdmin console open runs the shadow sync, which grants ALL.
func TestDBWritesRestore_ShadowGetsNothingEvenWithARow(t *testing.T) {
	fake := &fakeMySQL{
		grantees:   []string{"'alice'@'localhost'", "'alice_mysqladmin'@'localhost'"},
		showGrants: map[string]string{"'alice'@'localhost'": "GRANT SELECT ON `tenant_db`.* TO `alice`@`localhost`", "'alice_mysqladmin'@'localhost'": "GRANT SELECT ON `tenant_db`.* TO `alice_mysqladmin`@`localhost`"},
	}
	dir := dbwEnv(t, fake)
	callWritesSet(t, "tenant_db", true)
	fake.execd = nil
	callWritesRestore(t, "tenant_db", []map[string]string{rwRow("alice"), rwRow("alice_mysqladmin")})
	if got := grantsTo(fake.execd, "'alice'@'localhost'"); len(got) != 1 || !strings.HasPrefix(got[0], writeGrantA) {
		t.Fatalf("alice grants = %v, want the write set", got)
	}
	if got := grantsTo(fake.execd, "'alice_mysqladmin'@'localhost'"); len(got) != 0 {
		t.Fatalf("shadow got %v, want no GRANT", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "tenant_db.json")); !os.IsNotExist(err) {
		t.Fatal("marker kept")
	}
}

func TestDBWritesRestore_ShadowWithoutRowGetsNothing(t *testing.T) {
	fake := &fakeMySQL{
		grantees:   []string{"'alice'@'localhost'", "'alice_mysqladmin'@'localhost'"},
		showGrants: map[string]string{"'alice'@'localhost'": "GRANT SELECT ON `tenant_db`.* TO `alice`@`localhost`", "'alice_mysqladmin'@'localhost'": "GRANT SELECT ON `tenant_db`.* TO `alice_mysqladmin`@`localhost`"},
	}
	dbwEnv(t, fake)
	callWritesSet(t, "tenant_db", true)
	fake.execd = nil
	callWritesRestore(t, "tenant_db", []map[string]string{rwRow("alice")})
	if got := grantsTo(fake.execd, "'alice_mysqladmin'@'localhost'"); len(got) != 0 {
		t.Fatalf("shadow got %v, want no GRANT", got)
	}
}

// With the marker gone the shadow sync grants ALL again: that is how the
// shadow gets its writes back after a restore.
func TestSyncGrants_AfterRestoreGrantsAllAgain(t *testing.T) {
	freezeMarker(t, "")
	sqls := grantExecRecorder(t, "", "")
	raw, _ := json.Marshal(dbMysqladminSyncGrantsParams{PanelUsername: "alice", DBNames: []string{"tenant_db"}})
	if _, err := dbMysqladminSyncGrantsHandler(context.Background(), raw); err != nil {
		t.Fatalf("sync: %v", err)
	}
	const want = "GRANT ALL PRIVILEGES ON `tenant\\_db`.* TO 'alice_mysqladmin'@'localhost'"
	for _, sql := range sqls() {
		if strings.Contains(sql, want) {
			return
		}
	}
	t.Fatalf("no %q in %v", want, sqls())
}
