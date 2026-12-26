package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// The panel's helper accounts end in _mysqladmin, _pgadmin or _shadowadmin.
// A new account may not take such a name, but the helpers themselves must stay
// droppable and lockable.

const helperSuffixRefusal = "refused: names ending in _mysqladmin, _pgadmin or _shadowadmin are reserved for the panel"

func TestDBUserCreate_RefusesHelperSuffixes(t *testing.T) {
	for _, name := range []string{"bob_mysqladmin", "bob_shadowadmin", "bob_pgadmin"} {
		t.Run(name, func(t *testing.T) {
			execs := recordSQLExecs(t)
			raw, _ := json.Marshal(map[string]any{"db_user_name": name, "password": "Secret123!x"})
			_, err := dbUserCreateHandler(context.Background(), raw)
			ae, ok := err.(*agentwire.AgentError)
			if !ok || ae.Code != agentwire.CodeInvalidArgument || ae.Message != helperSuffixRefusal {
				t.Fatalf("err = %v, want invalid_argument %q", err, helperSuffixRefusal)
			}
			if n := len(execs()); n != 0 {
				t.Fatalf("%d statements ran for a refused name", n)
			}
		})
	}
}

func TestDBPgCreateRole_RefusesHelperSuffixes(t *testing.T) {
	for _, name := range []string{"bob_pgadmin", "bob_mysqladmin", "bob_shadowadmin"} {
		t.Run(name, func(t *testing.T) {
			_, calls := stubPsqlScript(t, "", 0)
			err := pgCreateRole(t, map[string]any{"role": name, "password": "Secret123x"})
			if pgAgentCode(err) != agentwire.CodeInvalidArgument || !strings.Contains(err.Error(), helperSuffixRefusal) {
				t.Fatalf("err = %v, want invalid_argument %q", err, helperSuffixRefusal)
			}
			if len(*calls) != 0 {
				t.Fatalf("psql ran for a refused name: %v", *calls)
			}
		})
	}
}

// Guard: the cleanup of an existing helper account and the suspension lock
// still accept the names.
func TestDBUserDrop_StillAcceptsAHelperAccount(t *testing.T) {
	recordSQLExecs(t)
	raw, _ := json.Marshal(map[string]any{"db_user_name": "bob_mysqladmin"})
	if _, err := dbUserDropHandler(context.Background(), raw); err != nil {
		t.Fatalf("drop: %v", err)
	}
}

func TestDBAccountsLock_StillAcceptsAHelperAccount(t *testing.T) {
	captureHoldExec(t)
	if _, err := dbLock(t, map[string]any{"engine": "mariadb", "accounts": []string{"bob_mysqladmin"}, "lock": true}); err != nil {
		t.Fatalf("lock: %v", err)
	}
}
