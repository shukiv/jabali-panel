package commands

// wordpress_db_scan.go: a read-only look for common injections in a
// WordPress site's database (contract in agentwire/wp_db_scan.go). Two
// mariadb sessions (the table check, then the scan), each read-only with a
// statement time limit; no site code runs.
//
// The database name comes from the panel record. The scan reads only plain
// tables in a local storage engine, in a read-only transaction with a
// statement time limit; every statement refuses anything else
// (wpDBScanTablesSQL checks first, wpDBScanTableGuard is on every statement).
// The table prefix is read from wp-config.php through the tenant scope.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

const (
	wpDBScanTimeout      = 60 * time.Second
	wpDBScanRowLimit     = 50   // rows per query and findings per check
	wpDBScanExcerptRunes = 200  // what reaches the caller
	wpDBScanMaxPlugins   = 1000 // active_plugins entries looked at
	// Every session starts with this: a statement time limit, and a
	// transaction that can't write.
	wpDBScanSessionSQL = "SET SESSION max_statement_time=10; START TRANSACTION READ ONLY; "
	// An index hint on every table: a statement on anything but a plain table
	// with a primary key fails (ERROR 1176), and the scan stops. Every
	// WordPress table has a primary key; on one this hint changes nothing.
	wpDBScanTableGuard = " USE INDEX FOR ORDER BY (PRIMARY)"
)

// wpDBPattern is one thing looked for in options and posts. like is the cheap
// prefilter. re finds the place in SQL (for the excerpt) and confirms the
// excerpt in Go, so it must be valid in both PCRE and Go, and hold no quote
// or backslash: it goes into a SQL string literal.
type wpDBPattern struct {
	label string
	like  string
	re    string
	rx    *regexp.Regexp
}

var wpDBPatterns = func() []wpDBPattern {
	ps := []wpDBPattern{
		{label: "<script src=http", like: "%<script%src%", re: `(?i)<script[^>]*src[^>]{0,5}(https?:|//)`},
		{label: "<iframe", like: "%<iframe%", re: `(?i)<iframe`},
		{label: "eval(", like: "%eval(%", re: `(?i)(^|[^a-z0-9_])eval[(]`},
		{label: "base64_decode(", like: "%base64_decode(%", re: `(?i)base64_decode[(]`},
		{label: "String.fromCharCode(", like: "%String.fromCharCode(%", re: `(?i)string[.]fromcharcode[(]`},
		{label: "document.write(unescape", like: "%document.write(unescape%", re: `(?i)document[.]write[(]unescape`},
		{label: "atob(", like: "%atob(%", re: `(?i)(^|[^a-z0-9_])atob[(]`},
	}
	for i := range ps {
		ps[i].rx = regexp.MustCompile(ps[i].re)
	}
	return ps
}()

// wpDBScanEngines are the storage engines the scan reads.
var wpDBScanEngines = map[string]bool{"InnoDB": true, "Aria": true, "MyISAM": true}

// wpDBScanTablesSQL asks what kind of object each of the four tables is.
func wpDBScanTablesSQL(prefix string) string {
	return wpDBScanSessionSQL + "SELECT TABLE_NAME,TABLE_TYPE,IFNULL(ENGINE,'') FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE()" +
		" AND TABLE_NAME IN ('" + prefix + "options','" + prefix + "posts','" + prefix + "users','" + prefix + "usermeta') LIMIT 10"
}

// wpDBScanPlainTables refuses unless all four tables are there as plain
// tables in a local storage engine.
func wpDBScanPlainTables(out, db, prefix string) error {
	plain := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		if !wpDBScanEngines[f[2]] {
			return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition,
				Message: fmt.Sprintf("%s in database %s uses the storage engine %s; not scanned", wpDBClean(f[0]), db, wpDBClean(f[2]))}
		}
		if f[1] != "BASE TABLE" {
			return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition,
				Message: fmt.Sprintf("%s in database %s is not a plain table; not scanned", wpDBClean(f[0]), db)}
		}
		plain[f[0]] = true
	}
	for _, t := range []string{"options", "posts", "users", "usermeta"} {
		if !plain[prefix+t] {
			return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition,
				Message: fmt.Sprintf("database %s has no WordPress tables with the prefix %s", db, prefix)}
		}
	}
	return nil
}

// wpDBScanSQL builds the session's statements. prefix passed safeMySQLIdent;
// everything else is a constant. Each row starts with a tag naming its query.
// Text columns come back base64-encoded, so a tab or newline in a site's
// content can't break the parsing.
func wpDBScanSQL(prefix string) string {
	b64 := func(expr string) string {
		return "REPLACE(IFNULL(TO_BASE64(" + expr + "),''),CHAR(10),'')"
	}
	options, posts := "`"+prefix+"options`"+wpDBScanTableGuard, "`"+prefix+"posts`"+wpDBScanTableGuard
	users, usermeta := "`"+prefix+"users` u"+wpDBScanTableGuard, "`"+prefix+"usermeta` m"+wpDBScanTableGuard
	limit := fmt.Sprintf(" LIMIT %d; ", wpDBScanRowLimit)
	var sb strings.Builder
	sb.WriteString(wpDBScanSessionSQL)
	sb.WriteString("SELECT 'count','options',COUNT(*) FROM " + options + "; ")
	sb.WriteString("SELECT 'count','posts',COUNT(*) FROM " + posts + "; ")
	sb.WriteString("SELECT 'count','users',COUNT(*) FROM " + users + "; ")
	sb.WriteString("SELECT 'site_url',option_id," + b64("option_name") + "," + b64("LEFT(option_value,300)") +
		" FROM " + options + " WHERE option_name IN ('siteurl','home')" + limit)
	// The excerpt is 300 characters from just before the match: an injection
	// is often at the end of long content.
	window := func(col, re string) string {
		return b64("SUBSTRING(" + col + ",GREATEST(REGEXP_INSTR(" + col + ",'" + re + "')-40,1),300)")
	}
	for i, p := range wpDBPatterns {
		fmt.Fprintf(&sb, "SELECT 'option_script',%d,option_id,%s,%s FROM %s WHERE option_value LIKE '%s' AND option_value REGEXP '%s'"+
			" AND LEFT(option_name,11)<>'_transient_' AND LEFT(option_name,16)<>'_site_transient_'%s",
			i, b64("option_name"), window("option_value", p.re), options, p.like, p.re, limit)
	}
	for i, p := range wpDBPatterns {
		fmt.Fprintf(&sb, "SELECT 'post_script',%d,ID,%s FROM %s WHERE post_status IN ('publish','draft','future','private')"+
			" AND post_content LIKE '%s' AND post_content REGEXP '%s'%s",
			i, window("post_content", p.re), posts, p.like, p.re, limit)
	}
	// WordPress stores user_registered in UTC.
	sb.WriteString("SELECT 'admin',u.ID," + b64("u.user_login") + "," + b64("u.user_email") + "," + b64("u.user_registered") +
		",u.user_registered > UTC_TIMESTAMP() - INTERVAL 7 DAY FROM " + users + " JOIN " + usermeta + " ON m.user_id=u.ID" +
		" WHERE m.meta_key='" + prefix + "capabilities' AND m.meta_value LIKE '%\"administrator\"%' ORDER BY u.ID" + limit)
	sb.WriteString("SELECT 'plugins'," + b64("LEFT(option_value,65535)") + " FROM " + options + " WHERE option_name='active_plugins' LIMIT 1")
	return sb.String()
}

// wpDBDecode reads a base64 column. The client prints a line break inside a
// value as the two characters \n.
func wpDBDecode(s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(s, `\n`, ""))
	if err != nil {
		return "", fmt.Errorf("a text column is not base64: %w", err)
	}
	return string(b), nil
}

// wpDBClean makes site content safe to show: valid UTF-8, no control or
// format characters, at most wpDBScanExcerptRunes characters.
func wpDBClean(s string) string {
	var sb strings.Builder
	n := 0
	for _, r := range strings.ToValidUTF8(s, "") {
		if r == '\t' || r == '\n' || r == '\r' {
			r = ' '
		}
		if !unicode.IsPrint(r) {
			continue
		}
		if n++; n > wpDBScanExcerptRunes {
			break
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

var wpSerializedStringRe = regexp.MustCompile(`s:(\d{1,5}):"`)

// wpActivePlugins returns the strings of a PHP-serialized array: only the
// s:N:"..."; items are read, there is no general unserializer.
func wpActivePlugins(v string) []string {
	var out []string
	for len(out) < wpDBScanMaxPlugins {
		m := wpSerializedStringRe.FindStringSubmatchIndex(v)
		if m == nil {
			break
		}
		n, _ := strconv.Atoi(v[m[2]:m[3]])
		end := m[1] + n
		if end+2 > len(v) || v[end:end+2] != `";` {
			v = v[m[1]:] // not a string item: look further on
			continue
		}
		out = append(out, v[m[1]:end])
		v = v[end+2:]
	}
	return out
}

// wpDBScan collects the findings of one scan.
type wpDBScan struct {
	prefix, domain string
	alsoWWW        bool
	res            agentwire.WPDBScanResult
	perCheck       map[string]int
	seen           map[string]bool
	plugins        string
}

func (s *wpDBScan) add(f agentwire.WPDBFinding) {
	if s.perCheck[f.Check] >= wpDBScanRowLimit {
		s.res.Truncated = true
		return
	}
	s.perCheck[f.Check]++
	f.Excerpt, f.Reason = wpDBClean(f.Excerpt), wpDBClean(f.Reason)
	s.res.Findings = append(s.res.Findings, f)
}

// wpDBDecodeAll decodes the base64 columns of a row.
func wpDBDecodeAll(cols ...string) ([]string, error) {
	out := make([]string, len(cols))
	for i, c := range cols {
		v, err := wpDBDecode(c)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// row handles one output row: a tag and its columns.
func (s *wpDBScan) row(f []string) error {
	short := fmt.Errorf("unexpected %q row with %d columns", wpDBClean(f[0]), len(f))
	switch f[0] {
	case "count":
		if len(f) != 3 {
			return short
		}
		n, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			return fmt.Errorf("row count: %w", err)
		}
		switch f[1] {
		case "options":
			s.res.Checked.Options = n
		case "posts":
			s.res.Checked.Posts = n
		case "users":
			s.res.Checked.Users = n
		}
	case "site_url":
		if len(f) != 4 {
			return short
		}
		d, err := wpDBDecodeAll(f[2], f[3])
		if err != nil {
			return err
		}
		host := ""
		if u, err := url.Parse(strings.TrimSpace(d[1])); err == nil {
			host = strings.ToLower(u.Hostname())
		}
		if host == s.domain || (s.alsoWWW && host == "www."+s.domain) {
			return nil
		}
		reason := "points at " + host
		if host == "" {
			reason = "has no host name"
		}
		s.add(agentwire.WPDBFinding{Check: agentwire.WPDBCheckSiteURL, Table: s.prefix + "options", RowID: f[1],
			Column: "option_value", Excerpt: d[0] + " = " + d[1], Reason: reason})
	case "option_script", "post_script":
		check, table, column, cols := agentwire.WPDBCheckOptionScript, s.prefix+"options", "option_value", 5
		if f[0] == "post_script" {
			check, table, column, cols = agentwire.WPDBCheckPostScript, s.prefix+"posts", "post_content", 4
		}
		if len(f) != cols {
			return short
		}
		i, err := strconv.Atoi(f[1])
		if err != nil || i < 0 || i >= len(wpDBPatterns) {
			return fmt.Errorf("unexpected pattern number %q", wpDBClean(f[1]))
		}
		d, err := wpDBDecodeAll(f[3:]...)
		if err != nil {
			return err
		}
		excerpt := d[len(d)-1]
		// The prefilter is loose: only what the pattern itself matches counts.
		if !wpDBPatterns[i].rx.MatchString(excerpt) {
			return nil
		}
		key := f[0] + "\t" + f[2]
		if s.seen[key] {
			return nil // already reported for another pattern
		}
		s.seen[key] = true
		reason := "contains " + wpDBPatterns[i].label
		if check == agentwire.WPDBCheckOptionScript {
			reason = "option " + wpDBClean(d[0]) + " contains " + wpDBPatterns[i].label
		}
		s.add(agentwire.WPDBFinding{Check: check, Table: table, RowID: f[2], Column: column, Excerpt: excerpt, Reason: reason})
	case "admin":
		if len(f) != 6 {
			return short
		}
		d, err := wpDBDecodeAll(f[2], f[3], f[4])
		if err != nil {
			return err
		}
		reason := "administrator"
		if f[5] == "1" {
			reason = "registered in the last 7 days"
		}
		s.add(agentwire.WPDBFinding{Check: agentwire.WPDBCheckAdmins, Table: s.prefix + "users", RowID: f[1],
			Column: "user_login", Excerpt: d[0] + " <" + d[1] + "> registered " + d[2], Reason: reason})
	case "plugins":
		if len(f) != 2 {
			return short
		}
		v, err := wpDBDecode(f[1])
		if err != nil {
			return err
		}
		s.plugins = v
	default:
		return fmt.Errorf("unexpected row tag %q", wpDBClean(f[0]))
	}
	return nil
}

// parse reads the session's output. A query that returned its row limit
// marks the result truncated.
func (s *wpDBScan) parse(out string) error {
	perQuery := map[string]int{}
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		q := f[0]
		if (q == "option_script" || q == "post_script") && len(f) > 1 {
			q += "\t" + f[1]
		}
		if perQuery[q]++; perQuery[q] >= wpDBScanRowLimit {
			s.res.Truncated = true
		}
		if err := s.row(f); err != nil {
			return err
		}
	}
	return nil
}

// files adds the checks that look at the install's files: active plugins
// whose file is not there, and the must-use plugin files.
func (s *wpDBScan) files(scope *filesafe.Scope, root string) {
	for _, p := range wpActivePlugins(s.plugins) {
		if !wpSafeRel(p) || !strings.EqualFold(filepath.Ext(p), ".php") {
			continue
		}
		li, err := scope.ExistsInScope(filepath.Join(root, "wp-content", "plugins", filepath.FromSlash(p)))
		if err != nil || li != nil {
			continue
		}
		s.add(agentwire.WPDBFinding{Check: agentwire.WPDBCheckMissingPlugin, Table: s.prefix + "options", RowID: "active_plugins",
			Column: "option_value", Excerpt: p, Reason: "plugin file not found"})
	}
	// Hidden loaders live in mu-plugins: WordPress runs every PHP file there.
	entries, err := scope.ReadDirInScope(filepath.Join(root, "wp-content", "mu-plugins"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir || !strings.EqualFold(filepath.Ext(e.Name), ".php") {
			continue
		}
		s.add(agentwire.WPDBFinding{Check: agentwire.WPDBCheckMUPlugin, Excerpt: e.Name, Reason: "must-use plugin file"})
	}
}

// wpDBScanQuery runs one session: argv only, no shell. db passed
// safeMySQLIdent and goes in as the default database.
func wpDBScanQuery(ctx context.Context, db, prefix, sql string) (string, error) {
	failed := func(msg string) error {
		return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: msg}
	}
	out, err := execCommandContext(ctx, "mariadb", "--default-character-set=utf8mb4", "-N", "-B", "-e", sql, db).Output()
	if err == nil {
		return string(out), nil
	}
	stderr := ""
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		stderr = strings.TrimSpace(string(ee.Stderr))
	}
	switch {
	case ctx.Err() != nil:
		return "", &agentwire.AgentError{Code: agentwire.CodeDeadlineExceeded,
			Message: fmt.Sprintf("the scan took longer than %d seconds; stopped", int(wpDBScanTimeout.Seconds()))}
	case strings.Contains(stderr, "ERROR 1049"):
		return "", failed(fmt.Sprintf("database %s does not exist", db))
	case strings.Contains(stderr, "ERROR 1146"):
		return "", failed(fmt.Sprintf("database %s has no WordPress tables with the prefix %s", db, prefix))
	case strings.Contains(stderr, "ERROR 1176"):
		return "", failed(fmt.Sprintf("a WordPress table in database %s is not a plain table with a primary key; not scanned", db))
	case strings.Contains(stderr, "ERROR 1969"):
		return "", failed("a query took longer than 10 seconds; the database is too large for this scan")
	}
	return "", &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("query the database: %v: %s", err, wpDBClean(stderr))}
}

func wpDBScanHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	bad := func(msg string) (any, error) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: msg}
	}
	var p agentwire.WPDBScanParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return bad(fmt.Sprintf("parse params: %v", err))
	}
	root, scope, err := wpIntegrityTarget(p.InstallPath, p.OSUser)
	if err != nil {
		return nil, err
	}
	if !safeMySQLIdent(p.DBName) {
		return bad("db_name is not a valid database name")
	}
	domain := strings.ToLower(p.Domain)
	if len(domain) > 253 || !domainRegex.MatchString(domain) {
		return bad("domain is not a valid host name")
	}
	cfg, err := readTenantRegular(filepath.Join(root, "wp-config.php"))
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition,
			Message: "wp-config.php can't be read: is this a WordPress install?"}
	}
	prefix := wpConfigGrabPrefix(cfg)
	if !safeMySQLIdent(prefix) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition,
			Message: "wp-config.php has no usable $table_prefix"}
	}
	ctx, cancel := context.WithTimeout(ctx, wpDBScanTimeout)
	defer cancel()
	out, err := wpDBScanQuery(ctx, p.DBName, prefix, wpDBScanTablesSQL(prefix))
	if err != nil {
		return nil, err
	}
	if err := wpDBScanPlainTables(out, p.DBName, prefix); err != nil {
		return nil, err
	}
	out, err = wpDBScanQuery(ctx, p.DBName, prefix, wpDBScanSQL(prefix))
	if err != nil {
		return nil, err
	}
	s := &wpDBScan{prefix: prefix, domain: domain, alsoWWW: p.AlsoWWW, perCheck: map[string]int{}, seen: map[string]bool{},
		res: agentwire.WPDBScanResult{Findings: []agentwire.WPDBFinding{}}}
	if err := s.parse(out); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("read the query output: %v", err)}
	}
	s.files(scope, root)
	return s.res, nil
}

func init() {
	Default.Register(agentwire.WPDBScanCmd, wpDBScanHandler)
}
