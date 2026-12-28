package commands

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// The Adminer sign-in role cannot create databases: creating one is a panel
// action (package limit, name prefix, panel lists).
func TestShadowadminEnsure_RoleHasNoCreatedb(t *testing.T) {
	stdin, _ := stubPsqlScript(t, "", 0)
	if _, err := dbPostgresShadowadminEnsureHandler(context.Background(),
		json.RawMessage(`{"panel_username":"alice"}`)); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	sql := readScript(t, stdin)
	for _, want := range []string{
		`CREATE ROLE "alice_pgadmin" LOGIN NOCREATEDB PASSWORD`,
		`ALTER ROLE "alice_pgadmin" WITH LOGIN NOCREATEDB PASSWORD`,
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("SQL missing %q:\n%s", want, sql)
		}
	}
	if bare := regexp.MustCompile(`(^|[^O])CREATEDB`); bare.MatchString(sql) {
		t.Fatalf("SQL grants CREATEDB:\n%s", sql)
	}
}
