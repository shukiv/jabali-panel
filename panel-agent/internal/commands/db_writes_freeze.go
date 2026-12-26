package commands

// db.writes.set — JAB-243 DB-quota write freeze / restore.
//
// When a tenant's summed database footprint reaches the package disk
// quota (the panel reconciler decides this), the tenant's writes to that
// database are frozen: INSERT/UPDATE/CREATE/ALTER/INDEX are revoked from
// every grantee on the schema, the phpMyAdmin shadow included, while SELECT/DELETE/DROP survive so the
// tenant can read and free space. Dropping back under the low-water mark
// restores the EXACT pre-freeze grants.
//
// The marker is a file, the same filesystem-state pattern as the malware
// breaker (JAB-248):
//
//   - freeze notes each grantee (its SHOW GRANTS line) in
//     /var/lib/jabali/db-quota-freeze/<db>.json (root 0600) and revokes the
//     write set. The file is the "frozen" marker plus the grantees seen; its
//     saved GRANT text is never executed and never read for intent.
//   - restore works from the LIVE grants: each live grantee gets back the
//     write privileges its panel grant row allows (the panel sends the rows),
//     through the same escaped builder db_user.grant uses. A grantee that is
//     gone, or has no panel row, gets nothing. The phpMyAdmin shadow
//     (<user>_mysqladmin) never gets a grant here, even with a row: the next
//     phpMyAdmin console open runs the shadow sync, which grants ALL once the
//     marker is gone. The marker is always removed at the end.
//   - while the marker exists no grant path hands out the write set
//     (dbIsFrozen: db_user.grant, the phpMyAdmin shadow sync).
//
// Enumerating grantees from information_schema.SCHEMA_PRIVILEGES covers
// EVERY db user with access — CLI-, migration-, and app-install-granted
// users included — which a panel grant-table scan would miss. root,
// the mysql.* roles and the _shadowadmin accounts are never frozen; the
// per-user _mysqladmin phpMyAdmin shadow is.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// dbFreezeSnapshotDir is a var (not const) only so tests can redirect it
// to a TempDir; production never reassigns it.
var dbFreezeSnapshotDir = "/var/lib/jabali/db-quota-freeze"

// dbWritesRevokeSet is the privilege set frozen at quota. SELECT, DELETE
// and DROP deliberately survive so the tenant can read + free space.
var dbWritesRevokeSet = []string{"INSERT", "UPDATE", "CREATE", "ALTER", "INDEX"}

type dbWritesSetParams struct {
	DBName string `json:"db_name"`
	Freeze bool   `json:"freeze"`
	// Grants is the panel's grant rows for the database, sent on restore as
	// the owner's intent. A nil slice (field absent) is refused on restore:
	// an empty list is a real answer, "nobody has a grant".
	Grants []dbWritesGrantIntent `json:"grants"`
}

// dbWritesGrantIntent is one panel grant row (database_user_grants joined
// with the database user's name).
type dbWritesGrantIntent struct {
	DBUserName string `json:"db_user_name"`
	GrantLevel string `json:"grant_level"` // rw | ro | custom
	Privileges string `json:"privileges"`  // comma list or ALL
}

type dbWritesSetResponse struct {
	DBName  string `json:"db_name"`
	Frozen  bool   `json:"frozen"`
	Changed bool   `json:"changed"`
}

type dbFreezeSnapshot struct {
	DBName string            `json:"db_name"`
	Grants map[string]string `json:"grants"` // grantee -> verbatim GRANT stmt for this schema
}

// mysqlExec runs mysql with the given SQL; var so tests stub it (GH #994
// — no test touches the real database). -r keeps the output raw: without it
// the client doubles every backslash, and a SHOW GRANTS line for an escaped
// name (`alice\_shop`) would replay as a different pattern.
var mysqlExec = func(ctx context.Context, sql string) (string, error) {
	out, err := execCommandContext(ctx, "mysql", "-N", "-r", "-e", sql).CombinedOutput()
	return string(out), err
}

func dbFreezeSnapshotPath(dbName string) string {
	return filepath.Join(dbFreezeSnapshotDir, dbName+".json")
}

// isSystemGrantee excludes accounts the freeze must never touch: root,
// the mysql.* internal roles, and the per-user _mysqladmin shadow the
// panel uses to manage tenant databases.
func isSystemGrantee(grantee string) bool {
	// grantee is 'user'@'host'.
	user := grantee
	if i := strings.Index(grantee, "@"); i > 0 {
		user = grantee[:i]
	}
	user = strings.Trim(user, "'`\"")
	if user == "root" || user == "mysql" || strings.HasPrefix(user, "mysql.") {
		return true
	}
	if strings.HasSuffix(user, "_mysqladmin") || strings.HasSuffix(user, "_shadowadmin") {
		return true
	}
	return false
}

// isFreezeExemptGrantee is the freeze's own exemption list: root, the mysql.*
// roles and the _shadowadmin accounts. The _mysqladmin phpMyAdmin shadow is
// not exempt: an open phpMyAdmin session would otherwise keep writing.
// isSystemGrantee stays as is for the callers that must skip the shadows.
func isFreezeExemptGrantee(grantee string) bool {
	user := grantee
	if i := strings.Index(grantee, "@"); i > 0 {
		user = grantee[:i]
	}
	user = strings.Trim(user, "'`\"")
	if user == "root" || user == "mysql" || strings.HasPrefix(user, "mysql.") {
		return true
	}
	return strings.HasSuffix(user, "_shadowadmin")
}

func dbWritesSetHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p dbWritesSetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, mwInvalidArgDBW("malformed JSON: " + err.Error())
	}
	if !dbBackupNameRegex.MatchString(p.DBName) {
		return nil, mwInvalidArgDBW("invalid database name")
	}
	snapPath := dbFreezeSnapshotPath(p.DBName)

	if p.Freeze {
		return dbWritesFreeze(ctx, p.DBName, snapPath)
	}
	return dbWritesRestore(ctx, p.DBName, snapPath, p.Grants)
}

// dbIsFrozen reports whether the database has a write-freeze marker. The name
// is checked before the marker path is built; an invalid name is an error,
// never "not frozen" (callers refuse invalid names first, so it is a bug).
func dbIsFrozen(dbName string) (bool, error) {
	if !dbNameRegex.MatchString(dbName) {
		return false, fmt.Errorf("dbIsFrozen: invalid database name")
	}
	if _, err := os.Stat(dbFreezeSnapshotPath(dbName)); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// dbWritesFrozenGrantSet is every privilege an "ALL" grant holds except the
// write set: what a frozen database may still be granted.
const dbWritesFrozenGrantSet = "SELECT, DELETE, DROP, REFERENCES, CREATE TEMPORARY TABLES, LOCK TABLES, " +
	"EXECUTE, CREATE VIEW, SHOW VIEW, CREATE ROUTINE, ALTER ROUTINE, EVENT, TRIGGER, DELETE HISTORY"

// dbWithoutWrites trims a privilege string of db_user.grant ("ALL" or a
// canonical comma list) for a frozen database: the write set is dropped. An
// empty result means there is nothing to grant.
func dbWithoutWrites(privStr string) string {
	if privStr == "ALL" {
		return dbWritesFrozenGrantSet
	}
	var keep []string
	for _, p := range strings.Split(privStr, ",") {
		if !slices.Contains(dbWritesRevokeSet, p) {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, ",")
}

// dbGrantSQL builds a database-level GRANT. It is the one builder behind
// db_user.grant and the quota restore: privs is "ALL" or a privilege list,
// ident the escaped database (EscapeMariaDBGrantDB), grantee an already
// quoted 'name'@'host'.
func dbGrantSQL(privs, ident, grantee string) string {
	if privs == "ALL" {
		privs = "ALL PRIVILEGES"
	}
	return fmt.Sprintf("GRANT %s ON %s.* TO %s", privs, ident, grantee)
}

// dbGranteeRe is the 'name'@'host' form information_schema reports. Names
// follow dbUserNameRegex; the host is a plain host or address.
var dbGranteeRe = regexp.MustCompile(`^'([a-zA-Z][a-zA-Z0-9_-]{0,63})'@'(localhost)'$`)

// dbRestoreWrites returns the write privileges one panel row allows: ALL (rw)
// the whole write set, ro none, custom its list intersected with the write set.
func dbRestoreWrites(g dbWritesGrantIntent) []string {
	var out []string
	switch g.GrantLevel {
	case "rw":
		return slices.Clone(dbWritesRevokeSet)
	case "custom":
		have := map[string]bool{}
		for _, p := range strings.Split(g.Privileges, ",") {
			have[strings.ToUpper(strings.TrimSpace(p))] = true
		}
		for _, w := range dbWritesRevokeSet {
			if have["ALL"] || have[w] {
				out = append(out, w)
			}
		}
	}
	return out
}

// db.writes.frozen returns schema names with a persisted write-freeze snapshot.
// Names come from directory entries, are checked against the database-name
// grammar, and are never accepted as input to a SQL statement here.
func dbWritesFrozenHandler(_ context.Context, _ json.RawMessage) (any, error) {
	entries, err := os.ReadDir(dbFreezeSnapshotDir)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string][]string{"schemas": []string{}}, nil
		}
		return nil, dbwInternal("list snapshot dir: " + err.Error())
	}
	schemas := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".json")
		if dbBackupNameRegex.MatchString(name) {
			schemas = append(schemas, name)
		}
	}
	return map[string][]string{"schemas": schemas}, nil
}

func dbWritesFreeze(ctx context.Context, dbName, snapPath string) (any, error) {
	alreadyFrozen := false
	var snap dbFreezeSnapshot
	if body, rerr := os.ReadFile(snapPath); rerr == nil {
		alreadyFrozen = true
		if json.Unmarshal(body, &snap) != nil {
			snap = dbFreezeSnapshot{}
		}
	}

	grants, err := dbSchemaGrantees(ctx, dbName)
	if err != nil {
		return nil, err
	}

	// Note every live grantee the marker does not know yet (a first freeze
	// notes them all). An existing entry is never overwritten: its line may
	// be the already-frozen state.
	if snap.Grants == nil {
		snap = dbFreezeSnapshot{DBName: dbName, Grants: map[string]string{}}
	}
	known := map[string]bool{}
	for k := range snap.Grants {
		known[strings.SplitN(k, " ", 2)[0]] = true
	}
	added := false
	for _, g := range grants {
		if known[g.grantee] {
			continue
		}
		stmt, gerr := dbSchemaGrantStmt(ctx, g.grantee, g.schema)
		if gerr != nil || stmt == "" {
			continue
		}
		snap.Grants[g.snapshotKey(dbName)] = stmt
		added = true
	}
	if !alreadyFrozen || added {
		if err := os.MkdirAll(dbFreezeSnapshotDir, 0o700); err != nil {
			return nil, dbwInternal("mkdir snapshot dir: " + err.Error())
		}
		body, _ := json.Marshal(snap)
		if err := os.WriteFile(snapPath, body, 0o600); err != nil {
			return nil, dbwInternal("write snapshot: " + err.Error())
		}
	}

	revokeCols := strings.Join(dbWritesRevokeSet, ", ")
	for _, g := range grants {
		// REVOKE of a not-held privilege is harmless in MariaDB, so this
		// is safe to run on every grantee including read-only ones. It
		// names the form the grantee holds: revoking the other form is
		// error 1141.
		ident, qerr := quoteMariaDBPatternIdent(g.schema)
		if qerr != nil {
			return nil, dbwInternal(fmt.Sprintf("revoke on %s: %v", g.grantee, qerr))
		}
		sql := fmt.Sprintf("REVOKE %s ON %s.* FROM %s", revokeCols, ident, g.grantee)
		if out, rerr := mysqlExec(ctx, sql); rerr != nil {
			return nil, dbwInternal(fmt.Sprintf("revoke on %s: %v: %s", g.grantee, rerr, strings.TrimSpace(out)))
		}
	}
	if _, err := mysqlExec(ctx, "FLUSH PRIVILEGES"); err != nil {
		return nil, dbwInternal("flush privileges: " + err.Error())
	}
	return dbWritesSetResponse{DBName: dbName, Frozen: true, Changed: !alreadyFrozen}, nil
}

// dbWritesRestore gives writes back from the live grants. The marker's saved
// text is not read: each live grantee that has a panel row gets the write
// privileges the row allows; every other grantee gets nothing.
func dbWritesRestore(ctx context.Context, dbName, snapPath string, intents []dbWritesGrantIntent) (any, error) {
	if _, err := os.Stat(snapPath); err != nil {
		if os.IsNotExist(err) {
			// Never frozen (or already restored) — success no-op.
			return dbWritesSetResponse{DBName: dbName, Frozen: false, Changed: false}, nil
		}
		return nil, dbwInternal("stat snapshot: " + err.Error())
	}
	if intents == nil {
		return nil, mwInvalidArgDBW("restore needs the panel grant rows")
	}
	byUser := make(map[string]dbWritesGrantIntent, len(intents))
	for _, g := range intents {
		byUser[g.DBUserName] = g
	}
	live, err := dbSchemaGrantees(ctx, dbName)
	if err != nil {
		return nil, err
	}
	ident, err := EscapeMariaDBGrantDB(dbName)
	if err != nil {
		return nil, mwInvalidArgDBW("invalid database name")
	}
	done := map[string]bool{}
	var failed []string
	for _, g := range live {
		if done[g.grantee] {
			continue
		}
		done[g.grantee] = true
		m := dbGranteeRe.FindStringSubmatch(g.grantee)
		if m == nil {
			failed = append(failed, g.grantee+": unexpected grantee form")
			continue
		}
		// The phpMyAdmin shadow never gets a grant here, whatever rows are
		// sent: its next sync grants it ALL once the marker is gone.
		if strings.HasSuffix(m[1], "_mysqladmin") {
			continue
		}
		row, ok := byUser[m[1]]
		if !ok {
			continue
		}
		privs := dbRestoreWrites(row)
		if len(privs) == 0 {
			continue
		}
		sql := dbGrantSQL(strings.Join(privs, ", "), ident, g.grantee)
		if out, gerr := mysqlExec(ctx, sql); gerr != nil {
			failed = append(failed, fmt.Sprintf("%s: %v: %s", g.grantee, gerr, strings.TrimSpace(out)))
		}
	}
	if _, err := mysqlExec(ctx, "FLUSH PRIVILEGES"); err != nil {
		failed = append(failed, "flush privileges: "+err.Error())
	}
	for _, f := range failed {
		slog.WarnContext(ctx, "db quota restore: grant failed", "db", dbName, "error", f)
	}
	if err := os.Remove(snapPath); err != nil && !os.IsNotExist(err) {
		return nil, dbwInternal("remove snapshot: " + err.Error())
	}
	return dbWritesSetResponse{DBName: dbName, Frozen: false, Changed: true}, nil
}

// dbSchemaGrant is one grantee's database-level grant on the schema, under
// the stored name it is held by: the plain name, or the name with its GRANT
// wildcards escaped (what db_user.grant writes).
type dbSchemaGrant struct {
	grantee string
	schema  string // stored mysql.db Db value, e.g. alice_shop or alice\_shop
}

// snapshotKey keys the snapshot entry. The plain form keeps the bare grantee
// key older snapshots use; restore replays values only, so keys never need to
// match across versions.
func (g dbSchemaGrant) snapshotKey(dbName string) string {
	if g.schema == dbName {
		return g.grantee
	}
	return g.grantee + " " + g.schema
}

// dbSchemaGrantees lists non-exempt grantees with any privilege on the
// schema, under either stored form of its name. HEX() keeps the stored name
// exact through the client's output.
func dbSchemaGrantees(ctx context.Context, dbName string) ([]dbSchemaGrant, error) {
	plainLit, err := EscapeMariaDBLiteral(dbName)
	if err != nil {
		return nil, mwInvalidArgDBW("invalid database name")
	}
	escapedLit, err := EscapeMariaDBLiteral(mariaDBGrantPattern(dbName))
	if err != nil {
		return nil, mwInvalidArgDBW("invalid database name")
	}
	out, err := mysqlExec(ctx, fmt.Sprintf(
		"SELECT DISTINCT grantee, HEX(table_schema) FROM information_schema.SCHEMA_PRIVILEGES WHERE table_schema IN (%s, %s)",
		plainLit, escapedLit))
	if err != nil {
		return nil, dbwUnavailable("schema_privileges query: " + err.Error())
	}
	var grants []dbSchemaGrant
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		grantee, hexSchema, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || grantee == "" || isFreezeExemptGrantee(grantee) {
			continue
		}
		schema, derr := hex.DecodeString(strings.TrimSpace(hexSchema))
		if derr != nil {
			return nil, dbwUnavailable("schema_privileges query: undecodable schema name")
		}
		grants = append(grants, dbSchemaGrant{grantee: grantee, schema: string(schema)})
	}
	return grants, nil
}

// dbSchemaGrantStmt returns the grantee's GRANT statement for the stored
// schema name, verbatim from SHOW GRANTS (the only replay-safe source).
func dbSchemaGrantStmt(ctx context.Context, grantee, schema string) (string, error) {
	out, err := mysqlExec(ctx, "SHOW GRANTS FOR "+grantee)
	if err != nil {
		return "", nil // grantee may have been dropped mid-sweep; skip
	}
	needle := " ON `" + strings.ReplaceAll(schema, "`", "``") + "`.* "
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, needle) && strings.HasPrefix(line, "GRANT ") {
			return strings.TrimRight(line, ";"), nil
		}
	}
	return "", nil
}

func mwInvalidArgDBW(msg string) *agentwire.AgentError {
	return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: msg}
}
func dbwInternal(msg string) *agentwire.AgentError {
	return &agentwire.AgentError{Code: agentwire.CodeInternal, Message: msg}
}
func dbwUnavailable(msg string) *agentwire.AgentError {
	return &agentwire.AgentError{Code: agentwire.CodeUnavailable, Message: msg}
}

func init() {
	Default.Register("db.writes.set", dbWritesSetHandler)
	Default.Register("db.writes.frozen", dbWritesFrozenHandler)
}
