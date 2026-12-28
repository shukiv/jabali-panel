package commands

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// ownedDBsExec fakes psql and dropdb: psql answers the hex-encoded database
// names owned by the role named in its SQL, and every dropdb argv is recorded.
type ownedDBsExec struct {
	owned   map[string][]string // role -> database names
	psql    []string            // the SQL of each psql call
	dropdb  [][]string          // argv of each dropdb call
	failFor string              // database name whose dropdb fails
}

func (f *ownedDBsExec) install(t *testing.T) {
	t.Helper()
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		argv := append([]string{name}, args...)
		for _, a := range args {
			if a == "psql" {
				sql := argv[len(argv)-1]
				f.psql = append(f.psql, sql)
				var out strings.Builder
				for role, dbs := range f.owned {
					if strings.Contains(sql, "rolname='"+role+"'") {
						for _, db := range dbs {
							out.WriteString(hex.EncodeToString([]byte(db)) + "\n")
						}
					}
				}
				return exec.CommandContext(ctx, "/bin/sh", "-c", `printf '%s' "$0"`, out.String())
			}
			if a == "dropdb" {
				f.dropdb = append(f.dropdb, argv)
				if argv[len(argv)-1] == f.failFor {
					return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 1")
				}
				return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
			}
		}
		t.Fatalf("unexpected exec %v", argv)
		return nil
	}
	t.Cleanup(func() { execCommandContext = prev })
}

func dropShadowOwned(role string) (any, error) {
	raw, _ := json.Marshal(map[string]any{"role": role})
	return dbPostgresDropShadowOwnedDBsHandler(context.Background(), raw)
}

// Any name a database can have reaches dropdb as exactly one argv element
// after "--", and a database another role owns is never listed or touched.
func TestDropShadowOwnedDBs_EveryNameIsOneArgvElement(t *testing.T) {
	names := []string{"my db", `a"b`, "a\nb", "-rf", "x1"}
	f := &ownedDBsExec{owned: map[string][]string{
		"alice_pgadmin": names,
		"bob_pgadmin":   {"bobs_db"},
	}}
	f.install(t)

	res, err := dropShadowOwned("alice_pgadmin")
	if err != nil {
		t.Fatalf("drop: %v", err)
	}
	if len(f.dropdb) != len(names) {
		t.Fatalf("want %d dropdb calls, got %d: %q", len(names), len(f.dropdb), f.dropdb)
	}
	for i, name := range names {
		want := []string{"sudo", "-u", "postgres", "dropdb", "--force", "--", name}
		if strings.Join(f.dropdb[i], "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("dropdb #%d argv = %q, want %q", i, f.dropdb[i], want)
		}
	}
	if got := res.(dbPostgresDropShadowOwnedResponse).Dropped; strings.Join(got, "\x00") != strings.Join(names, "\x00") {
		t.Fatalf("dropped = %q, want %q", got, names)
	}
	if len(f.psql) != 1 || !strings.Contains(f.psql[0], "datdba=(SELECT oid FROM pg_roles WHERE rolname='alice_pgadmin')") ||
		!strings.Contains(f.psql[0], "NOT datistemplate") || !strings.Contains(f.psql[0], "encode(convert_to(datname,'UTF8'),'hex')") {
		t.Fatalf("list SQL = %q", f.psql)
	}
	for _, c := range f.dropdb {
		if c[len(c)-1] == "bobs_db" {
			t.Fatal("another role's database was dropped")
		}
	}
}

// A reserved name is refused into the failed list and never dropped; the rest
// still are, and the call fails so the account delete stops.
func TestDropShadowOwnedDBs_ReservedAndFailedNamesAbort(t *testing.T) {
	f := &ownedDBsExec{owned: map[string][]string{"alice_pgadmin": {"jabali_panel", "x1", "x2"}}, failFor: "x2"}
	f.install(t)

	_, err := dropShadowOwned("alice_pgadmin")
	ae, ok := err.(*agentwire.AgentError)
	if !ok || ae.Code != agentwire.CodeInternal || !strings.Contains(ae.Message, `"jabali_panel"`) || !strings.Contains(ae.Message, `"x2"`) {
		t.Fatalf("err = %v, want internal error naming both", err)
	}
	for _, c := range f.dropdb {
		if c[len(c)-1] == "jabali_panel" {
			t.Fatal("a reserved database reached dropdb")
		}
	}
}

// Only the Adminer sign-in role is accepted; anything else is refused with no
// exec at all.
func TestDropShadowOwnedDBs_BadRoleRunsNothing(t *testing.T) {
	for _, role := range []string{"", "alice", "alice_pgadmin;x", "bad name_pgadmin", "al'ice_pgadmin", "postgres", "jabali_pgadmin", "alice_mysqladmin"} {
		t.Run(role, func(t *testing.T) {
			ran := recordExec(t)
			_, err := dropShadowOwned(role)
			if pgAgentCode(err) != agentwire.CodeInvalidArgument {
				t.Fatalf("err = %v, want invalid_argument", err)
			}
			if len(*ran) != 0 {
				t.Fatalf("refused role still ran %v", *ran)
			}
		})
	}
}
