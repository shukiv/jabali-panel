package commands

// wordpress_db_clean.go: the WordPress database cleanup (contract in
// agentwire/wp_db_clean.go): a plan, an apply of picked items, an undo.
//
// What it changes: siteurl and home (set to the address the panel passes
// in), external <script src> and <iframe> elements in post content and in
// option values that are not PHP-serialized (cut out, see
// wordpress_db_clean_html.go), and must-use plugin files named by the admin
// (moved out of the site, see wordpress_db_clean_mu.go). Everything else the
// plan lists is "manual" and left alone. No site code runs.
//
// Every database statement runs as an account limited to this database, in
// one transaction per call, with a statement time limit. A value is written
// only while it still is, byte for byte, what the plan (or, for an undo, the
// apply) saw; the old bytes are saved under wpCleanRoot first.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/oklog/ulid/v2"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/filesafe"
)

const (
	wpCleanTimeout  = 2 * time.Minute
	wpCleanMaxItems = 200
	wpCleanPlanTTL  = 30 * time.Minute
	// A value larger than this is listed, not edited.
	wpCleanMaxValueBytes = 4 << 20
	// Every session starts with this: a time limit on each statement and on
	// each wait for a lock.
	wpCleanSessionSQL = "SET SESSION max_statement_time=10, lock_wait_timeout=10, innodb_lock_wait_timeout=10"
	wpCleanSocket     = "/run/mysqld/mysqld.sock"
)

var (
	// wpCleanRoot holds the plans and, per apply, the old values. Root only.
	wpCleanRoot                = "/var/lib/jabali/wp-cleanup"
	wpCleanMaxRunBytes   int64 = 256 << 20 // old values of one apply
	wpCleanMaxTotalBytes int64 = 2 << 30   // everything under wpCleanRoot
	wpCleanNow                 = time.Now
	// wpCleanSlots: at most two cleanup calls at a time on this server.
	wpCleanSlots = make(chan struct{}, 2)
	// wpCleanCharsets are the column character sets the cleanup edits.
	wpCleanCharsets = map[string]bool{"utf8mb4": true}

	wpCleanInstallIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	wpCleanItemIDRe    = regexp.MustCompile(`^(post|option|mu):[A-Za-z0-9][A-Za-z0-9._-]{0,127}(@[a-z0-9.-]{1,253})?$`)
	wpCleanMUNameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,123}\.[Pp][Hh][Pp]$`)
	wpCleanSubpathRe   = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)
	wpCleanDigitsRe    = regexp.MustCompile(`^[0-9]{1,20}$`)
	wpCleanStateRe     = regexp.MustCompile(`^[a-z_]{1,32}$`)
	wpCleanDefineURLRe = regexp.MustCompile(`(?i)define\s*\(\s*['"]WP_(HOME|SITEURL)['"]`)
	wpCleanMultisiteRe = regexp.MustCompile(`(?i)define\s*\(\s*['"]MULTISITE['"]\s*,\s*(true|1)\b`)
)

// wpCleanOpen opens the database as an account limited to this database: the
// account gets a new random password for this call. One connection only.
var wpCleanOpen = func(ctx context.Context, dbName string) (*sql.DB, error) {
	pb := make([]byte, 18)
	if _, err := rand.Read(pb); err != nil {
		return nil, fmt.Errorf("make a password: %w", err)
	}
	pwd, account := hex.EncodeToString(pb), scopedShadowUser(dbName)
	if err := provisionScopedShadow(ctx, dbName, account, pwd); err != nil {
		return nil, err
	}
	connector, err := mysql.NewConnector(wpCleanDBConfig(dbName, account, pwd))
	if err != nil {
		return nil, fmt.Errorf("database connection settings: %w", err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	return db, nil
}

// wpCleanDBConfig is the connection: the unix socket, the limited account.
func wpCleanDBConfig(dbName, account, pwd string) *mysql.Config {
	cfg := mysql.NewConfig()
	cfg.Net, cfg.Addr = "unix", wpCleanSocket
	cfg.User, cfg.Passwd, cfg.DBName = account, pwd, dbName
	cfg.Timeout = 10 * time.Second
	return cfg
}

// wpCleanRow is what an apply needs to know about one "fix" item.
type wpCleanRow struct {
	Kind   string `json:"kind"`
	PK     string `json:"pk,omitempty"`      // primary key of the row
	OldSHA string `json:"old_sha,omitempty"` // sha256 of the value the plan read
	NewSHA string `json:"new_sha,omitempty"` // sha256 of the value the apply writes
	Name   string `json:"name,omitempty"`    // must-use plugin file name
	Host   string `json:"host,omitempty"`    // src host of the elements the item removes
}

// wpCleanStoredPlan is plan.json: the plan as sent, and what an apply needs.
// It holds excerpts and checksums, never whole values.
type wpCleanStoredPlan struct {
	agentwire.WPDBCleanPlan
	InstallID   string `json:"install_id"`
	InstallPath string `json:"install_path"`
	OSUser      string `json:"os_user"`
	DBName      string `json:"db_name"`
	Domain      string `json:"domain"`
	SiteURL     string `json:"site_url"`
	Prefix      string `json:"prefix"`
	// SiteURLUncertain: not empty = siteurl and home are never written.
	SiteURLUncertain string                `json:"site_url_uncertain"`
	Rows             map[string]wpCleanRow `json:"rows"`
}

// wpCleanRunEntry is one applied item: enough to put it back.
type wpCleanRunEntry struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	PK     string `json:"pk,omitempty"`
	OldSHA string `json:"old_sha"`
	NewSHA string `json:"new_sha,omitempty"`
	File   string `json:"file"`           // the old bytes, under files/
	Name   string `json:"name,omitempty"` // must-use plugin file name
	Mode   uint32 `json:"mode,omitempty"`
}

// wpCleanRun is run.json.
type wpCleanRun struct {
	RunID       string            `json:"run_id"`
	PlanID      string            `json:"plan_id"`
	InstallID   string            `json:"install_id"`
	InstallPath string            `json:"install_path"`
	OSUser      string            `json:"os_user"`
	DBName      string            `json:"db_name"`
	Prefix      string            `json:"prefix"`
	CreatedAt   time.Time         `json:"created_at"`
	Entries     []wpCleanRunEntry `json:"entries"`
}

// errWPCleanCommit marks a COMMIT that was not confirmed: the database may
// or may not hold what the transaction wrote.
var errWPCleanCommit = errors.New("the database did not confirm the commit")

func wpCleanErr(code, format string, args ...any) error {
	return &agentwire.AgentError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// wpCleanFail keeps an agent error as it is and wraps anything else.
func wpCleanFail(what string, err error) error {
	var ae *agentwire.AgentError
	if errors.As(err, &ae) {
		return err
	}
	return wpCleanErr(agentwire.CodeInternal, "%s: %v", what, err)
}

func wpCleanSHA(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// wpCleanColumn names the table, primary key and column a kind of item is in.
func wpCleanColumn(prefix, kind string) (table, pk, column string) {
	if kind == agentwire.WPDBCleanKindPost {
		return prefix + "posts", "ID", "post_content"
	}
	return prefix + "options", "option_id", "option_value"
}

// wpCleanValidSiteURL accepts http(s)://<domain>[/subpath] and nothing else.
func wpCleanValidSiteURL(siteURL, domain string) bool {
	rest, ok := strings.CutPrefix(siteURL, "https://"+domain)
	if !ok {
		rest, ok = strings.CutPrefix(siteURL, "http://"+domain)
	}
	if !ok || len(siteURL) > 255 {
		return false
	}
	return rest == "" || (wpCleanSubpathRe.MatchString(rest) && !strings.Contains(rest, ".."))
}

// wpCleanTarget checks the fields every cleanup call carries.
func wpCleanTarget(installPath, osUser, dbName, installID string) (string, *filesafe.Scope, error) {
	root, scope, err := wpIntegrityTarget(installPath, osUser)
	if err != nil {
		return "", nil, err
	}
	if !safeMySQLIdent(dbName) {
		return "", nil, wpCleanErr(agentwire.CodeInvalidArgument, "db_name is not a valid database name")
	}
	if !wpCleanInstallIDRe.MatchString(installID) {
		return "", nil, wpCleanErr(agentwire.CodeInvalidArgument, "install_id is not a valid id")
	}
	return root, scope, nil
}

// wpCleanLock lets one cleanup call run per install, and two per server. The
// second call is refused, not queued.
func wpCleanLock(installID string) (func(), error) {
	select {
	case wpCleanSlots <- struct{}{}:
	default:
		return nil, wpCleanErr(agentwire.CodeUnavailable, "two cleanups are already running on this server; try again later")
	}
	fail := func(err error) (func(), error) {
		<-wpCleanSlots
		return nil, err
	}
	dir := filepath.Join(wpCleanRoot, installID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail(fmt.Errorf("cleanup directory: %w", err))
	}
	lf, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fail(fmt.Errorf("cleanup lock: %w", err))
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lf.Close()
		return fail(wpCleanErr(agentwire.CodeUnavailable, "another cleanup is running for this install; try again later"))
	}
	return func() {
		_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
		_ = lf.Close()
		<-wpCleanSlots
	}, nil
}

// wpCleanStored counts the bytes under wpCleanRoot.
func wpCleanStored() (int64, error) {
	var total int64
	err := filepath.WalkDir(wpCleanRoot, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// wpCleanPrune removes the plans and runs older than 30 days of every
// install, so data of an install nobody cleans again does not stay.
func wpCleanPrune() {
	entries, err := os.ReadDir(wpCleanRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && wpCleanInstallIDRe.MatchString(e.Name()) {
			wpRepairPruneExisting(wpCleanRoot, e.Name())
		}
	}
}

// wpCleanRoomFor refuses a new plan or apply when wpCleanRoot is full, after
// removing what is past its 30 days.
func wpCleanRoomFor(more int64) error {
	wpCleanPrune()
	used, err := wpCleanStored()
	if err != nil {
		return fmt.Errorf("measure the cleanup directory: %w", err)
	}
	if used+more > wpCleanMaxTotalBytes {
		return wpCleanErr(agentwire.CodeFailedPrecondition,
			"the saved cleanup data on this server has reached its limit of %d MiB; it is kept for 30 days", wpCleanMaxTotalBytes>>20)
	}
	return nil
}

// wpCleanWriteFile creates a new file, mode 0600, and syncs it.
func wpCleanWriteFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// wpCleanWriteJSON writes v as path, replacing an older copy in one step.
func wpCleanWriteJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".new"
	_ = os.Remove(tmp)
	if err := wpCleanWriteFile(tmp, b); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// wpCleanReadJSON reads a file the cleanup wrote: a regular file, no link.
func wpCleanReadJSON(path string, v any) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	return json.NewDecoder(f).Decode(v)
}

// wpCleanConnect opens the one connection of a call and sets its limits.
func wpCleanConnect(ctx context.Context, dbName string) (*sql.Conn, func(), error) {
	db, err := wpCleanOpen(ctx, dbName)
	if err != nil {
		return nil, nil, wpCleanErr(agentwire.CodeFailedPrecondition, "open the database: %v", err)
	}
	conn, err := db.Conn(ctx)
	if err == nil {
		if _, err = conn.ExecContext(ctx, wpCleanSessionSQL); err != nil {
			_ = conn.Close()
		}
	}
	if err != nil {
		_ = db.Close()
		return nil, nil, wpCleanErr(agentwire.CodeFailedPrecondition, "open the database: %v", err)
	}
	return conn, func() { _ = conn.Close(); _ = db.Close() }, nil
}

// wpCleanEngines runs the scan's table check (all four WordPress tables are
// plain tables in a local storage engine) and returns each table's engine.
func wpCleanEngines(ctx context.Context, tx *sql.Tx, db, prefix string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT TABLE_NAME,TABLE_TYPE,IFNULL(ENGINE,'') FROM information_schema.TABLES"+
		" WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME IN (?,?,?,?) LIMIT 10",
		prefix+"options", prefix+"posts", prefix+"users", prefix+"usermeta")
	if err != nil {
		return nil, fmt.Errorf("check the tables: %w", err)
	}
	defer rows.Close()
	engines := map[string]string{}
	var lines strings.Builder
	for rows.Next() {
		var name, kind, engine string
		if err := rows.Scan(&name, &kind, &engine); err != nil {
			return nil, fmt.Errorf("check the tables: %w", err)
		}
		engines[name] = engine
		lines.WriteString(name + "\t" + kind + "\t" + engine + "\n")
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("check the tables: %w", err)
	}
	if err := wpDBScanPlainTables(lines.String(), db, prefix); err != nil {
		return nil, err
	}
	return engines, nil
}

// wpCleanRead returns the column's bytes as stored. forUpdate locks the row
// until the transaction ends. The index hint is the scan's: the statement
// fails on anything but a plain table with a primary key.
func wpCleanRead(ctx context.Context, tx *sql.Tx, table, pk, column, id string, forUpdate bool) ([]byte, bool, error) {
	q := "SELECT HEX(`" + column + "`) FROM `" + table + "`" + wpDBScanTableGuard + " WHERE `" + pk + "`=?"
	if forUpdate {
		q += " FOR UPDATE"
	}
	var h sql.NullString
	switch err := tx.QueryRowContext(ctx, q, id).Scan(&h); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("read %s %s: %w", table, id, err)
	case !h.Valid:
		return nil, false, nil
	}
	b, err := hex.DecodeString(h.String)
	if err != nil {
		return nil, false, fmt.Errorf("read %s %s: %w", table, id, err)
	}
	return b, true, nil
}

// wpCleanWrite stores val in a row wpCleanRead locked in this transaction
// (the table can't be swapped for another object until it ends), then reads
// it back: anything but the same bytes is an error, and the caller rolls back.
func wpCleanWrite(ctx context.Context, tx *sql.Tx, table, pk, column, id string, val []byte) error {
	if _, err := tx.ExecContext(ctx, "UPDATE `"+table+"` SET `"+column+"`=UNHEX(?) WHERE `"+pk+"`=?",
		hex.EncodeToString(val), id); err != nil {
		return fmt.Errorf("write %s %s: %w", table, id, err)
	}
	got, ok, err := wpCleanRead(ctx, tx, table, pk, column, id, false)
	if err != nil {
		return err
	}
	if !ok || !bytes.Equal(got, val) {
		return fmt.Errorf("write %s %s: the database stored other bytes than the ones sent", table, id)
	}
	return nil
}

// wpCleanIDs returns the primary keys of the rows the scan's patterns match.
func wpCleanIDs(ctx context.Context, tx *sql.Tx, table, pk, column, where string) (ids []string, truncated bool, err error) {
	seen := map[string]bool{}
	for _, p := range wpDBPatterns {
		q := fmt.Sprintf("SELECT `%s` FROM `%s`%s WHERE `%s` LIKE ? AND `%s` REGEXP ?%s LIMIT %d",
			pk, table, wpDBScanTableGuard, column, column, where, wpDBScanRowLimit)
		rows, err := tx.QueryContext(ctx, q, p.like, p.re)
		if err != nil {
			return nil, false, fmt.Errorf("search %s: %w", table, err)
		}
		n := 0
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, false, fmt.Errorf("search %s: %w", table, err)
			}
			if n++; wpCleanDigitsRe.MatchString(id) && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, false, fmt.Errorf("search %s: %w", table, err)
		}
		truncated = truncated || n >= wpDBScanRowLimit
	}
	return ids, truncated, nil
}

// wpCleanExcerpt is the text shown for a value: from just before at.
func wpCleanExcerpt(b []byte, at int) string {
	from := max(at-40, 0)
	return wpDBClean(string(b[from:min(from+1200, len(b))]))
}

// wpCleanFirstMatch is where the scan's patterns first match; label is ""
// when none does.
func wpCleanFirstMatch(b []byte) (at int, label string) {
	at = -1
	for _, p := range wpDBPatterns {
		if m := p.rx.FindIndex(b); m != nil && (at < 0 || m[0] < at) {
			at, label = m[0], p.label
		}
	}
	return max(at, 0), label
}

// wpCleanPlanner collects the items of one plan.
type wpCleanPlanner struct {
	ctx     context.Context
	tx      *sql.Tx
	plan    *wpCleanStoredPlan
	engines map[string]string
	charset map[string]string // table -> character set of the edited column
}

func (pl *wpCleanPlanner) add(it agentwire.WPDBCleanItem, row *wpCleanRow) {
	if len(pl.plan.Items) >= wpCleanMaxItems {
		pl.plan.Truncated = true
		return
	}
	it.Reason, it.OldExcerpt, it.NewExcerpt = wpDBClean(it.Reason), wpDBClean(it.OldExcerpt), wpDBClean(it.NewExcerpt)
	it.Action = agentwire.WPDBCleanActionManual
	if row != nil {
		it.Action = agentwire.WPDBCleanActionFix
		pl.plan.Rows[it.ID] = *row
	}
	pl.plan.Items = append(pl.plan.Items, it)
}

// unsafeTable says why values in table are not edited, "" when they are.
func (pl *wpCleanPlanner) unsafeTable(table string) string {
	if e := pl.engines[table]; e != "InnoDB" {
		return "the table's storage engine " + e + " has no transactions"
	}
	if c := pl.charset[table]; !wpCleanCharsets[c] {
		return "the column's character set is " + c + ", not utf8mb4"
	}
	return ""
}

// siteURL plans siteurl and home: when one of them points at another host,
// both are set to the address the panel passed in.
func (pl *wpCleanPlanner) siteURL(listOnly string) error {
	table, pk, column := wpCleanColumn(pl.plan.Prefix, agentwire.WPDBCleanKindSiteURL)
	rows, err := pl.tx.QueryContext(pl.ctx, "SELECT `"+pk+"`,option_name,LENGTH(`"+column+"`),HEX(LEFT(`"+column+"`,2000)) FROM `"+table+"`"+
		wpDBScanTableGuard+" WHERE option_name IN ('siteurl','home') LIMIT 10")
	if err != nil {
		return fmt.Errorf("read siteurl and home: %w", err)
	}
	defer rows.Close()
	type opt struct {
		id, name string
		size     int
		val      []byte
	}
	var opts []opt
	foreign := false
	for rows.Next() {
		var o opt
		var h string
		if err := rows.Scan(&o.id, &o.name, &o.size, &h); err != nil {
			return fmt.Errorf("read siteurl and home: %w", err)
		}
		if o.val, err = hex.DecodeString(h); err != nil || !wpCleanDigitsRe.MatchString(o.id) {
			return fmt.Errorf("read siteurl and home: unexpected row")
		}
		host := ""
		if u, err := url.Parse(strings.TrimSpace(string(o.val))); err == nil {
			host = u.Hostname()
		}
		foreign = foreign || !wpCleanSameSite(host, pl.plan.Domain)
		opts = append(opts, o)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read siteurl and home: %w", err)
	}
	if !foreign {
		return nil
	}
	for _, o := range opts {
		if (o.name != "siteurl" && o.name != "home") || string(o.val) == pl.plan.SiteURL {
			continue
		}
		it := agentwire.WPDBCleanItem{ID: "option:" + o.name, Kind: agentwire.WPDBCleanKindSiteURL, Table: table, RowID: o.id,
			Column: column, OldExcerpt: string(o.val)}
		why := listOnly
		if why == "" {
			why = pl.unsafeTable(table)
		}
		if why == "" && o.size != len(o.val) {
			why = "the value is longer than an address"
		}
		if why != "" {
			it.Reason = why
			pl.add(it, nil)
			continue
		}
		it.Reason, it.NewExcerpt = "sets "+o.name+" to the site's address", pl.plan.SiteURL
		pl.add(it, &wpCleanRow{Kind: it.Kind, PK: o.id, OldSHA: wpCleanSHA(o.val), NewSHA: wpCleanSHA([]byte(pl.plan.SiteURL))})
	}
	return nil
}

// content plans the rows of one table the scan's patterns match.
func (pl *wpCleanPlanner) content(kind, where string) error {
	table, pk, column := wpCleanColumn(pl.plan.Prefix, kind)
	ids, truncated, err := wpCleanIDs(pl.ctx, pl.tx, table, pk, column, where)
	if err != nil {
		return err
	}
	pl.plan.Truncated = pl.plan.Truncated || truncated
	for _, id := range ids {
		if len(pl.plan.Items) >= wpCleanMaxItems {
			pl.plan.Truncated = true
			break
		}
		var size int64
		var h sql.NullString
		err := pl.tx.QueryRowContext(pl.ctx, "SELECT LENGTH(`"+column+"`),IF(LENGTH(`"+column+"`)>?,NULL,HEX(`"+column+"`)) FROM `"+
			table+"`"+wpDBScanTableGuard+" WHERE `"+pk+"`=?", wpCleanMaxValueBytes, id).Scan(&size, &h)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s %s: %w", table, id, err)
		}
		it := agentwire.WPDBCleanItem{ID: kind + ":" + id, Kind: kind, Table: table, RowID: id, Column: column}
		if !h.Valid {
			it.Reason = fmt.Sprintf("the value is %d bytes, larger than the cleanup edits", size)
			pl.add(it, nil)
			continue
		}
		old, err := hex.DecodeString(h.String)
		if err != nil {
			return fmt.Errorf("read %s %s: %w", table, id, err)
		}
		at, label := wpCleanFirstMatch(old)
		it.OldExcerpt = wpCleanExcerpt(old, at)
		manual := func(why string) {
			it.Reason = "contains " + label + "; " + why
			pl.add(it, nil)
		}
		if why := pl.unsafeTable(table); why != "" {
			manual(why)
			continue
		}
		if kind == agentwire.WPDBCleanKindOption && wpIsSerialized(old) {
			manual("the value is PHP-serialized")
			continue
		}
		all := wpCleanHTML(old, pl.plan.Domain)
		switch {
		case all.unread:
			manual("the value could not be read as HTML")
		case len(all.hosts) == 0 && all.unclosed:
			manual("a script without its end tag")
		case len(all.hosts) == 0:
			manual("no external script or iframe element to remove")
		}
		// One item per host: an apply can then take the elements on one host
		// and leave an embed from another where it is.
		for _, host := range all.hosts {
			res, hit := all, it
			hit.Host = host
			if len(all.hosts) > 1 {
				res, hit.ID = wpCleanHTML(old, pl.plan.Domain, host), it.ID+"@"+host
			}
			switch {
			case res.joined:
				hit.Reason = "contains " + label + "; removing it would join the text around it into new markup"
				pl.add(hit, nil)
			case res.removed > 0:
				hit.Reason = fmt.Sprintf("removes %d external script or iframe element(s) on %s", res.removed, host)
				if _, more := wpCleanFirstMatch(res.out); more != "" {
					hit.Reason += "; " + more + " stays: look at it by hand"
				}
				hit.OldExcerpt, hit.NewExcerpt = wpCleanExcerpt(old, res.first), wpCleanExcerpt(res.out, res.first)
				pl.add(hit, &wpCleanRow{Kind: kind, PK: id, Host: host, OldSHA: wpCleanSHA(old), NewSHA: wpCleanSHA(res.out)})
			}
		}
	}
	return nil
}

// muPlugins lists the must-use plugin files, as the scan does. Each can be
// moved out of the site, but only when the admin names it.
func (pl *wpCleanPlanner) muPlugins(scope *filesafe.Scope, root string) {
	entries, err := scope.ReadDirInScope(filepath.Join(root, "wp-content", "mu-plugins"))
	if err != nil {
		return
	}
	for i, e := range entries {
		if e.IsDir || !strings.EqualFold(filepath.Ext(e.Name), ".php") {
			continue
		}
		it := agentwire.WPDBCleanItem{Kind: agentwire.WPDBCleanKindMUPlugin, OldExcerpt: e.Name}
		if !wpCleanMUNameRe.MatchString(e.Name) || !e.Mode.IsRegular() {
			it.ID, it.Reason = fmt.Sprintf("mu:file-%d", i), "must-use plugin file: not a regular file with a plain name"
			pl.add(it, nil)
			continue
		}
		it.ID, it.Reason = "mu:"+e.Name, "must-use plugin file: moved out of the site when this item is named"
		pl.add(it, &wpCleanRow{Kind: it.Kind, Name: e.Name})
	}
}

func wpDBCleanPlanHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p agentwire.WPDBCleanPlanParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "parse params: %v", err)
	}
	root, scope, err := wpCleanTarget(p.InstallPath, p.OSUser, p.DBName, p.InstallID)
	if err != nil {
		return nil, err
	}
	if len(p.Domain) > 253 || !domainRegex.MatchString(p.Domain) {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "domain is not a valid host name")
	}
	if !wpCleanValidSiteURL(p.SiteURL, p.Domain) {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "site_url must be http(s)://<domain>[/subpath]")
	}
	if p.SiteURLUncertain != "" && !wpCleanStateRe.MatchString(p.SiteURLUncertain) {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "site_url_uncertain is not a certificate state")
	}
	cfg, err := readTenantRegular(filepath.Join(root, "wp-config.php"))
	if err != nil {
		return nil, wpCleanErr(agentwire.CodeFailedPrecondition, "wp-config.php can't be read: is this a WordPress install?")
	}
	prefix := wpConfigGrabPrefix(cfg)
	if !safeMySQLIdent(prefix) {
		return nil, wpCleanErr(agentwire.CodeFailedPrecondition, "wp-config.php has no usable $table_prefix")
	}
	unlock, err := wpCleanLock(p.InstallID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := wpCleanRoomFor(0); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, wpCleanTimeout)
	defer cancel()
	conn, closeDB, err := wpCleanConnect(ctx, p.DBName)
	if err != nil {
		return nil, err
	}
	defer closeDB()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, wpCleanErr(agentwire.CodeInternal, "start the read: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	plan := &wpCleanStoredPlan{
		WPDBCleanPlan: agentwire.WPDBCleanPlan{PlanID: ulid.Make().String(), CreatedAt: wpCleanNow().UTC(), Items: []agentwire.WPDBCleanItem{}},
		InstallID:     p.InstallID, InstallPath: root, OSUser: p.OSUser, DBName: p.DBName, Domain: p.Domain, SiteURL: p.SiteURL,
		Prefix: prefix, Rows: map[string]wpCleanRow{}, SiteURLUncertain: p.SiteURLUncertain,
	}
	pl := &wpCleanPlanner{ctx: ctx, tx: tx, plan: plan, charset: map[string]string{}}
	if pl.engines, err = wpCleanEngines(ctx, tx, p.DBName, prefix); err != nil {
		return nil, wpCleanFail("plan the cleanup", err)
	}
	for _, kind := range []string{agentwire.WPDBCleanKindPost, agentwire.WPDBCleanKindOption} {
		table, _, column := wpCleanColumn(prefix, kind)
		var cs string
		err := tx.QueryRowContext(ctx, "SELECT IFNULL(CHARACTER_SET_NAME,'') FROM information_schema.COLUMNS"+
			" WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND COLUMN_NAME=?", table, column).Scan(&cs)
		if err != nil {
			return nil, wpCleanFail("plan the cleanup", fmt.Errorf("read the character set of %s.%s: %w", table, column, err))
		}
		pl.charset[table] = cs
	}
	var blogs int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=?",
		prefix+"blogs").Scan(&blogs); err != nil {
		return nil, wpCleanFail("plan the cleanup", fmt.Errorf("look for a multisite table: %w", err))
	}
	listOnly := ""
	switch {
	case p.SiteURLUncertain != "":
		listOnly = "the site's address is not certain: certificate " + p.SiteURLUncertain + "; set siteurl and home by hand"
	case blogs > 0 || wpCleanMultisiteRe.Match(cfg):
		listOnly = "a multisite network: its addresses are not changed here"
	case wpCleanDefineURLRe.Match(cfg):
		listOnly = "wp-config.php defines WP_HOME or WP_SITEURL: the value in the database is not the one in use"
	}
	if err := pl.siteURL(listOnly); err != nil {
		return nil, wpCleanFail("plan the cleanup", err)
	}
	if err := pl.content(agentwire.WPDBCleanKindOption,
		" AND LEFT(option_name,11)<>'_transient_' AND LEFT(option_name,16)<>'_site_transient_'"); err != nil {
		return nil, wpCleanFail("plan the cleanup", err)
	}
	if err := pl.content(agentwire.WPDBCleanKindPost, " AND post_status IN ('publish','draft','future','private')"); err != nil {
		return nil, wpCleanFail("plan the cleanup", err)
	}
	pl.muPlugins(scope, root)

	dir, err := wpRepairEnsureRoot(wpCleanRoot, p.InstallID, plan.PlanID)
	if err == nil {
		err = wpCleanWriteJSON(filepath.Join(dir, "plan.json"), plan)
	}
	if err != nil {
		return nil, wpCleanErr(agentwire.CodeInternal, "store the plan: %v", err)
	}
	return plan.WPDBCleanPlan, nil
}

// wpCleanPending is one database item an apply is about to write.
type wpCleanPending struct {
	entry    wpCleanRunEntry
	old, new []byte
}

// wpCleanOutcome collects what was done and what was not, in order.
type wpCleanOutcome struct {
	done, skipped []string
	reasons       map[string]string
}

func (s *wpCleanOutcome) skip(id, why string) {
	s.skipped = append(s.skipped, id)
	s.reasons[id] = why
}

func wpDBCleanApplyHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p agentwire.WPDBCleanApplyParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "parse params: %v", err)
	}
	root, scope, err := wpCleanTarget(p.InstallPath, p.OSUser, p.DBName, p.InstallID)
	if err != nil {
		return nil, err
	}
	if !ulidRE.MatchString(p.PlanID) {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "plan_id must be a ULID")
	}
	ways := 0
	for _, given := range []bool{p.AllFixes, len(p.Items) > 0, len(p.Hosts) > 0} {
		if given {
			ways++
		}
	}
	if ways != 1 {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "name the items to apply, name hosts, or ask for all fixes: one of the three")
	}
	if len(p.Items) > wpCleanMaxItems || len(p.Hosts) > wpCleanMaxItems {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "too many items")
	}
	hosts := map[string]bool{} // a named host -> an item of the plan has it
	for _, h := range p.Hosts {
		if h = wpCleanHost(h); !wpCleanHostRe.MatchString(h) {
			return nil, wpCleanErr(agentwire.CodeInvalidArgument, "a host is not valid")
		}
		hosts[h] = false
	}
	for _, id := range p.Items {
		if !wpCleanItemIDRe.MatchString(id) {
			return nil, wpCleanErr(agentwire.CodeInvalidArgument, "an item id is not valid")
		}
	}
	unlock, err := wpCleanLock(p.InstallID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	var plan wpCleanStoredPlan
	if err := wpCleanReadJSON(filepath.Join(wpCleanRoot, p.InstallID, p.PlanID, "plan.json"), &plan); err != nil {
		return nil, wpCleanErr(agentwire.CodeNotFound, "plan %s was not found for this install", p.PlanID)
	}
	if plan.PlanID != p.PlanID || plan.InstallID != p.InstallID || plan.DBName != p.DBName || plan.InstallPath != root ||
		plan.OSUser != p.OSUser || !safeMySQLIdent(plan.Prefix) {
		return nil, wpCleanErr(agentwire.CodeFailedPrecondition, "plan %s was made for another install or database", p.PlanID)
	}
	if age := wpCleanNow().Sub(plan.CreatedAt); age > wpCleanPlanTTL || age < -time.Minute {
		return nil, wpCleanErr(agentwire.CodeFailedPrecondition, "plan %s is older than %d minutes; make a new plan",
			p.PlanID, int(wpCleanPlanTTL.Minutes()))
	}
	var dbIDs, muIDs []string
	picked := map[string]bool{}
	pick := func(id string) {
		if picked[id] {
			return
		}
		picked[id] = true
		if plan.Rows[id].Kind == agentwire.WPDBCleanKindMUPlugin {
			muIDs = append(muIDs, id)
		} else {
			dbIDs = append(dbIDs, id)
		}
	}
	// "All fixes" is siteurl and home, nothing else. An element in a post or
	// an option goes only when its item or its host is named: the plan also
	// holds embeds the site wants.
	for _, it := range plan.Items {
		row, ok := plan.Rows[it.ID]
		if !ok {
			continue
		}
		_, named := hosts[row.Host]
		switch row.Kind {
		case agentwire.WPDBCleanKindSiteURL:
			if p.AllFixes {
				pick(it.ID)
			}
		case agentwire.WPDBCleanKindPost, agentwire.WPDBCleanKindOption:
			if named {
				hosts[row.Host] = true
				pick(it.ID)
			}
		}
	}
	for h, found := range hosts {
		if !found {
			return nil, wpCleanErr(agentwire.CodeInvalidArgument, "no item of this plan removes an element on %s", h)
		}
	}
	for _, id := range p.Items {
		if _, ok := plan.Rows[id]; !ok {
			return nil, wpCleanErr(agentwire.CodeInvalidArgument, "%s is not an item of this plan that can be fixed", id)
		}
		pick(id)
	}
	if err := wpCleanRoomFor(0); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, wpCleanTimeout)
	defer cancel()

	out := &wpCleanOutcome{reasons: map[string]string{}}
	run := &wpCleanRun{RunID: ulid.Make().String(), PlanID: plan.PlanID, InstallID: p.InstallID, InstallPath: root, OSUser: p.OSUser,
		DBName: p.DBName, Prefix: plan.Prefix, CreatedAt: wpCleanNow().UTC(), Entries: []wpCleanRunEntry{}}
	runDir := ""
	// ensureRun makes the run's directory and stores the plan in it.
	ensureRun := func() error {
		if runDir != "" {
			return nil
		}
		dir, err := wpRepairEnsureRoot(wpCleanRoot, p.InstallID, run.RunID)
		if err != nil {
			return err
		}
		runDir = dir
		return wpCleanWriteJSON(filepath.Join(dir, "plan.json"), &plan)
	}
	dropRun := func() {
		if runDir != "" {
			_ = os.RemoveAll(runDir)
		}
	}
	var used int64 // bytes of old values this run saves

	if len(dbIDs) > 0 {
		var written []string
		err := wpCleanInTx(ctx, p.DBName, plan.Prefix, func(tx *sql.Tx, engines map[string]string) error {
			var pending []wpCleanPending
			taken := map[string]bool{} // rows an earlier item of this run writes
			for _, id := range dbIDs {
				row := plan.Rows[id]
				table, pk, column := wpCleanColumn(plan.Prefix, row.Kind)
				if !wpCleanDigitsRe.MatchString(row.PK) {
					out.skip(id, "the plan's row id is not a number")
					continue
				}
				if row.Kind == agentwire.WPDBCleanKindSiteURL && plan.SiteURLUncertain != "" {
					out.skip(id, "the site's address is not certain: set siteurl and home by hand")
					continue
				}
				if taken[table+" "+row.PK] {
					out.skip(id, "another item of this run changes the same row; plan again for this one")
					continue
				}
				taken[table+" "+row.PK] = true
				if engines[table] != "InnoDB" {
					out.skip(id, "the table's storage engine has no transactions")
					continue
				}
				cur, ok, err := wpCleanRead(ctx, tx, table, pk, column, row.PK, true)
				if err != nil {
					return err
				}
				if !ok || wpCleanSHA(cur) != row.OldSHA {
					out.skip(id, "the value changed since the plan")
					continue
				}
				val := []byte(plan.SiteURL)
				if row.Kind != agentwire.WPDBCleanKindSiteURL {
					val = wpCleanHTML(cur, plan.Domain, row.Host).out
				}
				if wpCleanSHA(val) != row.NewSHA {
					out.skip(id, "the fix is not the one the plan showed")
					continue
				}
				used += int64(len(cur))
				pending = append(pending, wpCleanPending{old: cur, new: val, entry: wpCleanRunEntry{ID: id, Kind: row.Kind, PK: row.PK,
					OldSHA: row.OldSHA, NewSHA: row.NewSHA, File: strconv.Itoa(len(pending))}})
			}
			if len(pending) == 0 {
				return nil
			}
			if used > wpCleanMaxRunBytes {
				return wpCleanErr(agentwire.CodeFailedPrecondition,
					"the old values of these items are larger than %d MiB together; apply fewer items at a time; nothing was changed",
					wpCleanMaxRunBytes>>20)
			}
			if err := wpCleanRoomFor(used); err != nil {
				return err
			}
			// The old values and the record of this run are on disk before
			// the first write.
			if err := ensureRun(); err != nil {
				return fmt.Errorf("save the old values: %w", err)
			}
			for _, pd := range pending {
				if err := wpCleanWriteFile(filepath.Join(runDir, "files", pd.entry.File), pd.old); err != nil {
					return fmt.Errorf("save the old values: %w", err)
				}
				run.Entries = append(run.Entries, pd.entry)
			}
			if err := wpCleanWriteJSON(filepath.Join(runDir, "run.json"), run); err != nil {
				return fmt.Errorf("save the old values: %w", err)
			}
			for _, pd := range pending {
				table, pk, column := wpCleanColumn(plan.Prefix, pd.entry.Kind)
				if err := wpCleanWrite(ctx, tx, table, pk, column, pd.entry.PK, pd.new); err != nil {
					return err
				}
				written = append(written, pd.entry.ID)
			}
			return nil
		})
		if errors.Is(err, errWPCleanCommit) && runDir != "" {
			// The old values stay: an undo of this run puts back whatever
			// the database did store.
			return nil, wpCleanErr(agentwire.CodeInternal, "apply the cleanup: %v. The changes may or may not be stored."+
				" The old values are kept as run %s: an undo of that run puts back what was changed", err, run.RunID)
		}
		if err != nil {
			dropRun()
			return nil, wpCleanFail("apply the cleanup (nothing was changed)", err)
		}
		out.done = append(out.done, written...)
	}
	for _, id := range muIDs {
		if err := ensureRun(); err != nil {
			out.skip(id, "the file could not be saved first")
			continue
		}
		entry := wpCleanRunEntry{ID: id, Kind: agentwire.WPDBCleanKindMUPlugin, Name: plan.Rows[id].Name,
			File: fmt.Sprintf("mu-%d", len(run.Entries))}
		n, err := wpCleanMUQuarantine(scope, root, &entry, filepath.Join(runDir, "files", entry.File), wpCleanMaxRunBytes-used)
		used += n
		if err != nil {
			out.skip(id, err.Error())
			continue
		}
		run.Entries = append(run.Entries, entry)
		out.done = append(out.done, id)
		if err := wpCleanWriteJSON(filepath.Join(runDir, "run.json"), run); err != nil {
			return nil, wpCleanErr(agentwire.CodeInternal, "record the moved file %s: %v", entry.Name, err)
		}
	}
	res := agentwire.WPDBCleanApplyResult{RunID: run.RunID, Applied: wpCleanList(out.done), Skipped: wpCleanList(out.skipped),
		SkipReasons: out.reasons, ObjectCacheDropIn: wpCleanObjectCache(scope, root)}
	if len(out.done) == 0 {
		dropRun()
		res.RunID = ""
	}
	return res, nil
}

// wpCleanInTx runs fn in the one transaction of an apply or undo, after the
// table check. An error from fn rolls everything back.
func wpCleanInTx(ctx context.Context, dbName, prefix string, fn func(*sql.Tx, map[string]string) error) error {
	conn, closeDB, err := wpCleanConnect(ctx, dbName)
	if err != nil {
		return err
	}
	defer closeDB()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the transaction: %w", err)
	}
	engines, err := wpCleanEngines(ctx, tx, dbName, prefix)
	if err == nil {
		err = fn(tx, engines)
	}
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: %v", errWPCleanCommit, err)
	}
	return nil
}

func wpCleanList(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// wpCleanObjectCache says whether the site has an object-cache drop-in.
func wpCleanObjectCache(scope *filesafe.Scope, root string) bool {
	li, err := scope.ExistsInScope(filepath.Join(root, "wp-content", "object-cache.php"))
	return err != nil || li != nil
}

func wpDBCleanUndoHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p agentwire.WPDBCleanUndoParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "parse params: %v", err)
	}
	root, scope, err := wpCleanTarget(p.InstallPath, p.OSUser, p.DBName, p.InstallID)
	if err != nil {
		return nil, err
	}
	if !ulidRE.MatchString(p.RunID) {
		return nil, wpCleanErr(agentwire.CodeInvalidArgument, "run_id must be a ULID")
	}
	unlock, err := wpCleanLock(p.InstallID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	runDir := filepath.Join(wpCleanRoot, p.InstallID, p.RunID)
	var run wpCleanRun
	if err := wpCleanReadJSON(filepath.Join(runDir, "run.json"), &run); err != nil {
		return nil, wpCleanErr(agentwire.CodeNotFound, "run %s was not found for this install", p.RunID)
	}
	if run.RunID != p.RunID || run.InstallID != p.InstallID || run.DBName != p.DBName || run.InstallPath != root ||
		run.OSUser != p.OSUser || !safeMySQLIdent(run.Prefix) {
		return nil, wpCleanErr(agentwire.CodeFailedPrecondition, "run %s belongs to another install or database", p.RunID)
	}
	ctx, cancel := context.WithTimeout(ctx, wpCleanTimeout)
	defer cancel()
	out := &wpCleanOutcome{reasons: map[string]string{}}
	// saved reads an entry's old bytes and checks them against the record.
	saved := func(e wpCleanRunEntry) ([]byte, bool) {
		if e.File == "" || filepath.Base(e.File) != e.File {
			return nil, false
		}
		b, err := os.ReadFile(filepath.Join(runDir, "files", e.File))
		return b, err == nil && wpCleanSHA(b) == e.OldSHA
	}
	var dbEntries, muEntries []wpCleanRunEntry
	for _, e := range run.Entries {
		if e.Kind == agentwire.WPDBCleanKindMUPlugin {
			muEntries = append(muEntries, e)
		} else {
			dbEntries = append(dbEntries, e)
		}
	}
	if len(dbEntries) > 0 {
		var restored []string
		err := wpCleanInTx(ctx, p.DBName, run.Prefix, func(tx *sql.Tx, engines map[string]string) error {
			for _, e := range dbEntries {
				table, pk, column := wpCleanColumn(run.Prefix, e.Kind)
				old, ok := saved(e)
				if !ok || !wpCleanDigitsRe.MatchString(e.PK) {
					out.skip(e.ID, "the saved value is missing or damaged")
					continue
				}
				if engines[table] != "InnoDB" {
					out.skip(e.ID, "the table's storage engine has no transactions")
					continue
				}
				cur, ok, err := wpCleanRead(ctx, tx, table, pk, column, e.PK, true)
				if err != nil {
					return err
				}
				if !ok || wpCleanSHA(cur) != e.NewSHA {
					out.skip(e.ID, "the value changed since the cleanup")
					continue
				}
				if err := wpCleanWrite(ctx, tx, table, pk, column, e.PK, old); err != nil {
					return err
				}
				restored = append(restored, e.ID)
			}
			return nil
		})
		if errors.Is(err, errWPCleanCommit) {
			return nil, wpCleanErr(agentwire.CodeInternal, "undo the cleanup: %v. The values may or may not be put back: run the undo again", err)
		}
		if err != nil {
			return nil, wpCleanFail("undo the cleanup (nothing was changed)", err)
		}
		out.done = append(out.done, restored...)
	}
	for _, e := range muEntries {
		data, ok := saved(e)
		if !ok || !wpCleanMUNameRe.MatchString(e.Name) {
			out.skip(e.ID, "the saved file is missing or damaged")
			continue
		}
		if err := wpCleanMURestore(scope, root, p.OSUser, e, data); err != nil {
			out.skip(e.ID, err.Error())
			continue
		}
		out.done = append(out.done, e.ID)
	}
	return agentwire.WPDBCleanUndoResult{Restored: wpCleanList(out.done), Skipped: wpCleanList(out.skipped),
		SkipReasons: out.reasons, ObjectCacheDropIn: wpCleanObjectCache(scope, root)}, nil
}

func init() {
	Default.Register(agentwire.WPDBCleanPlanCmd, wpDBCleanPlanHandler)
	Default.Register(agentwire.WPDBCleanApplyCmd, wpDBCleanApplyHandler)
	Default.Register(agentwire.WPDBCleanUndoCmd, wpDBCleanUndoHandler)
}
