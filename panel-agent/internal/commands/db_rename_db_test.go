package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// renameDBExec serves the read-only queries db.rename_db makes and sends every
// other statement through the recorder, failing the DROP USER when asked.
func renameDBExec(rec *sqlRecorder, failDropUser bool) func(context.Context, string, ...string) *exec.Cmd {
	return func(ctx context.Context, name string, args ...string) *exec.Cmd {
		sql := dashE(args)
		out := ""
		switch {
		case strings.Contains(sql, "information_schema.schemata WHERE schema_name IN"):
			out = "old_db\n"
		case strings.Contains(sql, "COUNT(*)"):
			out = "0\n"
		case strings.Contains(sql, "default_character_set_name"):
			out = "utf8mb4\tutf8mb4_general_ci\n"
		default:
			if failDropUser {
				return rec.cmd(ctx, name, args, [2]string{"DROP USER", "boom"})
			}
			return rec.cmd(ctx, name, args)
		}
		return exec.CommandContext(ctx, "printf", "%s", out)
	}
}

func renameStatements(rec *sqlRecorder) []string {
	var out []string
	for _, e := range rec.all() {
		out = append(out, e.sql)
	}
	return out
}

func TestRenameDB_DropsOldLoadAccountAfterOldDatabase(t *testing.T) {
	rec := newSQLRecorder(t)
	prev := execCommandContext
	execCommandContext = renameDBExec(rec, false)
	t.Cleanup(func() { execCommandContext = prev })

	raw, _ := json.Marshal(dbRenameDBParams{OldDB: "old_db", NewDB: "new_db"})
	if _, err := dbRenameDBHandler(context.Background(), raw); err != nil {
		t.Fatalf("rename: %v", err)
	}
	dropDB, dropUser := -1, -1
	for i, s := range renameStatements(rec) {
		if strings.Contains(s, "DROP DATABASE `old_db`") {
			dropDB = i
		}
		if strings.Contains(s, "DROP USER IF EXISTS 'jb_s_old_db'@'localhost'") {
			dropUser = i
		}
	}
	if dropUser < 0 {
		t.Fatalf("load account jb_s_old_db not dropped; statements: %v", renameStatements(rec))
	}
	if dropDB < 0 || dropUser < dropDB {
		t.Fatalf("load account dropped before the old database (db=%d user=%d)", dropDB, dropUser)
	}
}

func TestRenameDB_LoadAccountDropFailureDoesNotFailRename(t *testing.T) {
	rec := newSQLRecorder(t)
	prev := execCommandContext
	execCommandContext = renameDBExec(rec, true)
	t.Cleanup(func() { execCommandContext = prev })

	raw, _ := json.Marshal(dbRenameDBParams{OldDB: "old_db", NewDB: "new_db"})
	if _, err := dbRenameDBHandler(context.Background(), raw); err != nil {
		t.Fatalf("rename must succeed when the load account drop fails: %v", err)
	}
}
