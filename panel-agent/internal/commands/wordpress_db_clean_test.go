package commands

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const (
	cleanInstall = "01ARZ3NDEKTSV4RRFFQ69G5FAA"
	cleanSiteURL = "https://example.com/blog"
	cleanPost5   = "Hello \U0001F600\r\n" + evilScript + "\r\nbye"
	cleanPost7   = "t\x1b[2J" + evilScript
)

// cleanSetup lays out a WordPress install, points the cleanup's storage at a
// temp directory, and fails the test if the cleanup starts any program: all
// its SQL goes through the connection wpCleanOpen returns.
func cleanSetup(t *testing.T, files map[string]string) string {
	t.Helper()
	if files == nil {
		files = map[string]string{}
	}
	if _, ok := files["wp-config.php"]; !ok {
		files["wp-config.php"] = dbScanConfig
	}
	root := repairSetup(t, files)
	prevRoot, prevRun, prevTotal, prevNow, prevExec := wpCleanRoot, wpCleanMaxRunBytes, wpCleanMaxTotalBytes, wpCleanNow, execCommandContext
	wpCleanRoot = filepath.Join(t.TempDir(), "wp-cleanup")
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		t.Errorf("the cleanup started a program: %s %v", name, args)
		return exec.CommandContext(ctx, "false")
	}
	t.Cleanup(func() {
		wpCleanRoot, wpCleanMaxRunBytes, wpCleanMaxTotalBytes, wpCleanNow, execCommandContext = prevRoot, prevRun, prevTotal, prevNow, prevExec
	})
	return root
}

// cleanDBs scripts one database per connection the handlers open, in order.
// Every scripted statement must run, and nothing else may.
func cleanDBs(t *testing.T, scripts ...func(sqlmock.Sqlmock)) {
	t.Helper()
	prev := wpCleanOpen
	var mocks []sqlmock.Sqlmock
	wpCleanOpen = func(context.Context, string) (*sql.DB, error) {
		if len(mocks) >= len(scripts) {
			t.Errorf("unexpected database connection %d", len(mocks)+1)
			return nil, errors.New("no scripted database")
		}
		db, m, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		scripts[len(mocks)](m)
		mocks = append(mocks, m)
		return db, nil
	}
	t.Cleanup(func() {
		wpCleanOpen = prev
		for i, m := range mocks {
			if err := m.ExpectationsWereMet(); err != nil {
				t.Errorf("database connection %d: %v", i+1, err)
			}
		}
		if len(mocks) != len(scripts) {
			t.Errorf("%d of %d scripted database connections were opened", len(mocks), len(scripts))
		}
	})
}

func hx(s string) string { return strings.ToUpper(hex.EncodeToString([]byte(s))) }

// expOpen scripts what every connection starts with: the limits, the
// transaction, the table check.
func expOpen(m sqlmock.Sqlmock, engine string) {
	m.ExpectExec("^" + regexp.QuoteMeta(wpCleanSessionSQL) + "$").WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectBegin()
	rows := sqlmock.NewRows([]string{"n", "t", "e"})
	for _, tb := range []string{"options", "posts", "users", "usermeta"} {
		rows.AddRow("wp_"+tb, "BASE TABLE", engine)
	}
	m.ExpectQuery(`information_schema\.TABLES WHERE TABLE_SCHEMA=DATABASE\(\) AND TABLE_NAME IN`).WillReturnRows(rows)
}

func cleanSQLColumn(kind string) (table, pk, column string) { return wpCleanColumn("wp_", kind) }

// expLock scripts the locking read of one row.
func expLock(m sqlmock.Sqlmock, kind, id, current string) {
	table, pk, column := cleanSQLColumn(kind)
	m.ExpectQuery(regexp.QuoteMeta("SELECT HEX(`" + column + "`) FROM `" + table + "` USE INDEX FOR ORDER BY (PRIMARY) WHERE `" + pk + "`=? FOR UPDATE")).
		WithArgs(id).WillReturnRows(sqlmock.NewRows([]string{"h"}).AddRow(hx(current)))
}

// expWrite scripts the write of one row and the read that checks it. stored
// is what the database then holds.
func expWrite(m sqlmock.Sqlmock, kind, id string, val driver.Value, stored string) {
	table, pk, column := cleanSQLColumn(kind)
	m.ExpectExec(regexp.QuoteMeta("UPDATE `"+table+"` SET `"+column+"`=UNHEX(?) WHERE `"+pk+"`=?")).
		WithArgs(val, id).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery(regexp.QuoteMeta("SELECT HEX(`"+column+"`) FROM `"+table+"` USE INDEX FOR ORDER BY (PRIMARY) WHERE `"+pk+"`=?") + "$").
		WithArgs(id).WillReturnRows(sqlmock.NewRows([]string{"h"}).AddRow(hx(stored)))
}

func lowerHex(s string) string { return hex.EncodeToString([]byte(s)) }

// cleanSeed is a small site's database for the plan's reads.
type cleanSeed struct {
	engine, charset string // InnoDB and utf8mb4 when empty
	blogs           int
	siteurl, home   string
	options, posts  map[string]string // primary key -> value
}

func (s cleanSeed) rows(m sqlmock.Sqlmock, kind string, values map[string]string) {
	table, pk, column := cleanSQLColumn(kind)
	var ids []string
	for id := range values {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	found := map[string]bool{}
	for _, p := range wpDBPatterns {
		rows := sqlmock.NewRows([]string{"id"})
		for _, id := range ids {
			if p.rx.MatchString(values[id]) {
				rows.AddRow(id)
				found[id] = true
			}
		}
		m.ExpectQuery(regexp.QuoteMeta("SELECT `"+pk+"` FROM `"+table+"` USE INDEX FOR ORDER BY (PRIMARY) WHERE `"+column+"` LIKE ? AND `"+column+"` REGEXP ?")).
			WithArgs(p.like, p.re).WillReturnRows(rows)
	}
	for _, id := range ids {
		if found[id] {
			m.ExpectQuery(regexp.QuoteMeta("SELECT LENGTH(`"+column+"`),IF(LENGTH(`"+column+"`)>?,NULL,HEX(`"+column+"`)) FROM `"+table+"` USE INDEX FOR ORDER BY (PRIMARY) WHERE `"+pk+"`=?")).
				WithArgs(int64(wpCleanMaxValueBytes), id).
				WillReturnRows(sqlmock.NewRows([]string{"l", "h"}).AddRow(len(values[id]), hx(values[id])))
		}
	}
}

// plan scripts the plan's connection: read-only, never committed.
func (s cleanSeed) plan(m sqlmock.Sqlmock) {
	m.MatchExpectationsInOrder(false)
	engine, charset := s.engine, s.charset
	if engine == "" {
		engine = "InnoDB"
	}
	if charset == "" {
		charset = "utf8mb4"
	}
	expOpen(m, engine)
	for _, kind := range []string{"post", "option"} {
		table, _, column := cleanSQLColumn(kind)
		m.ExpectQuery("CHARACTER_SET_NAME").WithArgs(table, column).WillReturnRows(sqlmock.NewRows([]string{"c"}).AddRow(charset))
	}
	m.ExpectQuery(`COUNT\(\*\) FROM information_schema\.TABLES`).WithArgs("wp_blogs").
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(s.blogs))
	m.ExpectQuery(regexp.QuoteMeta("FROM `wp_options` USE INDEX FOR ORDER BY (PRIMARY) WHERE option_name IN ('siteurl','home')")).
		WillReturnRows(sqlmock.NewRows([]string{"id", "n", "l", "h"}).
			AddRow("1", "siteurl", len(s.siteurl), hx(s.siteurl)).AddRow("2", "home", len(s.home), hx(s.home)))
	s.rows(m, "option", s.options)
	s.rows(m, "post", s.posts)
	m.ExpectRollback()
}

// cleanSite is the seed most tests use: home points elsewhere, two options
// and three posts match the scan's patterns.
func cleanSite() cleanSeed {
	return cleanSeed{siteurl: cleanSiteURL, home: "https://evil.example/shop/x",
		options: map[string]string{
			"8": "<p>w</p>" + evilFrame,
			"9": `a:1:{s:1:"x";s:52:"` + evilScript + `";}`,
		},
		posts: map[string]string{
			"5": cleanPost5,
			"6": `<script>eval(atob("eA=="))</script>`,
			"7": cleanPost7,
		}}
}

// cleanQuiet is a database with nothing to plan.
func cleanQuiet() cleanSeed { return cleanSeed{siteurl: cleanSiteURL, home: cleanSiteURL} }

func cleanPlanParams(root string) agentwire.WPDBCleanPlanParams {
	return agentwire.WPDBCleanPlanParams{OSUser: "tu", DBName: "tu_wp", InstallPath: root, InstallID: cleanInstall,
		SiteURL: cleanSiteURL, Domain: "example.com"}
}

func cleanPlan(t *testing.T, root string) agentwire.WPDBCleanPlan {
	t.Helper()
	got, err := callWP(t, wpDBCleanPlanHandler, cleanPlanParams(root))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return got.(agentwire.WPDBCleanPlan)
}

func cleanApply(t *testing.T, root, planID string, items []string, all bool) (agentwire.WPDBCleanApplyResult, error) {
	t.Helper()
	got, err := callWP(t, wpDBCleanApplyHandler, agentwire.WPDBCleanApplyParams{OSUser: "tu", DBName: "tu_wp", InstallPath: root,
		InstallID: cleanInstall, PlanID: planID, Items: items, AllFixes: all})
	if err != nil {
		return agentwire.WPDBCleanApplyResult{}, err
	}
	return got.(agentwire.WPDBCleanApplyResult), nil
}

func cleanApplyHosts(t *testing.T, root, planID string, hosts ...string) (agentwire.WPDBCleanApplyResult, error) {
	t.Helper()
	got, err := callWP(t, wpDBCleanApplyHandler, agentwire.WPDBCleanApplyParams{OSUser: "tu", DBName: "tu_wp", InstallPath: root,
		InstallID: cleanInstall, PlanID: planID, Hosts: hosts})
	if err != nil {
		return agentwire.WPDBCleanApplyResult{}, err
	}
	return got.(agentwire.WPDBCleanApplyResult), nil
}

// cleanFixIDs is every fix item of the plan but the must-use plugin files.
func cleanFixIDs(p agentwire.WPDBCleanPlan) []string {
	var ids []string
	for _, it := range p.Items {
		if it.Action == agentwire.WPDBCleanActionFix && it.Kind != agentwire.WPDBCleanKindMUPlugin {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

func cleanUndo(t *testing.T, root, runID string) (agentwire.WPDBCleanUndoResult, error) {
	t.Helper()
	got, err := callWP(t, wpDBCleanUndoHandler, agentwire.WPDBCleanUndoParams{OSUser: "tu", DBName: "tu_wp", InstallPath: root,
		InstallID: cleanInstall, RunID: runID})
	if err != nil {
		return agentwire.WPDBCleanUndoResult{}, err
	}
	return got.(agentwire.WPDBCleanUndoResult), nil
}

func cleanItems(p agentwire.WPDBCleanPlan) map[string]agentwire.WPDBCleanItem {
	out := map[string]agentwire.WPDBCleanItem{}
	for _, it := range p.Items {
		out[it.ID] = it
	}
	return out
}

func cleanCode(err error) string {
	var ae *agentwire.AgentError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

// cleanRuns lists the run and plan directories of the install.
func cleanRuns(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(wpCleanRoot, cleanInstall))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestWPDBCleanPlan_Items(t *testing.T) {
	root := cleanSetup(t, map[string]string{"wp-content/mu-plugins/loader.php": "<?php\n", "wp-content/mu-plugins/notes.txt": "x"})
	seed := cleanSite()
	marker := "END-OF-A-LONG-POST"
	seed.posts["5"] = cleanPost5 + strings.Repeat("filler ", 2000) + marker
	cleanDBs(t, seed.plan)
	plan := cleanPlan(t, root)
	if !ulidRE.MatchString(plan.PlanID) || plan.Truncated || plan.CreatedAt.IsZero() {
		t.Errorf("plan header: %+v", plan)
	}
	items := cleanItems(plan)
	want := map[string][2]string{ // id -> kind, action
		"option:home":   {"site_url", "fix"},
		"option:8":      {"option", "fix"},
		"option:9":      {"option", "manual"},
		"post:5":        {"post", "fix"},
		"post:6":        {"post", "manual"},
		"post:7":        {"post", "fix"},
		"mu:loader.php": {"mu_plugin", "fix"},
	}
	if len(items) != len(want) {
		t.Errorf("plan has %d items, want %d: %+v", len(items), len(want), plan.Items)
	}
	for id, w := range want {
		if it := items[id]; it.Kind != w[0] || it.Action != w[1] {
			t.Errorf("%s: kind %q action %q, want %v (%+v)", id, it.Kind, it.Action, w, it)
		}
	}
	// siteurl already is the site's address: only home is planned, and its
	// new value is the address passed in, nothing of the old one.
	home := items["option:home"]
	if home.Table != "wp_options" || home.RowID != "2" || home.Column != "option_value" ||
		home.OldExcerpt != "https://evil.example/shop/x" || home.NewExcerpt != cleanSiteURL {
		t.Errorf("home: %+v", home)
	}
	if p5 := items["post:5"]; !strings.Contains(p5.OldExcerpt, "cdn.bad.example") || strings.Contains(p5.NewExcerpt, "bad.example") ||
		!strings.Contains(p5.NewExcerpt, "bye") || !strings.Contains(p5.Reason, "removes 1") {
		t.Errorf("post:5: %+v", p5)
	}
	if strings.ContainsAny(items["post:7"].OldExcerpt, "\x1b") {
		t.Errorf("a control character in an excerpt: %q", items["post:7"].OldExcerpt)
	}
	if r := items["option:9"].Reason; !strings.Contains(r, "PHP-serialized") {
		t.Errorf("option:9 reason %q", r)
	}
	if r := items["post:6"].Reason; !strings.Contains(r, "eval(") || !strings.Contains(r, "no external script") {
		t.Errorf("post:6 reason %q", r)
	}

	// The plan is stored root-only, and holds excerpts and checksums, not values.
	dir := filepath.Join(wpCleanRoot, cleanInstall, plan.PlanID)
	for p, mode := range map[string]os.FileMode{wpCleanRoot: 0o700, filepath.Join(wpCleanRoot, cleanInstall): 0o700, dir: 0o700,
		filepath.Join(dir, "plan.json"): 0o600} {
		st, err := os.Lstat(p)
		if err != nil || st.Mode().Perm() != mode {
			t.Errorf("%s: mode %v err %v, want %v", p, st.Mode().Perm(), err, mode)
		}
	}
	stored, err := os.ReadFile(filepath.Join(dir, "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), marker) {
		t.Error("plan.json holds a whole post")
	}
	if !strings.Contains(string(stored), wpCleanSHA([]byte(seed.posts["5"]))) {
		t.Error("plan.json has no checksum of the old value")
	}
}

func TestWPDBCleanPlan_SiteURLListOnly(t *testing.T) {
	cases := map[string]struct {
		config string
		blogs  int
		want   string
	}{
		"WP_HOME defined":    {dbScanConfig + "define( 'WP_HOME', 'https://example.com' );\n", 0, "WP_HOME"},
		"WP_SITEURL defined": {dbScanConfig + "define(\"WP_SITEURL\", 'https://example.com');\n", 0, "WP_SITEURL"},
		"multisite constant": {dbScanConfig + "define( 'MULTISITE', true );\n", 0, "multisite"},
		"multisite table":    {dbScanConfig, 1, "multisite"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := cleanSetup(t, map[string]string{"wp-config.php": c.config})
			seed := cleanSeed{siteurl: "http://evil.example", home: "http://evil.example", blogs: c.blogs}
			cleanDBs(t, seed.plan)
			items := cleanItems(cleanPlan(t, root))
			for _, id := range []string{"option:siteurl", "option:home"} {
				if it := items[id]; it.Action != "manual" || !strings.Contains(it.Reason, c.want) || it.NewExcerpt != "" {
					t.Errorf("%s: %+v, want it manual with %q", id, it, c.want)
				}
			}
		})
	}
}

// Both addresses are set when either points elsewhere, to exactly the
// address passed in.
func TestWPDBClean_SiteURLSetsBoth(t *testing.T) {
	root := cleanSetup(t, nil)
	seed := cleanSeed{siteurl: "https://www.example.com/old/path", home: "https://evil.example/shop/x"}
	cleanDBs(t, seed.plan, func(m sqlmock.Sqlmock) {
		expOpen(m, "InnoDB")
		expLock(m, "site_url", "1", seed.siteurl)
		expLock(m, "site_url", "2", seed.home)
		expWrite(m, "site_url", "1", lowerHex(cleanSiteURL), cleanSiteURL)
		expWrite(m, "site_url", "2", lowerHex(cleanSiteURL), cleanSiteURL)
		m.ExpectCommit()
	})
	plan := cleanPlan(t, root)
	for id, it := range cleanItems(plan) {
		if it.Action != "fix" || it.NewExcerpt != cleanSiteURL || strings.Contains(it.NewExcerpt, "shop") || strings.Contains(it.NewExcerpt, "old") {
			t.Errorf("%s: %+v", id, it)
		}
	}
	res, err := cleanApply(t, root, plan.PlanID, nil, true)
	if err != nil || len(res.Applied) != 2 {
		t.Fatalf("apply: %+v %v", res, err)
	}
}

func TestWPDBCleanPlan_TablesTheCleanupDoesNotEdit(t *testing.T) {
	for name, seed := range map[string]cleanSeed{
		"latin1":  {charset: "latin1"},
		"utf8mb3": {charset: "utf8mb3"},
		"MyISAM":  {engine: "MyISAM"},
	} {
		t.Run(name, func(t *testing.T) {
			root := cleanSetup(t, nil)
			seed.siteurl, seed.home = "http://evil.example", cleanSiteURL
			seed.posts, seed.options = map[string]string{"5": cleanPost5}, map[string]string{"8": evilFrame}
			cleanDBs(t, seed.plan)
			plan := cleanPlan(t, root)
			if len(plan.Items) != 3 {
				t.Fatalf("items: %+v", plan.Items)
			}
			for _, it := range plan.Items {
				if it.Action != "manual" || !(strings.Contains(it.Reason, "character set is "+seed.charset) ||
					strings.Contains(it.Reason, "storage engine "+seed.engine)) {
					t.Errorf("%s: %+v, want it manual", it.ID, it)
				}
			}
			// Nothing in it can be applied.
			if _, err := cleanApply(t, root, plan.PlanID, []string{"post:5"}, false); cleanCode(err) != agentwire.CodeInvalidArgument {
				t.Errorf("apply of a manual item: %v", err)
			}
		})
	}
}

func TestWPDBCleanPlan_Cap(t *testing.T) {
	pl := &wpCleanPlanner{plan: &wpCleanStoredPlan{Rows: map[string]wpCleanRow{}}}
	for i := 0; i < wpCleanMaxItems+5; i++ {
		pl.add(agentwire.WPDBCleanItem{ID: "post:" + strings.Repeat("1", i%7+1)}, nil)
	}
	if len(pl.plan.Items) != wpCleanMaxItems || !pl.plan.Truncated {
		t.Errorf("%d items, truncated %v", len(pl.plan.Items), pl.plan.Truncated)
	}
}

// savedFirst is the value of an UPDATE: when the statement runs, the old
// bytes and the record of the run must already be on disk.
type savedFirst struct {
	t        *testing.T
	val, old string
}

func (a savedFirst) Match(v driver.Value) bool {
	if s, _ := v.(string); s != lowerHex(a.val) {
		return false
	}
	for _, dir := range cleanRuns(a.t) {
		base := filepath.Join(wpCleanRoot, cleanInstall, dir)
		if _, err := os.Stat(filepath.Join(base, "run.json")); err != nil {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(base, "files"))
		for _, f := range files {
			if b, _ := os.ReadFile(filepath.Join(base, "files", f.Name())); string(b) == a.old {
				return true
			}
		}
	}
	a.t.Error("a value was written before its old bytes were saved")
	return false
}

func TestWPDBClean_ApplyThenUndo(t *testing.T) {
	root := cleanSetup(t, map[string]string{"wp-content/mu-plugins/loader.php": "<?php\n"})
	seed := cleanSite()
	olds := map[[2]string]string{{"site_url", "2"}: seed.home, {"option", "8"}: seed.options["8"], {"post", "5"}: cleanPost5, {"post", "7"}: cleanPost7}
	news := map[[2]string]string{{"site_url", "2"}: cleanSiteURL, {"option", "8"}: "<p>w</p>", {"post", "5"}: "Hello \U0001F600\r\n\r\nbye", {"post", "7"}: "t\x1b[2J"}
	cleanDBs(t, seed.plan,
		func(m sqlmock.Sqlmock) { // apply
			m.MatchExpectationsInOrder(false)
			expOpen(m, "InnoDB")
			for k, old := range olds {
				expLock(m, k[0], k[1], old)
				expWrite(m, k[0], k[1], savedFirst{t, news[k], old}, news[k])
			}
			m.ExpectCommit()
		},
		func(m sqlmock.Sqlmock) { // undo
			m.MatchExpectationsInOrder(false)
			expOpen(m, "InnoDB")
			for k, old := range olds {
				expLock(m, k[0], k[1], news[k])
				expWrite(m, k[0], k[1], lowerHex(old), old)
			}
			m.ExpectCommit()
		})
	plan := cleanPlan(t, root)
	res, err := cleanApply(t, root, plan.PlanID, cleanFixIDs(plan), false)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	sort.Strings(res.Applied)
	if got := strings.Join(res.Applied, " "); got != "option:8 option:home post:5 post:7" || len(res.Skipped) != 0 || !ulidRE.MatchString(res.RunID) {
		t.Fatalf("apply result: %+v", res)
	}
	// The must-use plugin file was not named: it stays where it is.
	if _, err := os.Stat(filepath.Join(root, "wp-content/mu-plugins/loader.php")); err != nil {
		t.Errorf("the mu-plugin file was touched: %v", err)
	}
	runDir := filepath.Join(wpCleanRoot, cleanInstall, res.RunID)
	for _, name := range []string{"plan.json", "run.json", "files/0", "files/3"} {
		st, err := os.Stat(filepath.Join(runDir, name))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", name, err)
		}
	}
	undo, err := cleanUndo(t, root, res.RunID)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	sort.Strings(undo.Restored)
	if got := strings.Join(undo.Restored, " "); got != "option:8 option:home post:5 post:7" || len(undo.Skipped) != 0 {
		t.Errorf("undo result: %+v", undo)
	}
}

// A row that changed after the plan is skipped; the others are applied.
func TestWPDBCleanApply_ChangedRowIsSkipped(t *testing.T) {
	root := cleanSetup(t, nil)
	cleanDBs(t, cleanSite().plan, func(m sqlmock.Sqlmock) {
		expOpen(m, "InnoDB")
		expLock(m, "post", "5", cleanPost5+" edited")
		expLock(m, "post", "7", cleanPost7)
		expWrite(m, "post", "7", lowerHex("t\x1b[2J"), "t\x1b[2J")
		m.ExpectCommit()
	})
	plan := cleanPlan(t, root)
	res, err := cleanApply(t, root, plan.PlanID, []string{"post:5", "post:7", "post:5"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) != 1 || res.Applied[0] != "post:7" || len(res.Skipped) != 1 || res.Skipped[0] != "post:5" ||
		!strings.Contains(res.SkipReasons["post:5"], "changed since the plan") {
		t.Errorf("result: %+v", res)
	}
}

// A row that is gone is skipped too.
func TestWPDBCleanApply_MissingRowIsSkipped(t *testing.T) {
	root := cleanSetup(t, nil)
	cleanDBs(t, cleanSite().plan, func(m sqlmock.Sqlmock) {
		expOpen(m, "InnoDB")
		m.ExpectQuery("FOR UPDATE").WithArgs("5").WillReturnRows(sqlmock.NewRows([]string{"h"}))
		m.ExpectCommit()
	})
	plan := cleanPlan(t, root)
	res, err := cleanApply(t, root, plan.PlanID, []string{"post:5"}, false)
	if err != nil || len(res.Applied) != 0 || res.RunID != "" || len(res.Skipped) != 1 {
		t.Errorf("result: %+v %v", res, err)
	}
	if n := len(cleanRuns(t)); n != 1 {
		t.Errorf("%d directories, want only the plan's", n)
	}
}

func TestWPDBCleanApply_SQLErrorRollsEverythingBack(t *testing.T) {
	for name, fail := range map[string]func(sqlmock.Sqlmock){
		"a failed write": func(m sqlmock.Sqlmock) {
			m.ExpectExec("UPDATE `wp_posts`").WithArgs(lowerHex("t\x1b[2J"), "7").WillReturnError(errors.New("ERROR 1205: Lock wait timeout"))
		},
		"other bytes stored": func(m sqlmock.Sqlmock) {
			expWrite(m, "post", "7", lowerHex("t\x1b[2J"), "t?[2J")
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := cleanSetup(t, nil)
			cleanDBs(t, cleanSite().plan, func(m sqlmock.Sqlmock) {
				expOpen(m, "InnoDB")
				expLock(m, "post", "5", cleanPost5)
				expLock(m, "post", "7", cleanPost7)
				expWrite(m, "post", "5", lowerHex("Hello \U0001F600\r\n\r\nbye"), "Hello \U0001F600\r\n\r\nbye")
				fail(m)
				m.ExpectRollback()
			})
			plan := cleanPlan(t, root)
			res, err := cleanApply(t, root, plan.PlanID, []string{"post:5", "post:7"}, false)
			if cleanCode(err) != agentwire.CodeInternal || len(res.Applied) != 0 {
				t.Fatalf("apply: %+v %v, want an error and nothing applied", res, err)
			}
			if n := len(cleanRuns(t)); n != 1 {
				t.Errorf("%d directories, want only the plan's: the failed run is removed", n)
			}
		})
	}
}

func TestWPDBCleanApply_SizeCaps(t *testing.T) {
	t.Run("one run", func(t *testing.T) {
		root := cleanSetup(t, nil)
		cleanDBs(t, cleanSite().plan, func(m sqlmock.Sqlmock) {
			expOpen(m, "InnoDB")
			expLock(m, "post", "5", cleanPost5)
			m.ExpectRollback()
		})
		plan := cleanPlan(t, root)
		wpCleanMaxRunBytes = int64(len(cleanPost5)) - 1
		_, err := cleanApply(t, root, plan.PlanID, []string{"post:5"}, false)
		if cleanCode(err) != agentwire.CodeFailedPrecondition || !strings.Contains(err.Error(), "apply fewer items") {
			t.Errorf("apply over the run limit: %v", err)
		}
	})
	t.Run("the server", func(t *testing.T) {
		root := cleanSetup(t, nil)
		cleanDBs(t, cleanSite().plan)
		plan := cleanPlan(t, root)
		wpCleanMaxTotalBytes = 10 // the stored plan alone is larger
		if _, err := cleanApply(t, root, plan.PlanID, []string{"post:5"}, false); cleanCode(err) != agentwire.CodeFailedPrecondition {
			t.Errorf("apply with the server limit reached: %v", err)
		}
		if _, err := callWP(t, wpDBCleanPlanHandler, cleanPlanParams(root)); cleanCode(err) != agentwire.CodeFailedPrecondition {
			t.Errorf("plan with the server limit reached: %v", err)
		}
	})
}

func TestWPDBCleanApply_Refusals(t *testing.T) {
	root := cleanSetup(t, map[string]string{"wp-content/mu-plugins/loader.php": "<?php\n"})
	cleanDBs(t, cleanSite().plan)
	plan := cleanPlan(t, root)
	apply := func(mut func(*agentwire.WPDBCleanApplyParams)) error {
		p := agentwire.WPDBCleanApplyParams{OSUser: "tu", DBName: "tu_wp", InstallPath: root, InstallID: cleanInstall,
			PlanID: plan.PlanID, Items: []string{"post:5"}}
		mut(&p)
		_, err := callWP(t, wpDBCleanApplyHandler, p)
		return err
	}
	for name, c := range map[string]struct {
		mut  func(*agentwire.WPDBCleanApplyParams)
		code string
	}{
		"an item not in the plan": {func(p *agentwire.WPDBCleanApplyParams) { p.Items = []string{"post:999"} }, agentwire.CodeInvalidArgument},
		"a manual item":           {func(p *agentwire.WPDBCleanApplyParams) { p.Items = []string{"post:5", "post:6"} }, agentwire.CodeInvalidArgument},
		"an item id with a path":  {func(p *agentwire.WPDBCleanApplyParams) { p.Items = []string{"mu:../x.php"} }, agentwire.CodeInvalidArgument},
		"no items and no all":     {func(p *agentwire.WPDBCleanApplyParams) { p.Items = nil }, agentwire.CodeInvalidArgument},
		"items and all":           {func(p *agentwire.WPDBCleanApplyParams) { p.AllFixes = true }, agentwire.CodeInvalidArgument},
		"items and hosts":         {func(p *agentwire.WPDBCleanApplyParams) { p.Hosts = []string{"cdn.bad.example"} }, agentwire.CodeInvalidArgument},
		"hosts and all": {func(p *agentwire.WPDBCleanApplyParams) {
			p.Items, p.Hosts, p.AllFixes = nil, []string{"cdn.bad.example"}, true
		}, agentwire.CodeInvalidArgument},
		"a plan id that is a path": {func(p *agentwire.WPDBCleanApplyParams) { p.PlanID = "../" + plan.PlanID }, agentwire.CodeInvalidArgument},
		"an install id with a dot": {func(p *agentwire.WPDBCleanApplyParams) { p.InstallID = ".." }, agentwire.CodeInvalidArgument},
		"an unknown plan":          {func(p *agentwire.WPDBCleanApplyParams) { p.PlanID = repairULID }, agentwire.CodeNotFound},
		"another database":         {func(p *agentwire.WPDBCleanApplyParams) { p.DBName = "tu_other" }, agentwire.CodeFailedPrecondition},
	} {
		if err := apply(c.mut); cleanCode(err) != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
	// A plan is good for 30 minutes.
	wpCleanNow = func() time.Time { return time.Now().Add(31 * time.Minute) }
	if err := apply(func(*agentwire.WPDBCleanApplyParams) {}); cleanCode(err) != agentwire.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), "older than 30 minutes") {
		t.Errorf("an old plan: %v", err)
	}
}

func TestWPDBCleanUndo_OnlyWhatIsUnchanged(t *testing.T) {
	root := cleanSetup(t, nil)
	clean5, clean7 := "Hello \U0001F600\r\n\r\nbye", "t\x1b[2J"
	cleanDBs(t, cleanSite().plan,
		func(m sqlmock.Sqlmock) {
			expOpen(m, "InnoDB")
			expLock(m, "post", "5", cleanPost5)
			expLock(m, "post", "7", cleanPost7)
			expWrite(m, "post", "5", lowerHex(clean5), clean5)
			expWrite(m, "post", "7", lowerHex(clean7), clean7)
			m.ExpectCommit()
		},
		func(m sqlmock.Sqlmock) { // post 5 was edited after the cleanup
			expOpen(m, "InnoDB")
			expLock(m, "post", "5", clean5+" and a new line")
			expLock(m, "post", "7", clean7)
			expWrite(m, "post", "7", lowerHex(cleanPost7), cleanPost7)
			m.ExpectCommit()
		},
		func(m sqlmock.Sqlmock) { // a failed write: everything rolls back
			expOpen(m, "InnoDB")
			expLock(m, "post", "5", clean5)
			m.ExpectExec("UPDATE `wp_posts`").WillReturnError(errors.New("ERROR 1205"))
			m.ExpectRollback()
		},
		func(m sqlmock.Sqlmock) { // the saved value of post 5 is damaged
			expOpen(m, "InnoDB")
			expLock(m, "post", "7", cleanPost7)
			m.ExpectCommit()
		})
	plan := cleanPlan(t, root)
	res, err := cleanApply(t, root, plan.PlanID, []string{"post:5", "post:7"}, false)
	if err != nil {
		t.Fatal(err)
	}
	undo, err := cleanUndo(t, root, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(undo.Restored) != 1 || undo.Restored[0] != "post:7" || len(undo.Skipped) != 1 ||
		!strings.Contains(undo.SkipReasons["post:5"], "changed since the cleanup") {
		t.Errorf("undo: %+v", undo)
	}
	if _, err := cleanUndo(t, root, res.RunID); cleanCode(err) != agentwire.CodeInternal {
		t.Errorf("undo with a failed write: %v", err)
	}
	for name, p := range map[string]agentwire.WPDBCleanUndoParams{
		"an unknown run":   {OSUser: "tu", DBName: "tu_wp", InstallPath: root, InstallID: cleanInstall, RunID: repairULID},
		"a path as run id": {OSUser: "tu", DBName: "tu_wp", InstallPath: root, InstallID: cleanInstall, RunID: "../" + res.RunID},
		"another database": {OSUser: "tu", DBName: "tu_other", InstallPath: root, InstallID: cleanInstall, RunID: res.RunID},
	} {
		if _, err := callWP(t, wpDBCleanUndoHandler, p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A saved value that no longer matches its checksum is not written back.
	if err := os.WriteFile(filepath.Join(wpCleanRoot, cleanInstall, res.RunID, "files", "0"), []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	undo, err = cleanUndo(t, root, res.RunID)
	if err != nil || !strings.Contains(undo.SkipReasons["post:5"], "missing or damaged") {
		t.Errorf("undo with a damaged saved value: %+v %v", undo, err)
	}
}

func TestWPDBClean_MUPlugin(t *testing.T) {
	root := cleanSetup(t, map[string]string{"wp-content/mu-plugins/loader.php": "<?php // loader\n"})
	file := filepath.Join(root, "wp-content/mu-plugins/loader.php")
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	cleanDBs(t, cleanQuiet().plan) // moving a file opens no database
	plan := cleanPlan(t, root)
	res, err := cleanApply(t, root, plan.PlanID, []string{"mu:loader.php"}, false)
	if err != nil || len(res.Applied) != 1 {
		t.Fatalf("apply: %+v %v", res, err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Errorf("the file is still in the site: %v", err)
	}
	saved := filepath.Join(wpCleanRoot, cleanInstall, res.RunID, "files", "mu-0")
	st, err := os.Stat(saved)
	if b, _ := os.ReadFile(saved); err != nil || st.Mode().Perm() != 0o600 || string(b) != "<?php // loader\n" {
		t.Errorf("saved copy: %v %q", err, b)
	}
	undo, err := cleanUndo(t, root, res.RunID)
	if err != nil || len(undo.Restored) != 1 {
		t.Fatalf("undo: %+v %v", undo, err)
	}
	st, err = os.Lstat(file)
	if b, _ := os.ReadFile(file); err != nil || st.Mode() != 0o640 || string(b) != "<?php // loader\n" {
		t.Errorf("restored file: %v mode %v %q", err, st.Mode(), b)
	}
	// The name is taken now: a second undo leaves the file alone.
	if err := os.WriteFile(file, []byte("<?php // newer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	undo, err = cleanUndo(t, root, res.RunID)
	if b, _ := os.ReadFile(file); err != nil || len(undo.Restored) != 0 || !strings.Contains(undo.SkipReasons["mu:loader.php"], "there now") ||
		string(b) != "<?php // newer\n" {
		t.Errorf("undo over an existing file: %+v %v, file %q", undo, err, b)
	}
}

func TestWPDBClean_MUPluginRefusals(t *testing.T) {
	reasons := map[string]string{"a symbolic link": "not a regular file", "a fifo": "not a regular file",
		"a directory": "not a regular file", "a linked mu-plugins folder": "without following a link"}
	for name, swap := range map[string]func(t *testing.T, root, file string){
		"a symbolic link": func(t *testing.T, root, file string) {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "wp-config.php"), file); err != nil {
				t.Fatal(err)
			}
		},
		"a fifo": func(t *testing.T, _, file string) {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(file, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a directory": func(t *testing.T, _, file string) {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(file, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"a linked mu-plugins folder": func(t *testing.T, root, _ string) {
			dir := filepath.Join(root, "wp-content/mu-plugins")
			if err := os.Rename(dir, dir+"-real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dir+"-real", dir); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := cleanSetup(t, map[string]string{"wp-content/mu-plugins/loader.php": "<?php\n"})
			file := filepath.Join(root, "wp-content/mu-plugins/loader.php")
			cleanDBs(t, cleanQuiet().plan)
			plan := cleanPlan(t, root)
			swap(t, root, file)
			res, err := cleanApply(t, root, plan.PlanID, []string{"mu:loader.php"}, false)
			if err != nil || len(res.Applied) != 0 || len(res.Skipped) != 1 || res.RunID != "" ||
				!strings.Contains(res.SkipReasons["mu:loader.php"], reasons[name]) {
				t.Fatalf("apply: %+v %v, want the item skipped: %s", res, err, reasons[name])
			}
			if _, err := os.Lstat(file); err != nil {
				t.Errorf("the name was removed: %v", err)
			}
			if b, err := os.ReadFile(filepath.Join(root, "wp-config.php")); err != nil || string(b) != dbScanConfig {
				t.Errorf("wp-config.php was touched: %v", err)
			}
		})
	}
}

// A link in mu-plugins is listed, and can't be picked.
func TestWPDBCleanPlan_MUPluginLinkIsManual(t *testing.T) {
	root := cleanSetup(t, map[string]string{"wp-content/mu-plugins/readme.txt": "x"})
	if err := os.Symlink(filepath.Join(root, "wp-config.php"), filepath.Join(root, "wp-content/mu-plugins/link.php")); err != nil {
		t.Fatal(err)
	}
	cleanDBs(t, cleanQuiet().plan)
	plan := cleanPlan(t, root)
	if len(plan.Items) != 1 || plan.Items[0].Action != "manual" || plan.Items[0].Kind != "mu_plugin" {
		t.Errorf("items: %+v", plan.Items)
	}
}

func TestWPDBClean_OneAtATime(t *testing.T) {
	root := cleanSetup(t, nil)
	unlock, err := wpCleanLock(cleanInstall)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callWP(t, wpDBCleanPlanHandler, cleanPlanParams(root)); cleanCode(err) != agentwire.CodeUnavailable ||
		!strings.Contains(err.Error(), "for this install") {
		t.Errorf("a second call for the install: %v", err)
	}
	other, err := wpCleanLock("another-install")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wpCleanLock("a-third-install"); cleanCode(err) != agentwire.CodeUnavailable || !strings.Contains(err.Error(), "on this server") {
		t.Errorf("a third call on the server: %v", err)
	}
	other()
	unlock()
	cleanDBs(t, cleanQuiet().plan)
	cleanPlan(t, root) // free again
}

func TestWPDBCleanPlan_Validation(t *testing.T) {
	for _, u := range []string{"https://example.com", "http://example.com", "https://example.com/blog", "https://example.com/a/b-c_d.e~f"} {
		if !wpCleanValidSiteURL(u, "example.com") {
			t.Errorf("%q refused", u)
		}
	}
	for _, u := range []string{"", "example.com", "ftp://example.com", "https://evil.example", "https://example.com.evil.example",
		"https://example.com@evil.example", "https://example.com:8443", "https://example.com/", "https://example.com/a/", "https://example.com/../x",
		"https://example.com/a b", "https://example.com/a?b=1", "https://example.com/a#b", "https://example.com/a\nb", "https://EXAMPLE.com",
		"https://example.com/" + strings.Repeat("a", 300)} {
		if wpCleanValidSiteURL(u, "example.com") {
			t.Errorf("%q accepted", u)
		}
	}
	root := cleanSetup(t, nil)
	for name, mut := range map[string]func(*agentwire.WPDBCleanPlanParams){
		"site_url on another host": func(p *agentwire.WPDBCleanPlanParams) { p.SiteURL = "https://evil.example" },
		"an upper-case domain":     func(p *agentwire.WPDBCleanPlanParams) { p.Domain = "Example.com" },
		"an install id with a /":   func(p *agentwire.WPDBCleanPlanParams) { p.InstallID = "a/b" },
		"a database name":          func(p *agentwire.WPDBCleanPlanParams) { p.DBName = "tu_wp`; DROP" },
		"another account's home":   func(p *agentwire.WPDBCleanPlanParams) { p.OSUser = "other" },
	} {
		p := cleanPlanParams(root)
		mut(&p)
		if _, err := callWP(t, wpDBCleanPlanHandler, p); cleanCode(err) != agentwire.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The connection is the unix socket as the account limited to this
// database, which gets a new password for the call.
func TestWPDBClean_OpensAsTheDatabaseAccount(t *testing.T) {
	sqls := grantExecRecorder(t, "", "")
	db, err := wpCleanOpen(context.Background(), "tu_wp")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	all := strings.Join(sqls(), "\n")
	if !strings.Contains(all, "ALTER USER 'jb_s_tu_wp'@'localhost' IDENTIFIED BY") ||
		!strings.Contains(all, "GRANT ALL PRIVILEGES ON `tu\\_wp`.* TO 'jb_s_tu_wp'@'localhost'") {
		t.Errorf("account setup: %s", all)
	}
	if n := db.Stats().MaxOpenConnections; n != 1 {
		t.Errorf("%d connections allowed, want 1", n)
	}
	cfg := wpCleanDBConfig("tu_wp", scopedShadowUser("tu_wp"), "pw")
	if cfg.Net != "unix" || cfg.Addr != "/run/mysqld/mysqld.sock" || cfg.User != "jb_s_tu_wp" || cfg.DBName != "tu_wp" || cfg.Passwd != "pw" {
		t.Errorf("connection: %+v", cfg)
	}
}

// A commit the database did not confirm may have been stored: the old
// values are kept, the error names the run, and an undo of it works.
func TestWPDBCleanApply_UnconfirmedCommitKeepsTheOldValues(t *testing.T) {
	root := cleanSetup(t, nil)
	clean5 := "Hello \U0001F600\r\n\r\nbye"
	cleanDBs(t, cleanSite().plan,
		func(m sqlmock.Sqlmock) {
			expOpen(m, "InnoDB")
			expLock(m, "post", "5", cleanPost5)
			expWrite(m, "post", "5", lowerHex(clean5), clean5)
			m.ExpectCommit().WillReturnError(errors.New("invalid connection"))
		},
		func(m sqlmock.Sqlmock) { // the database did store it
			expOpen(m, "InnoDB")
			expLock(m, "post", "5", clean5)
			expWrite(m, "post", "5", lowerHex(cleanPost5), cleanPost5)
			m.ExpectCommit()
		})
	plan := cleanPlan(t, root)
	_, err := cleanApply(t, root, plan.PlanID, []string{"post:5"}, false)
	if cleanCode(err) != agentwire.CodeInternal || !strings.Contains(err.Error(), "may or may not be stored") {
		t.Fatalf("apply with an unconfirmed commit: %v", err)
	}
	runID := ""
	for _, dir := range cleanRuns(t) {
		if dir != plan.PlanID {
			runID = dir
		}
	}
	if runID == "" || !strings.Contains(err.Error(), runID) {
		t.Fatalf("the error does not name the kept run: %v (directories %v)", err, cleanRuns(t))
	}
	if b, _ := os.ReadFile(filepath.Join(wpCleanRoot, cleanInstall, runID, "files", "0")); string(b) != cleanPost5 {
		t.Errorf("the old value was not kept: %q", b)
	}
	undo, err := cleanUndo(t, root, runID)
	if err != nil || len(undo.Restored) != 1 {
		t.Errorf("undo of the kept run: %+v %v", undo, err)
	}
}

// Two items on one row: the first is applied, the second is left for a new
// plan, so one run never writes a row twice.
func TestWPDBCleanApply_OneWritePerRow(t *testing.T) {
	root := cleanSetup(t, nil)
	seed := cleanSeed{siteurl: cleanSiteURL, home: "https://evil.example/" + evilFrame}
	seed.options = map[string]string{"2": seed.home}
	cleanDBs(t, seed.plan, func(m sqlmock.Sqlmock) {
		expOpen(m, "InnoDB")
		expLock(m, "site_url", "2", seed.home)
		expWrite(m, "site_url", "2", lowerHex(cleanSiteURL), cleanSiteURL)
		m.ExpectCommit()
	})
	plan := cleanPlan(t, root)
	if items := cleanItems(plan); items["option:home"].Action != "fix" || items["option:2"].Action != "fix" {
		t.Fatalf("plan: %+v", plan.Items)
	}
	res, err := cleanApply(t, root, plan.PlanID, []string{"option:home", "option:2"}, false)
	if err != nil || len(res.Applied) != 1 || res.Applied[0] != "option:home" || !strings.Contains(res.SkipReasons["option:2"], "same row") {
		t.Errorf("apply: %+v %v", res, err)
	}
}

// Plans and runs past their 30 days go, for every install, before the
// server limit is measured.
func TestWPDBClean_PrunesEveryInstall(t *testing.T) {
	root := cleanSetup(t, nil)
	mk := func(install, id string, age time.Duration) string {
		dir := filepath.Join(wpCleanRoot, install, id)
		if err := os.MkdirAll(filepath.Join(dir, "files"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "files", "0"), make([]byte, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(dir, when, when); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	old := mk("01BX5ZZKBKACTAV9WEVGEMMVRZ", repairULID, 31*24*time.Hour)
	recent := mk("01BX5ZZKBKACTAV9WEVGEMMVRZ", "01BX5ZZKBKACTAV9WEVGEMMVS0", 29*24*time.Hour)
	wpCleanMaxTotalBytes = 6000 // room for one of the two
	cleanDBs(t, cleanQuiet().plan)
	cleanPlan(t, root)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("a run of another install, 31 days old, is still there: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("a run 29 days old was removed: %v", err)
	}
}

// When the panel is not sure of the site's address, siteurl and home are
// listed and never written: not by name, not with "all fixes".
func TestWPDBClean_UncertainSiteURLIsNeverWritten(t *testing.T) {
	root := cleanSetup(t, nil)
	seed := cleanSeed{siteurl: "https://evil.example", home: "http://evil.example/x"}
	cleanDBs(t, seed.plan) // no apply below opens the database
	p := cleanPlanParams(root)
	p.SiteURLUncertain = "pending"
	got, err := callWP(t, wpDBCleanPlanHandler, p)
	if err != nil {
		t.Fatal(err)
	}
	plan := got.(agentwire.WPDBCleanPlan)
	items := cleanItems(plan)
	for _, id := range []string{"option:siteurl", "option:home"} {
		if it := items[id]; it.Action != "manual" || it.NewExcerpt != "" ||
			it.Reason != "the site's address is not certain: certificate pending; set siteurl and home by hand" {
			t.Errorf("%s: %+v", id, it)
		}
	}
	// Naming the item is refused before any database connection.
	if _, err := cleanApply(t, root, plan.PlanID, []string{"option:home"}, false); cleanCode(err) != agentwire.CodeInvalidArgument {
		t.Errorf("apply naming siteurl of an uncertain plan: %v", err)
	}
	res, err := cleanApply(t, root, plan.PlanID, nil, true)
	if err != nil || len(res.Applied) != 0 || res.RunID != "" {
		t.Errorf("all fixes: %+v %v", res, err)
	}
	for _, bad := range []string{"Pending", "pending!", "a b", strings.Repeat("a", 33)} {
		p.SiteURLUncertain = bad
		if _, err := callWP(t, wpDBCleanPlanHandler, p); cleanCode(err) != agentwire.CodeInvalidArgument {
			t.Errorf("site_url_uncertain %q: %v", bad, err)
		}
	}
}

// Even a stored plan that holds a siteurl fix is not applied to siteurl or
// home when the plan says the address is not certain: not by name, not with
// "all fixes".
func TestWPDBCleanApply_UncertainPlanGuard(t *testing.T) {
	root := cleanSetup(t, nil)
	seed := cleanSeed{siteurl: cleanSiteURL, home: "https://evil.example"}
	quiet := func(m sqlmock.Sqlmock) {
		expOpen(m, "InnoDB")
		m.ExpectCommit()
	}
	cleanDBs(t, seed.plan, quiet, quiet)
	plan := cleanPlan(t, root)
	file := filepath.Join(wpCleanRoot, cleanInstall, plan.PlanID, "plan.json")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	marked := strings.Replace(string(b), `"site_url_uncertain":""`, `"site_url_uncertain":"failed"`, 1)
	if marked == string(b) {
		t.Fatal("plan.json has no site_url_uncertain field")
	}
	if err := os.WriteFile(file, []byte(marked), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, all := range []bool{false, true} {
		ids := []string{"option:home"}
		if all {
			ids = nil
		}
		res, err := cleanApply(t, root, plan.PlanID, ids, all)
		if err != nil || len(res.Applied) != 0 || !strings.Contains(res.SkipReasons["option:home"], "not certain") {
			t.Errorf("apply (all fixes: %v): %+v %v", all, res, err)
		}
	}
}

const (
	cleanTube = `<iframe src="https://www.youtube.com/embed/x"></iframe>`
	cleanEvil = `<script src="https://evil.example/x.js"></script>`
)

// An embed the site wants is an external iframe too. "All fixes" leaves
// every element where it is; naming a host removes the elements on that
// host only, also in a post that holds both.
func TestWPDBClean_ElementsGoOnlyByHostOrItem(t *testing.T) {
	root := cleanSetup(t, nil)
	seed := cleanQuiet()
	seed.posts = map[string]string{
		"5": "<p>a</p>" + cleanTube + cleanEvil + "<p>b</p>",
		"7": cleanTube,
		"9": `<script src="//WWW.Evil.Example/y.js"></script>z`,
	}
	cleanDBs(t, seed.plan, func(m sqlmock.Sqlmock) { // the apply by host
		m.MatchExpectationsInOrder(false)
		expOpen(m, "InnoDB")
		expLock(m, "post", "5", seed.posts["5"])
		expWrite(m, "post", "5", lowerHex("<p>a</p>"+cleanTube+"<p>b</p>"), "<p>a</p>"+cleanTube+"<p>b</p>")
		expLock(m, "post", "9", seed.posts["9"])
		expWrite(m, "post", "9", lowerHex("z"), "z")
		m.ExpectCommit()
	})
	plan := cleanPlan(t, root)
	items := cleanItems(plan)
	for id, host := range map[string]string{"post:5@youtube.com": "youtube.com", "post:5@evil.example": "evil.example",
		"post:7": "youtube.com", "post:9": "evil.example"} {
		if it := items[id]; it.Action != "fix" || it.Host != host || it.RowID != strings.TrimSuffix(strings.TrimPrefix(id, "post:"), "@"+host) {
			t.Errorf("%s: %+v, want a fix on %s", id, it, host)
		}
	}
	if len(items) != 4 {
		t.Errorf("plan: %+v", plan.Items)
	}
	if it := items["post:5@evil.example"]; !strings.Contains(it.NewExcerpt, "youtube.com") || strings.Contains(it.NewExcerpt, "evil.example") {
		t.Errorf("the preview of post:5@evil.example: %+v", it)
	}
	// "All fixes" is siteurl and home: here nothing, and no database connection.
	res, err := cleanApply(t, root, plan.PlanID, nil, true)
	if err != nil || len(res.Applied) != 0 || res.RunID != "" {
		t.Errorf("all fixes: %+v %v", res, err)
	}
	for _, bad := range []string{"vimeo.com", "evil.example/x", "evil example", ""} {
		if _, err := cleanApplyHosts(t, root, plan.PlanID, bad); cleanCode(err) != agentwire.CodeInvalidArgument {
			t.Errorf("host %q: %v", bad, err)
		}
	}
	res, err = cleanApplyHosts(t, root, plan.PlanID, "www.Evil.example")
	sort.Strings(res.Applied)
	if err != nil || strings.Join(res.Applied, " ") != "post:5@evil.example post:9" || len(res.Skipped) != 0 {
		t.Errorf("apply by host: %+v %v", res, err)
	}
}

// A cut that would turn the text around it into markup is not made.
func TestWPDBCleanPlan_CutThatJoinsTextIsManual(t *testing.T) {
	root := cleanSetup(t, nil)
	seed := cleanQuiet()
	seed.posts = map[string]string{"5": "<" + cleanEvil + "script>alert(1)</script>"}
	cleanDBs(t, seed.plan)
	plan := cleanPlan(t, root)
	it := cleanItems(plan)["post:5"]
	if it.Action != "manual" || it.Host != "evil.example" || it.NewExcerpt != "" ||
		!strings.Contains(it.Reason, "removing it would join the text around it into new markup") {
		t.Errorf("post:5: %+v", it)
	}
	if _, err := cleanApply(t, root, plan.PlanID, []string{"post:5"}, false); cleanCode(err) != agentwire.CodeInvalidArgument {
		t.Errorf("apply of the manual item: %v", err)
	}
	if _, err := cleanApplyHosts(t, root, plan.PlanID, "evil.example"); cleanCode(err) != agentwire.CodeInvalidArgument {
		t.Errorf("apply by host of the manual item: %v", err)
	}
}
