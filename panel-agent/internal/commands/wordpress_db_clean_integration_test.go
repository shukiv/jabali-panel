//go:build integration

// The WordPress database cleanup on a real MariaDB: the bytes the database
// stores after an apply are exactly the old bytes without the removed
// element, an undo stores exactly the old bytes again, and a column that is
// not utf8mb4 is left alone.
//
//	JABALI_TEST_DATABASE_URL=... go test -tags integration ./panel-agent/internal/commands/ -run WPDBCleanIntegration
//
// The account in the URL needs CREATE, DROP, SELECT, INSERT and UPDATE on its
// database. The test drops and creates wp_options, wp_posts, wp_users and
// wp_usermeta there.

package commands

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type cleanIT struct {
	t      *testing.T
	db     *sql.DB
	dbName string
	root   string
}

// newCleanIT points the cleanup at the test database and makes empty
// WordPress tables with the given character set.
func newCleanIT(t *testing.T, charset string) *cleanIT {
	t.Helper()
	dsn := os.Getenv("JABALI_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("JABALI_TEST_DATABASE_URL not set; skipping integration test")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil || !safeMySQLIdent(cfg.DBName) {
		t.Fatalf("JABALI_TEST_DATABASE_URL: %v (database %q)", err, cfg.DBName)
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	it := &cleanIT{t: t, db: db, dbName: cfg.DBName, root: cleanSetup(t, nil)}
	prev := wpCleanOpen
	wpCleanOpen = func(_ context.Context, name string) (*sql.DB, error) {
		if name != cfg.DBName {
			return nil, fmt.Errorf("the cleanup asked for database %s", name)
		}
		d, err := sql.Open("mysql", dsn)
		if err == nil {
			d.SetMaxOpenConns(1)
		}
		return d, err
	}
	t.Cleanup(func() { wpCleanOpen = prev })
	for _, stmt := range []string{
		"DROP TABLE IF EXISTS wp_options, wp_posts, wp_users, wp_usermeta",
		"CREATE TABLE wp_options (option_id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY, option_name VARCHAR(191) NOT NULL UNIQUE," +
			" option_value LONGTEXT NOT NULL) ENGINE=InnoDB DEFAULT CHARSET=" + charset,
		"CREATE TABLE wp_posts (ID BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY, post_content LONGTEXT NOT NULL," +
			" post_status VARCHAR(20) NOT NULL DEFAULT 'publish') ENGINE=InnoDB DEFAULT CHARSET=" + charset,
		"CREATE TABLE wp_users (ID BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY, user_login VARCHAR(60) NOT NULL DEFAULT '') ENGINE=InnoDB",
		"CREATE TABLE wp_usermeta (umeta_id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY, user_id BIGINT UNSIGNED NOT NULL DEFAULT 0," +
			" meta_key VARCHAR(255), meta_value LONGTEXT) ENGINE=InnoDB",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return it
}

// seed stores raw bytes. The session is not strict, so the server takes
// what it can of a value that is not valid in the column's character set.
func (it *cleanIT) seed(posts map[int]string, options map[string]string) {
	it.t.Helper()
	ctx := context.Background()
	conn, err := it.db.Conn(ctx)
	if err != nil {
		it.t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SET SESSION sql_mode=''"); err != nil {
		it.t.Fatal(err)
	}
	for id, v := range posts {
		if _, err := conn.ExecContext(ctx, "INSERT INTO wp_posts (ID, post_content) VALUES (?, UNHEX(?))", id, hex.EncodeToString([]byte(v))); err != nil {
			it.t.Fatalf("seed post %d: %v", id, err)
		}
	}
	for name, v := range options {
		if _, err := conn.ExecContext(ctx, "INSERT INTO wp_options (option_name, option_value) VALUES (?, UNHEX(?))", name, hex.EncodeToString([]byte(v))); err != nil {
			it.t.Fatalf("seed option %s: %v", name, err)
		}
	}
}

// stored returns the bytes the database holds, by item id of the plan.
func (it *cleanIT) stored() map[string][]byte {
	it.t.Helper()
	out := map[string][]byte{}
	read := func(query string, id func(key string) string) {
		rows, err := it.db.Query(query)
		if err != nil {
			it.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var key, name, h string
			if err := rows.Scan(&key, &name, &h); err != nil {
				it.t.Fatal(err)
			}
			b, err := hex.DecodeString(h)
			if err != nil {
				it.t.Fatal(err)
			}
			if name == "siteurl" || name == "home" {
				key = name
			}
			out[id(key)] = b
		}
		if err := rows.Err(); err != nil {
			it.t.Fatal(err)
		}
	}
	read("SELECT ID, '', HEX(post_content) FROM wp_posts", func(k string) string { return "post:" + k })
	read("SELECT option_id, option_name, HEX(option_value) FROM wp_options", func(k string) string { return "option:" + k })
	return out
}

func (it *cleanIT) plan() agentwire.WPDBCleanPlan {
	it.t.Helper()
	got, err := callWP(it.t, wpDBCleanPlanHandler, agentwire.WPDBCleanPlanParams{OSUser: "tu", DBName: it.dbName, InstallPath: it.root,
		InstallID: cleanInstall, SiteURL: cleanSiteURL, Domain: "example.com"})
	if err != nil {
		it.t.Fatalf("plan: %v", err)
	}
	return got.(agentwire.WPDBCleanPlan)
}

// applyAll names every fix item of the plan; a plan with none is applied
// with "all fixes", which then has nothing to do.
func (it *cleanIT) applyAll(plan agentwire.WPDBCleanPlan) agentwire.WPDBCleanApplyResult {
	it.t.Helper()
	ids := cleanFixIDs(plan)
	got, err := callWP(it.t, wpDBCleanApplyHandler, agentwire.WPDBCleanApplyParams{OSUser: "tu", DBName: it.dbName, InstallPath: it.root,
		InstallID: cleanInstall, PlanID: plan.PlanID, Items: ids, AllFixes: len(ids) == 0})
	if err != nil {
		it.t.Fatalf("apply: %v", err)
	}
	return got.(agentwire.WPDBCleanApplyResult)
}

func TestWPDBCleanIntegration_ByteExactRoundTrip(t *testing.T) {
	it := newCleanIT(t, "utf8mb4")
	it.seed(map[int]string{
		5: "Hi \U0001F600\r\n" + evilScript + "\r\n\U0001F4A9 bye\r\n",
		6: "a\xff\xfe b\r\n" + evilScript + "\r\ntail \xc3(",
		7: "no markup here, only \U0001F600",
		8: "lead\r\n" + evilFrame + "\r\ntail \xc3(",
	}, map[string]string{
		"siteurl":  "https://evil.example/shop/x",
		"home":     cleanSiteURL,
		"widget_x": "\r\n\U0001F600" + evilFrame + "\U0001F600\r\n",
		"packed":   `a:1:{s:1:"x";s:52:"` + evilScript + `";}`,
	})
	seed := it.stored() // what the server really holds, whatever it did with the invalid bytes
	plan := it.plan()
	items := cleanItems(plan)
	if items["post:5"].Action != "fix" || items["option:siteurl"].Action != "fix" {
		t.Fatalf("plan: %+v", plan.Items)
	}
	fixes := 0
	for id, item := range items {
		if item.Action != "fix" {
			if strings.HasPrefix(id, "option:") && !strings.Contains(item.Reason, "PHP-serialized") {
				t.Errorf("%s is manual: %s", id, item.Reason)
			}
			continue
		}
		fixes++
	}
	res := it.applyAll(plan)
	if len(res.Applied) != fixes || len(res.Skipped) != 0 {
		t.Fatalf("apply: %+v, want %d applied", res, fixes)
	}
	after := it.stored()
	for id, old := range seed {
		want := old
		switch {
		case items[id].Action != "fix":
		case id == "option:siteurl":
			want = []byte(cleanSiteURL)
		default:
			want = bytes.ReplaceAll(bytes.ReplaceAll(old, []byte(evilScript), nil), []byte(evilFrame), nil)
			if len(want) == len(old) {
				t.Errorf("%s: planned as a fix, but its seed has no element to remove", id)
			}
		}
		if !bytes.Equal(after[id], want) {
			t.Errorf("%s after the apply:\n got %x\nwant %x", id, after[id], want)
		}
	}
	got, err := callWP(t, wpDBCleanUndoHandler, agentwire.WPDBCleanUndoParams{OSUser: "tu", DBName: it.dbName, InstallPath: it.root,
		InstallID: cleanInstall, RunID: res.RunID})
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	if undo := got.(agentwire.WPDBCleanUndoResult); len(undo.Restored) != fixes || len(undo.Skipped) != 0 {
		t.Fatalf("undo: %+v", undo)
	}
	restored := it.stored()
	for id, old := range seed {
		if !bytes.Equal(restored[id], old) {
			t.Errorf("%s after the undo:\n got %x\nwant %x", id, restored[id], old)
		}
	}
}

// A column in another character set is listed and left alone.
func TestWPDBCleanIntegration_OtherCharacterSetsAreRefused(t *testing.T) {
	for _, charset := range []string{"latin1", "utf8"} {
		t.Run(charset, func(t *testing.T) {
			it := newCleanIT(t, charset)
			it.seed(map[int]string{5: "x" + evilScript + "y"},
				map[string]string{"siteurl": "https://evil.example", "home": "https://evil.example", "widget_x": "w" + evilFrame})
			seed := it.stored()
			plan := it.plan()
			if len(plan.Items) != 4 {
				t.Fatalf("plan: %+v", plan.Items)
			}
			for _, item := range plan.Items {
				if item.Action != "manual" || !strings.Contains(item.Reason, "character set") {
					t.Errorf("%s: %+v, want it manual", item.ID, item)
				}
			}
			if res := it.applyAll(plan); len(res.Applied) != 0 || res.RunID != "" {
				t.Errorf("apply: %+v", res)
			}
			for id, old := range seed {
				if now := it.stored()[id]; !bytes.Equal(now, old) {
					t.Errorf("%s changed: %x", id, now)
				}
			}
		})
	}
}
