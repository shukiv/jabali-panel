package commands

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const dbScanConfig = "<?php\ndefine('DB_NAME', 'someone_elses_db');\n$table_prefix = 'wp_';\n"

// dbB64 encodes a column the way the server and client hand it over: base64
// broken into 76-character lines, each break printed as the characters \n.
func dbB64(s string) string {
	e := base64.StdEncoding.EncodeToString([]byte(s))
	var parts []string
	for len(e) > 76 {
		parts, e = append(parts, e[:76]), e[76:]
	}
	return strings.Join(append(parts, e), `\n`)
}

func dbRow(cols ...string) string { return strings.Join(cols, "\t") + "\n" }

// dbPlainTables is the table check's answer for a normal site.
var dbPlainTables = dbRow("wp_options", "BASE TABLE", "InnoDB") + dbRow("wp_posts", "BASE TABLE", "InnoDB") +
	dbRow("wp_users", "BASE TABLE", "Aria") + dbRow("wp_usermeta", "BASE TABLE", "MyISAM")

// fakeMariaDB makes the agent's scan session print output, and records every
// command the agent starts. The table check before it gets dbPlainTables.
func fakeMariaDB(t *testing.T, output string) *[][]string {
	t.Helper()
	return fakeMariaDBTables(t, dbPlainTables, output)
}

func fakeMariaDBTables(t *testing.T, tables, output string) *[][]string {
	t.Helper()
	file, tablesFile := filepath.Join(t.TempDir(), "out"), filepath.Join(t.TempDir(), "tables")
	if err := os.WriteFile(file, []byte(output), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tablesFile, []byte(tables), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, append([]string{name}, args...))
		if strings.Contains(strings.Join(args, " "), "information_schema.TABLES") {
			return exec.CommandContext(ctx, "cat", tablesFile)
		}
		return exec.CommandContext(ctx, "cat", file)
	}
	t.Cleanup(func() { execCommandContext = prev })
	return &calls
}

func dbScan(t *testing.T, root string, alsoWWW bool) (agentwire.WPDBScanResult, error) {
	t.Helper()
	got, err := callWP(t, wpDBScanHandler, agentwire.WPDBScanParams{
		OSUser: "tu", DBName: "tu_wp", InstallPath: root, Domain: "example.com", AlsoWWW: alsoWWW})
	if err != nil {
		return agentwire.WPDBScanResult{}, err
	}
	return got.(agentwire.WPDBScanResult), nil
}

func dbFindings(res agentwire.WPDBScanResult, check string) []agentwire.WPDBFinding {
	var out []agentwire.WPDBFinding
	for _, f := range res.Findings {
		if f.Check == check {
			out = append(out, f)
		}
	}
	return out
}

func TestWPDBScan_ChecksParseAndConfirm(t *testing.T) {
	root := wpSite(t, map[string]string{
		"wp-config.php":                          dbScanConfig,
		"wp-content/plugins/akismet/akismet.php": "<?php\n",
		"wp-content/mu-plugins/loader.php":       "<?php\n",
		"wp-content/mu-plugins/readme.txt":       "x",
	})
	long := "<iframe src=//bad.example>\x1b[2Jtab\there\u202e" + strings.Repeat("é", 400)
	script := `text <SCRIPT type="x" SRC="https://cdn.bad.example/a.js"></script><iframe>`
	fakeMariaDB(t, ""+
		dbRow("count", "options", "120")+dbRow("count", "posts", "34")+dbRow("count", "users", "3")+
		dbRow("site_url", "1", dbB64("siteurl"), dbB64("https://example.com"))+
		dbRow("site_url", "2", dbB64("home"), dbB64("https://Evil.example/shop"))+
		// A prefilter hit the pattern does not confirm: "medieval(" is not eval(.
		dbRow("option_script", "2", "7", dbB64("widget_text"), dbB64("the medieval(period) fair"))+
		dbRow("option_script", "1", "8", dbB64("widget_block"), dbB64(long))+
		dbRow("post_script", "0", "5", dbB64(script))+
		dbRow("post_script", "1", "5", dbB64(script))+
		dbRow("post_script", "0", "6", dbB64(`<script src="/wp-includes/js/local.js"></script>`))+
		dbRow("admin", "1", dbB64("alice"), dbB64("alice@example.com"), dbB64("2020-01-02 03:04:05"), "0")+
		dbRow("admin", "9", dbB64("eve\ttab"), dbB64("eve@example.net"), dbB64("2026-12-19 00:00:00"), "1")+
		dbRow("plugins", dbB64(`a:2:{i:0;s:19:"akismet/akismet.php";i:1;s:13:"gone/gone.php";}`)))
	res, err := dbScan(t, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Checked != (agentwire.WPDBScanChecked{Options: 120, Posts: 34, Users: 3}) || res.Truncated {
		t.Errorf("checked %+v truncated %v", res.Checked, res.Truncated)
	}
	want := []agentwire.WPDBFinding{{Check: "site_url", Table: "wp_options", RowID: "2", Column: "option_value",
		Excerpt: "home = https://Evil.example/shop", Reason: "points at evil.example"}}
	if got := dbFindings(res, "site_url"); !reflect.DeepEqual(got, want) {
		t.Errorf("site_url: %+v", got)
	}

	opts := dbFindings(res, "option_script")
	if len(opts) != 1 || opts[0].RowID != "8" || opts[0].Reason != "option widget_block contains <iframe" {
		t.Fatalf("option_script: %+v (the unconfirmed row 7 must be dropped)", opts)
	}
	ex := opts[0].Excerpt
	if n := utf8.RuneCountInString(ex); n != 200 {
		t.Errorf("excerpt has %d characters, want it clipped to 200", n)
	}
	if strings.ContainsAny(ex, "\x1b\t\u202e") || !strings.HasPrefix(ex, "<iframe src=//bad.example>[2Jtab here") {
		t.Errorf("control or format characters in the excerpt: %q", ex)
	}

	posts := dbFindings(res, "post_script")
	if len(posts) != 1 || posts[0].RowID != "5" || posts[0].Table != "wp_posts" || posts[0].Column != "post_content" ||
		posts[0].Reason != "contains <script src=http" {
		t.Errorf("post_script: %+v (row 5 once, the local script of row 6 dropped)", posts)
	}

	wantAdmins := []agentwire.WPDBFinding{
		{Check: "admins", Table: "wp_users", RowID: "1", Column: "user_login",
			Excerpt: "alice <alice@example.com> registered 2020-01-02 03:04:05", Reason: "administrator"},
		{Check: "admins", Table: "wp_users", RowID: "9", Column: "user_login",
			Excerpt: "eve tab <eve@example.net> registered 2026-12-19 00:00:00", Reason: "registered in the last 7 days"},
	}
	if got := dbFindings(res, "admins"); !reflect.DeepEqual(got, wantAdmins) {
		t.Errorf("admins: %+v", got)
	}

	wantMissing := []agentwire.WPDBFinding{{Check: "missing_plugin", Table: "wp_options", RowID: "active_plugins",
		Column: "option_value", Excerpt: "gone/gone.php", Reason: "plugin file not found"}}
	if got := dbFindings(res, "missing_plugin"); !reflect.DeepEqual(got, wantMissing) {
		t.Errorf("missing_plugin: %+v", got)
	}
	wantMU := []agentwire.WPDBFinding{{Check: "mu_plugin", Excerpt: "loader.php", Reason: "must-use plugin file"}}
	if got := dbFindings(res, "mu_plugin"); !reflect.DeepEqual(got, wantMU) {
		t.Errorf("mu_plugin: %+v", got)
	}
}

func TestWPDBScan_SiteURLAlsoWWW(t *testing.T) {
	root := wpSite(t, map[string]string{"wp-config.php": dbScanConfig})
	fakeMariaDB(t, dbRow("site_url", "1", dbB64("siteurl"), dbB64("https://www.example.com")))
	res, err := dbScan(t, root, true)
	if err != nil || len(res.Findings) != 0 {
		t.Errorf("with also_www, www.example.com is the site's own host: %+v, %v", res.Findings, err)
	}
	res, err = dbScan(t, root, false)
	if err != nil || len(res.Findings) != 1 || res.Findings[0].Reason != "points at www.example.com" {
		t.Errorf("without also_www: %+v, %v", res.Findings, err)
	}
}

func TestWPDBScan_RowLimitMarksTruncated(t *testing.T) {
	root := wpSite(t, map[string]string{"wp-config.php": dbScanConfig})
	var out strings.Builder
	for i := 0; i < wpDBScanRowLimit; i++ {
		out.WriteString(dbRow("admin", fmt.Sprint(i+1), dbB64("u"), dbB64("u@example.com"), dbB64("2020-01-01 00:00:00"), "0"))
	}
	fakeMariaDB(t, out.String())
	res, err := dbScan(t, root, false)
	if err != nil || !res.Truncated || len(res.Findings) != wpDBScanRowLimit {
		t.Errorf("truncated %v, %d findings, err %v", res.Truncated, len(res.Findings), err)
	}
}

func TestWPDBScan_BadOutputIsAnError(t *testing.T) {
	root := wpSite(t, map[string]string{"wp-config.php": dbScanConfig})
	for _, out := range []string{
		dbRow("site_url", "1", "not base64!", dbB64("x")),
		dbRow("admin", "1", dbB64("a")),
		dbRow("post_script", "99", "5", dbB64("<iframe")),
		dbRow("surprise", "1"),
	} {
		fakeMariaDB(t, out)
		if _, err := dbScan(t, root, false); err == nil {
			t.Errorf("output %q was accepted", out)
		}
	}
}

func TestWPDBScan_RefusesUnsafeInput(t *testing.T) {
	root := wpSite(t, map[string]string{"wp-config.php": dbScanConfig})
	calls := fakeMariaDB(t, "")
	ok := agentwire.WPDBScanParams{OSUser: "tu", DBName: "tu_wp", InstallPath: root, Domain: "example.com"}
	if _, err := callWP(t, wpDBScanHandler, ok); err != nil || len(*calls) != 2 {
		t.Fatalf("the valid request must run: %v, %d calls", err, len(*calls))
	}
	*calls = nil
	change := func(f func(*agentwire.WPDBScanParams)) agentwire.WPDBScanParams { p := ok; f(&p); return p }
	for name, p := range map[string]agentwire.WPDBScanParams{
		"db name with a backtick":  change(func(p *agentwire.WPDBScanParams) { p.DBName = "tu`wp" }),
		"db name with a statement": change(func(p *agentwire.WPDBScanParams) { p.DBName = "tu_wp; DROP" }),
		"empty db name":            change(func(p *agentwire.WPDBScanParams) { p.DBName = "" }),
		"path outside the home":    change(func(p *agentwire.WPDBScanParams) { p.InstallPath = t.TempDir() }),
		"path in another home":     change(func(p *agentwire.WPDBScanParams) { p.OSUser = "other" }),
		"bad domain":               change(func(p *agentwire.WPDBScanParams) { p.Domain = "exa mple.com" }),
	} {
		if _, err := callWP(t, wpDBScanHandler, p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("a refused request reached the database: %v", *calls)
	}
}

func TestWPDBScan_RefusesUnsafePrefix(t *testing.T) {
	for name, cfg := range map[string]string{
		"too long":  "<?php\n$table_prefix = '" + strings.Repeat("a", 65) + "';\n",
		"bad chars": "<?php\n$table_prefix = 'wp`x';\n",
		"none":      "<?php\n",
	} {
		root := wpSite(t, map[string]string{"wp-config.php": cfg})
		calls := fakeMariaDB(t, "")
		if _, err := dbScan(t, root, false); err == nil || len(*calls) != 0 {
			t.Errorf("%s: err %v, %d database calls", name, err, len(*calls))
		}
	}
}

// A wp-config.php that is a link to a file outside the home is not read: the
// prefix in it is not the site's.
func TestWPDBScan_RefusesSymlinkedConfig(t *testing.T) {
	root := wpSite(t, map[string]string{"index.php": "<?php\n"})
	outside := filepath.Join(t.TempDir(), "wp-config.php")
	if err := os.WriteFile(outside, []byte(dbScanConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "wp-config.php")); err != nil {
		t.Fatal(err)
	}
	calls := fakeMariaDB(t, "")
	if _, err := dbScan(t, root, false); err == nil || len(*calls) != 0 {
		t.Errorf("a linked wp-config.php was read: err %v, %d database calls", err, len(*calls))
	}
}

// The scan session is not started unless all four tables are plain tables in
// a local storage engine.
func TestWPDBScan_RefusesNonPlainTables(t *testing.T) {
	root := wpSite(t, map[string]string{"wp-config.php": dbScanConfig})
	for name, tables := range map[string]string{
		"not a base table":             strings.Replace(dbPlainTables, dbRow("wp_options", "BASE TABLE", "InnoDB"), dbRow("wp_options", "VIEW", ""), 1),
		"not a base table, engine set": strings.Replace(dbPlainTables, dbRow("wp_options", "BASE TABLE", "InnoDB"), dbRow("wp_options", "VIEW", "InnoDB"), 1),
		"a remote engine":              strings.Replace(dbPlainTables, dbRow("wp_posts", "BASE TABLE", "InnoDB"), dbRow("wp_posts", "BASE TABLE", "FEDERATED"), 1),
		"a missing table":              strings.Replace(dbPlainTables, dbRow("wp_usermeta", "BASE TABLE", "MyISAM"), "", 1),
		"no tables":                    "",
	} {
		calls := fakeMariaDBTables(t, tables, dbRow("site_url", "1", dbB64("home"), dbB64("https://evil.example")))
		res, err := dbScan(t, root, false)
		if err == nil || len(res.Findings) != 0 || len(*calls) != 1 {
			t.Errorf("%s: err %v, %d findings, %d database calls (want the table check only)", name, err, len(res.Findings), len(*calls))
		}
	}
}

// A statement refused during the scan (ERROR 1176) refuses the whole scan:
// rows printed before the error are not reported.
func TestWPDBScan_StatementErrorInScanRefuses(t *testing.T) {
	root := wpSite(t, map[string]string{"wp-config.php": dbScanConfig})
	calls := fakeMariaDB(t, "")
	tables := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if strings.Contains(strings.Join(args, " "), "information_schema.TABLES") {
			return tables(ctx, name, args...)
		}
		*calls = append(*calls, append([]string{name}, args...))
		return exec.CommandContext(ctx, "sh", "-c",
			`printf 'site_url\t1\taG9tZQ==\taHR0cHM6Ly9ldmlsLmV4YW1wbGU=\n'; echo "ERROR 1176 (42000) at line 1: Key 'PRIMARY' doesn't exist in table 'wp_posts'" >&2; exit 1`)
	}
	got, err := callWP(t, wpDBScanHandler, agentwire.WPDBScanParams{OSUser: "tu", DBName: "tu_wp", InstallPath: root, Domain: "example.com"})
	var ae *agentwire.AgentError
	if got != nil || !errors.As(err, &ae) || ae.Code != agentwire.CodeFailedPrecondition || len(*calls) != 2 {
		t.Errorf("result %+v, err %v, %d database calls; want a failed_precondition refusal and no result", got, err, len(*calls))
	}
}

func TestWPDBScan_ActivePluginsParser(t *testing.T) {
	for in, want := range map[string][]string{
		`a:2:{i:0;s:19:"akismet/akismet.php";i:1;s:9:"hello.php";}`: {"akismet/akismet.php", "hello.php"},
		`a:0:{}`:                          nil,
		``:                                nil,
		`s:99999:"short";`:                nil,
		`s:5:"abc";s:3:"x/y";`:            {"x/y"},
		`s:3:"a"b";`:                      {`a"b`},
		"\x00\xff s:-1:\"x\"; s:2:\"ab\"": nil,
		`s:4:"a.php`:                      nil,
	} {
		if got := wpActivePlugins(in); !reflect.DeepEqual(got, want) {
			t.Errorf("wpActivePlugins(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWPDBScan_PluginFiles(t *testing.T) {
	root := wpSite(t, map[string]string{
		"wp-config.php":                  dbScanConfig,
		"wp-content/plugins/here/a.php":  "<?php\n",
		"wp-content/plugins/hello.php":   "<?php\n",
		"wp-content/plugins/here/b.html": "x",
	})
	scan := func(value string) []agentwire.WPDBFinding {
		fakeMariaDB(t, dbRow("plugins", dbB64(value)))
		res, err := dbScan(t, root, false)
		if err != nil {
			t.Fatal(err)
		}
		return res.Findings
	}
	if got := scan(`a:2:{i:0;s:10:"here/a.php";i:1;s:9:"hello.php";}`); len(got) != 0 {
		t.Errorf("existing plugin files reported: %+v", got)
	}
	got := scan(`a:2:{i:0;s:10:"here/a.php";i:1;s:10:"gone/a.php";}`)
	if len(got) != 1 || got[0].Check != "missing_plugin" || got[0].Excerpt != "gone/a.php" {
		t.Errorf("missing plugin file: %+v", got)
	}
	// Not plugin paths: never looked up, never reported.
	if got := scan(`a:4:{i:0;s:16:"../../etc/passwd";i:1;s:11:"/etc/passwd";i:2;s:11:"here/c.html";i:3;s:11:"../gone.php";}garbage s:1:`); len(got) != 0 {
		t.Errorf("garbage reported: %+v", got)
	}
}

func TestWPDBScan_ArgvAndReadOnlySession(t *testing.T) {
	root := wpSite(t, map[string]string{"wp-config.php": dbScanConfig})
	calls := fakeMariaDB(t, "")
	if _, err := dbScan(t, root, false); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 {
		t.Fatalf("want the table check and the scan session, got %v", *calls)
	}
	for _, argv := range *calls {
		if len(argv) != 7 || argv[0] != "mariadb" || !reflect.DeepEqual(argv[1:5], []string{"--default-character-set=utf8mb4", "-N", "-B", "-e"}) {
			t.Fatalf("argv: %q", argv)
		}
		// The database is the one in the request.
		if argv[6] != "tu_wp" || strings.Contains(argv[5], "someone_elses_db") {
			t.Errorf("database argument %q", argv[6])
		}
		if !strings.HasPrefix(argv[5], "SET SESSION max_statement_time=10; START TRANSACTION READ ONLY; SELECT ") {
			t.Errorf("the session does not start read-only with a time limit: %.100q", argv[5])
		}
	}
	sql := (*calls)[1][5]
	// Every table name carries the index hint.
	if names, guards := strings.Count(sql, "`wp_"), strings.Count(sql, " USE INDEX FOR ORDER BY (PRIMARY)"); names == 0 || names != guards {
		t.Errorf("%d table names, %d guards", names, guards)
	}
	for _, want := range []string{"FROM `wp_options`", "FROM `wp_posts`", "FROM `wp_users` u USE INDEX FOR ORDER BY (PRIMARY) JOIN `wp_usermeta` m USE", "m.meta_key='wp_capabilities'"} {
		if !strings.Contains(sql, want) {
			t.Errorf("the SQL lacks %q", want)
		}
	}
	upper := strings.ToUpper(sql)
	for _, verb := range []string{"UPDATE ", "DELETE ", "INSERT ", "DROP ", "ALTER ", "INTO OUTFILE", "LOAD_FILE"} {
		if strings.Contains(upper, verb) {
			t.Errorf("the SQL holds %q", verb)
		}
	}
	// Every query but the three counts has a row limit.
	if selects, limits := strings.Count(sql, "SELECT "), strings.Count(sql, " LIMIT "); limits != selects-3 {
		t.Errorf("%d SELECTs, %d LIMITs", selects, limits)
	}
	for _, p := range wpDBPatterns {
		if strings.ContainsAny(p.re+p.like, "'\\\"`;") {
			t.Errorf("pattern %q can't go into a SQL string literal", p.label)
		}
	}
}

func TestWPDBScan_PatternsConfirm(t *testing.T) {
	for text, want := range map[string]string{
		`<script src="https://x.example/a.js">`:    "<script src=http",
		`<SCRIPT async SRC = 'http://x.example/'>`: "<script src=http",
		`<script src="//evil.example/x.js">`:       "<script src=http",
		`<script defer src=//evil.example/x.js>`:   "<script src=http",
		`<script src="/wp-includes/js/a.js">`:      "",
		`<script>var a = "https://x.example"`:      "",
		`<IFRAME width=0>`:                         "<iframe",
		`x;eval(y)`:                                "eval(",
		`retrieval(y)`:                             "",
		`BASE64_DECODE("x")`:                       "base64_decode(",
		`String.fromCharCode(104)`:                 "String.fromCharCode(",
		`document.write(unescape("%3C"))`:          "document.write(unescape",
		`atob("eA==")`:                             "atob(",
		`blatob("eA==")`:                           "",
		`a plain post about scripts and frames`:    "",
	} {
		got := ""
		for _, p := range wpDBPatterns {
			if p.rx.MatchString(text) {
				got = p.label
				// The row must get past the LIKE prefilter first: each piece
				// between two % is in the text, in order, whatever the case.
				rest := strings.ToLower(text)
				for _, piece := range strings.Split(strings.ToLower(p.like), "%") {
					i := strings.Index(rest, piece)
					if i < 0 {
						t.Errorf("%q: LIKE %q does not let the row through", text, p.like)
						break
					}
					rest = rest[i+len(piece):]
				}
				break
			}
		}
		if got != want {
			t.Errorf("%q: matched %q, want %q", text, got, want)
		}
	}
}
