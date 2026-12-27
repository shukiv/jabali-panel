package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// Every database verb refuses this server's own databases and accounts,
// not just create/drop/grant. A refused call runs nothing.
func TestDBVerbs_ReservedNamesRefusedOnEveryVerb(t *testing.T) {
	type call struct {
		name    string
		handler func(context.Context, json.RawMessage) (any, error)
		params  map[string]any
	}
	var calls []call
	for _, db := range []string{"mysql", "information_schema", "jabali", "jabali_panel", "JABALI_kratos"} {
		calls = append(calls,
			call{"db.restore " + db, dbRestoreHandler, map[string]any{"db_name": db, "path": "/var/lib/jabali/restore/x.sql", "reset_before_restore": true}},
			call{"db.backup " + db, dbBackupHandler, map[string]any{"db_name": db, "path": "/var/lib/jabali-uploads/x.sql"}},
			call{"db.rename_db from " + db, dbRenameDBHandler, map[string]any{"old_db": db, "new_db": "alice_wp"}},
			call{"db.rename_db to " + db, dbRenameDBHandler, map[string]any{"old_db": "alice_wp", "new_db": db}},
		)
	}
	for _, u := range []string{"root", "mysql", "jabali", "jabali_panel", "jb_s_alice_wp"} {
		calls = append(calls,
			call{"db.rename_user from " + u, dbRenameUserHandler, map[string]any{"old_name": u, "new_name": "alice_u"}},
			call{"db.rename_user to " + u, dbRenameUserHandler, map[string]any{"old_name": "alice_u", "new_name": u}},
		)
	}
	for _, n := range []string{"alice_mysqladmin", "alice_pgadmin", "alice_shadowadmin"} {
		calls = append(calls, call{"db.rename_user to " + n, dbRenameUserHandler, map[string]any{"old_name": "alice_u", "new_name": n}})
	}
	// A shadow rename that names another account than the new prefix's own.
	calls = append(calls, call{"db.rename_user shadow onto another name", dbRenameUserHandler, map[string]any{
		"old_name": "alice_mysqladmin", "new_name": "carol_mysqladmin", "old_prefix": "alice", "new_prefix": "bob"}})
	// A plain account renamed onto a helper name, with prefixes set.
	calls = append(calls, call{"db.rename_user plain account onto a shadow name", dbRenameUserHandler, map[string]any{
		"old_name": "alice_u", "new_name": "bob_mysqladmin", "old_prefix": "alice", "new_prefix": "bob"}})
	for _, db := range []string{"postgres", "template0", "template1", "jabali", "jabali_panel"} {
		calls = append(calls,
			call{"db.postgres.drop_db " + db, dbPgDropHandler, map[string]any{"db_name": db}},
			call{"db.postgres.grant on " + db, dbPgGrantHandler, map[string]any{"db_name": db, "role": "alice_u"}},
		)
	}
	for _, r := range []string{"postgres", "jabali", "jabali_panel", "jb_s_alice_wp"} {
		calls = append(calls,
			call{"db.postgres.drop_role " + r, dbPgDropRoleHandler, map[string]any{"role": r}},
			call{"db.postgres.grant to " + r, dbPgGrantHandler, map[string]any{"db_name": "alice_pg", "role": r}},
			call{"db.postgres.create_role " + r, dbPgCreateRoleHandler, map[string]any{"role": r, "password": "Secret123x"}},
			call{"db.postgres.create_role (create_only) " + r, dbPgCreateRoleHandler, map[string]any{"role": r, "password": "Secret123x", "create_only": true}},
		)
	}
	for _, c := range calls {
		t.Run(c.name, func(t *testing.T) {
			ran := recordExec(t)
			raw, _ := json.Marshal(c.params)
			_, err := c.handler(context.Background(), raw)
			if pgAgentCode(err) != agentwire.CodeInvalidArgument {
				t.Fatalf("want an invalid-argument refusal, got %v", err)
			}
			if len(*ran) != 0 {
				t.Fatalf("refused call still ran %v", *ran)
			}
		})
	}
}

// The panel's own shadow rename (phpMyAdmin account follows a username
// rename) still works, as do ordinary names that merely start like a reserved
// one.
func TestDBRenameUser_ShadowRenameAndOrdinaryNamesStillWork(t *testing.T) {
	for name, params := range map[string]map[string]any{
		"shadow": {"old_name": "alice_mysqladmin", "new_name": "bob_mysqladmin", "old_prefix": "alice", "new_prefix": "bob"},
		"user":   {"old_name": "alice_u", "new_name": "bob_u"},
		"close":  {"old_name": "jabalidemo_u", "new_name": "rootkit_u"},
	} {
		t.Run(name, func(t *testing.T) {
			recordSQLExecs(t)
			raw, _ := json.Marshal(params)
			if _, err := dbRenameUserHandler(context.Background(), raw); err != nil {
				t.Fatalf("rename_user: %v", err)
			}
		})
	}
	for name, params := range map[string]map[string]any{
		"restore": {"db_name": "alice_wp", "path": "/nonexistent/x.sql"},
	} {
		t.Run(name+" passes the guard", func(t *testing.T) {
			recordExec(t)
			raw, _ := json.Marshal(params)
			_, err := dbRestoreHandler(context.Background(), raw)
			if err != nil && strings.Contains(err.Error(), "is one of this server's own databases") {
				t.Fatalf("an ordinary name was refused: %v", err)
			}
		})
	}
}

// create_role without create_only changes an existing role's password. A role
// with server-wide rights is refused, and the refusal comes before the ALTER.
func TestDBPgCreateRole_PlainPathRefusesAPrivilegedRole(t *testing.T) {
	stdin, _ := stubPsqlScript(t, "ERROR:  "+pgRolePrivilegedMarker+"\n", 1)
	err := pgCreateRole(t, map[string]any{"role": "alice_admin", "password": "Secret123x"})
	if pgAgentCode(err) != agentwire.CodePermissionDenied {
		t.Fatalf("got %v, want permission_denied", err)
	}
	s := readScript(t, stdin)
	check := strings.Index(s, "RAISE EXCEPTION '"+pgRolePrivilegedMarker+"'")
	alter := strings.Index(s, `ALTER ROLE "alice_admin" WITH PASSWORD`)
	if check < 0 || alter < 0 || check > alter {
		t.Fatalf("the privileged-role check must come before the ALTER:\n%s", s)
	}
	for _, col := range []string{"rolsuper", "rolcreaterole", "rolreplication", "rolbypassrls"} {
		if !strings.Contains(s, col) {
			t.Fatalf("check misses %s:\n%s", col, s)
		}
	}
}
