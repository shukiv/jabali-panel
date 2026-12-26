package commands

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbshadow"
)

// fakeLimitDB stands in for the two engines: rows is what the read query
// returns, ran is every statement the verb ran after it.
type fakeLimitDB struct {
	mariaRows string // "user\tlimit" lines
	pgRows    string // "role\tlimit" lines
	failOn    string // a statement containing this fails
	ran       []string
	reads     []string
}

func stubConnLimitDB(t *testing.T, f *fakeLimitDB) {
	t.Helper()
	prev := dbConnLimitRun
	dbConnLimitRun = func(_ context.Context, engine, sql string) (string, error) {
		switch {
		case strings.HasPrefix(sql, "SELECT"):
			f.reads = append(f.reads, sql)
			if engine == "postgres" {
				return f.pgRows, nil
			}
			return f.mariaRows, nil
		case f.failOn != "" && strings.Contains(sql, f.failOn):
			return "ERROR", errors.New("exit status 1")
		}
		f.ran = append(f.ran, sql)
		return "", nil
	}
	t.Cleanup(func() { dbConnLimitRun = prev })
}

func callLimits(t *testing.T, p map[string]any) (dbConnLimitsResponse, error) {
	t.Helper()
	raw, _ := json.Marshal(p)
	got, err := dbConnLimitsHandler(context.Background(), raw)
	if err != nil {
		return dbConnLimitsResponse{}, err
	}
	return got.(dbConnLimitsResponse), nil
}

func maria(entries ...any) []map[string]any {
	var out []map[string]any
	for i := 0; i+1 < len(entries); i += 2 {
		out = append(out, map[string]any{"user": entries[i], "limit": entries[i+1]})
	}
	return out
}

func TestConnectionLimits_MismatchGivesOneAlter(t *testing.T) {
	f := &fakeLimitDB{mariaRows: "alice_wp\t0"}
	stubConnLimitDB(t, f)
	resp, err := callLimits(t, map[string]any{"mariadb": maria("alice_wp", 60)})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 1 || f.ran[0] != "ALTER USER 'alice_wp'@'localhost' WITH MAX_USER_CONNECTIONS 60" {
		t.Fatalf("ran %q", f.ran)
	}
	if len(resp.Changed) != 1 || len(resp.Failed) != 0 {
		t.Fatalf("resp %+v", resp)
	}
}

func TestConnectionLimits_MatchGivesNoSQL(t *testing.T) {
	f := &fakeLimitDB{mariaRows: "alice_wp\t60", pgRows: "alice_pg\t25"}
	stubConnLimitDB(t, f)
	resp, err := callLimits(t, map[string]any{"mariadb": maria("alice_wp", 60), "postgres": []map[string]any{{"role": "alice_pg", "limit": 25}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 0 {
		t.Fatalf("ran %q for accounts already at their limit", f.ran)
	}
	if len(resp.Changed) != 0 || len(resp.Skipped) != 2 {
		t.Fatalf("resp %+v", resp)
	}
}

func TestConnectionLimits_MissingAccountSkipped(t *testing.T) {
	f := &fakeLimitDB{} // no rows: no such account
	stubConnLimitDB(t, f)
	resp, err := callLimits(t, map[string]any{"mariadb": maria("ghost_wp", 60), "postgres": []map[string]any{{"role": "ghost_pg", "limit": 25}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 0 || len(resp.Skipped) != 2 {
		t.Fatalf("ran %q resp %+v", f.ran, resp)
	}
}

func TestConnectionLimits_PostgresAlter(t *testing.T) {
	f := &fakeLimitDB{pgRows: "alice_pg\t-1"}
	stubConnLimitDB(t, f)
	if _, err := callLimits(t, map[string]any{"postgres": []map[string]any{{"role": "alice_pg", "limit": 25}}}); err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 1 || f.ran[0] != `ALTER ROLE "alice_pg" CONNECTION LIMIT 25` {
		t.Fatalf("ran %q", f.ran)
	}
}

// A bad entry goes to failed and costs nothing else: the other entries still
// run, so one bad row never stops the converger for every account.
func TestConnectionLimits_BadEntryIsRefusedPerEntry(t *testing.T) {
	for name, bad := range map[string]any{
		"service root":      "root",
		"service jabali":    "jabali",
		"service stalwart":  "jabali-stalwart-ro",
		"service pdns":      "jabali_pdns",
		"service crowdsec":  "crowdsec",
		"service mariadb":   "mariadb.sys",
		"invalid name":      "bad'name",
		"empty name":        "",
		"non-shadow jb_s_":  "jb_s_",
		"shadow with quote": "jb_s_a'b",
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeLimitDB{mariaRows: "alice_wp\t0"}
			stubConnLimitDB(t, f)
			resp, err := callLimits(t, map[string]any{"mariadb": maria(bad, 60, "alice_wp", 60)})
			if err != nil {
				t.Fatalf("whole call refused: %v", err)
			}
			if len(f.ran) != 1 || !strings.Contains(f.ran[0], "'alice_wp'") {
				t.Fatalf("ran %q: want exactly one ALTER, for alice_wp", f.ran)
			}
			if len(resp.Failed) != 1 || !strings.HasPrefix(resp.Failed[0], "mariadb:"+bad.(string)+":") {
				t.Fatalf("failed %q", resp.Failed)
			}
			for _, q := range f.reads {
				if bad.(string) != "" && strings.Contains(q, "'"+bad.(string)+"'") {
					t.Fatalf("refused name reached the read query: %q", q)
				}
			}
		})
	}
}

func TestConnectionLimits_OnlyBadEntriesRunNoSQL(t *testing.T) {
	f := &fakeLimitDB{}
	stubConnLimitDB(t, f)
	resp, err := callLimits(t, map[string]any{"mariadb": maria("root", 60), "postgres": []map[string]any{{"role": "postgres", "limit": 5}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 0 || len(f.reads) != 0 || len(resp.Failed) != 2 {
		t.Fatalf("ran %q reads %q resp %+v", f.ran, f.reads, resp)
	}
}

func TestConnectionLimits_LimitRange(t *testing.T) {
	for _, n := range []int{0, -3, 10001} {
		f := &fakeLimitDB{mariaRows: "alice_wp\t0"}
		stubConnLimitDB(t, f)
		resp, err := callLimits(t, map[string]any{"mariadb": maria("alice_wp", n)})
		if err != nil {
			t.Fatal(err)
		}
		if len(f.ran) != 0 || len(resp.Failed) != 1 {
			t.Fatalf("limit %d: ran %q resp %+v", n, f.ran, resp)
		}
	}
}

// "kratos_x", "stalwartfan" and "jabalidemo_wp" are ordinary tenant names: only
// dbreserve.User refuses, never a prefix of this verb's own.
func TestConnectionLimits_TenantNamesLikeServicesAreAllowed(t *testing.T) {
	f := &fakeLimitDB{mariaRows: "stalwartfan_wp\t0\njabalidemo_wp\t0\nkratos_x\t0"}
	stubConnLimitDB(t, f)
	resp, err := callLimits(t, map[string]any{"mariadb": maria("stalwartfan_wp", 60, "jabalidemo_wp", 60, "kratos_x", 60)})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 3 || len(resp.Failed) != 0 {
		t.Fatalf("ran %q resp %+v", f.ran, resp)
	}
}

// The jb_s_<database> load account is dbreserve's own, and the one name of
// that kind the verb accepts: exactly the shadow-name rule.
func TestConnectionLimits_LoadAccountAllowed(t *testing.T) {
	f := &fakeLimitDB{mariaRows: "jb_s_alice_wp\t0"}
	stubConnLimitDB(t, f)
	resp, err := callLimits(t, map[string]any{"mariadb": maria(scopedShadowUser("alice_wp"), 4)})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 1 || f.ran[0] != "ALTER USER 'jb_s_alice_wp'@'localhost' WITH MAX_USER_CONNECTIONS 4" || len(resp.Failed) != 0 {
		t.Fatalf("ran %q resp %+v", f.ran, resp)
	}
}

func TestConnectionLimits_OneFailureDoesNotStopTheRest(t *testing.T) {
	f := &fakeLimitDB{mariaRows: "a_one\t0\na_two\t0", failOn: "'a_one'"}
	stubConnLimitDB(t, f)
	resp, err := callLimits(t, map[string]any{"mariadb": maria("a_one", 60, "a_two", 60)})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Failed) != 1 || len(resp.Changed) != 1 || len(f.ran) != 1 {
		t.Fatalf("ran %q resp %+v", f.ran, resp)
	}
}

// The ALTER carries the limit and nothing else, so a suspension lock and a
// password stay as they are.
func TestConnectionLimits_AlterCarriesOnlyTheLimit(t *testing.T) {
	for _, s := range []string{mariaLimitAlter("'alice_wp'", 60), pgLimitAlter(`"alice_pg"`, 25)} {
		for _, word := range []string{"IDENTIFIED", "PASSWORD", "ACCOUNT", "LOCK", "UNLOCK"} {
			if strings.Contains(strings.ToUpper(s), word) {
				t.Fatalf("%q carries %s", s, word)
			}
		}
	}
}

// The agent and the panel derive the load account's name from one rule.
func TestConnectionLimits_ShadowNameSameOnBothSides(t *testing.T) {
	for _, db := range []string{"alice_wp", "a", "x-y_1", strings.Repeat("d", 64)} {
		if got, want := scopedShadowUser(db), dbshadow.ScopedLoadUser(db); got != want {
			t.Errorf("scopedShadowUser(%q) = %q, dbshadow = %q", db, got, want)
		}
		if !dbshadow.ScopedLoadName.MatchString(scopedShadowUser(db)) {
			t.Errorf("%q is not a scoped-load name", scopedShadowUser(db))
		}
	}
}

func TestConnectionLimits_ReadQueryBatchesNamesOnce(t *testing.T) {
	f := &fakeLimitDB{}
	stubConnLimitDB(t, f)
	if _, err := callLimits(t, map[string]any{"mariadb": maria("a_one", 60, "a_two", 60)}); err != nil {
		t.Fatal(err)
	}
	if len(f.reads) != 1 || !strings.Contains(f.reads[0], "IN ('a_one','a_two')") || !strings.Contains(f.reads[0], "Host='localhost'") {
		t.Fatalf("reads %q", f.reads)
	}
	if slices.Contains(f.ran, "") {
		t.Fatal("empty statement ran")
	}
}

// A panel username may start with an underscore, so the load account of the
// database _x_shop is jb_s__x_shop; it gets its limit like any other.
func TestConnectionLimits_LoadAccountOfUnderscoreName(t *testing.T) {
	f := &fakeLimitDB{mariaRows: "jb_s__x_shop\t0"}
	stubConnLimitDB(t, f)
	resp, err := callLimits(t, map[string]any{"mariadb": maria("jb_s__x_shop", 4)})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 1 || f.ran[0] != "ALTER USER 'jb_s__x_shop'@'localhost' WITH MAX_USER_CONNECTIONS 4" {
		t.Fatalf("ran %q", f.ran)
	}
	if len(resp.Changed) != 1 || len(resp.Failed) != 0 {
		t.Fatalf("resp %+v", resp)
	}
}
