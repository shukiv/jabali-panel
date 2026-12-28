package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbreserve"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbshadow"
)

// db.connection_limits.apply puts a connection limit on database accounts the
// panel names, so one tenant cannot hold every connection of the server.
//
// The panel's converger sends the list; the agent never chooses names and
// never matches mysql.user by pattern. Every entry is checked on its own: a
// refused entry goes to "failed" and the rest still run, so one bad row never
// stops the limits of every other account. The ALTER carries only the limit,
// so a suspension lock, the password and the load account's LOCK stay as they
// are. An account that is missing is skipped, and one already at its limit
// gets no SQL.

type dbConnLimitMariaEntry struct {
	User  string `json:"user"`
	Limit int    `json:"limit"`
}

type dbConnLimitPGEntry struct {
	Role  string `json:"role"`
	Limit int    `json:"limit"`
}

type dbConnLimitsParams struct {
	MariaDB  []dbConnLimitMariaEntry `json:"mariadb"`
	Postgres []dbConnLimitPGEntry    `json:"postgres"`
}

// dbConnLimitsResponse lists accounts as "<engine>:<name>"; a failed entry is
// "<engine>:<name>: <reason>".
type dbConnLimitsResponse struct {
	Changed []string `json:"changed"`
	Skipped []string `json:"skipped"`
	Failed  []string `json:"failed"`
}

// dbConnLimitRun runs one statement on an engine ("mariadb" or "postgres")
// and returns what it printed, tab separated and without headers. The
// statement goes on stdin: a read over a whole server's names would not fit
// in one argv string. A var so tests stub it.
var dbConnLimitRun = func(ctx context.Context, engine, sql string) (string, error) {
	var cmd = sqlOnStdin(ctx, sql, "mysql", "-N", "-r")
	if engine == "postgres" {
		cmd = sqlOnStdin(ctx, sql, "sudo", "-u", "postgres", "psql", "-v", "ON_ERROR_STOP=1", "-XAtq", "-F", "\t", "-f", "-")
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func mariaLimitAlter(escapedUser string, limit int) string {
	return fmt.Sprintf("ALTER USER %s@'localhost' WITH MAX_USER_CONNECTIONS %d", escapedUser, limit)
}

func pgLimitAlter(quotedRole string, limit int) string {
	return fmt.Sprintf("ALTER ROLE %s CONNECTION LIMIT %d", quotedRole, limit)
}

// connLimitRefusal is why a name may not be limited here, or "". A name is a
// database user name or, for MariaDB only, the jb_s_ load-account name; the
// server's own accounts (internal/dbreserve) are refused. dbreserve holds
// every jb_s_* name, so the one that matches the load-account rule exactly is
// let through.
func connLimitRefusal(name string, engine string) string {
	if engine == "mariadb" && dbshadow.ScopedLoadName.MatchString(name) {
		return ""
	}
	if engine == "mariadb" && !dbUserNameRegex.MatchString(name) {
		return "invalid name"
	}
	if engine == "postgres" && !pgValidIdent(name) {
		return "invalid name"
	}
	if dbreserve.User(name) {
		return "one of this server's own database accounts"
	}
	return ""
}

func dbConnLimitsHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p dbConnLimitsParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("failed to parse params: %v", err)}
	}
	resp := dbConnLimitsResponse{Changed: []string{}, Skipped: []string{}, Failed: []string{}}

	type entry struct {
		name  string
		limit int
	}
	valid := func(engine, name string, limit int) bool {
		if limit < 1 || limit > maxConnectionLimit {
			resp.Failed = append(resp.Failed, engine+":"+name+": limit out of range")
			return false
		}
		if why := connLimitRefusal(name, engine); why != "" {
			resp.Failed = append(resp.Failed, engine+":"+name+": refused: "+why)
			return false
		}
		return true
	}
	var maria, pg []entry
	for _, e := range p.MariaDB {
		if valid("mariadb", e.User, e.Limit) {
			maria = append(maria, entry{e.User, e.Limit})
		}
	}
	for _, e := range p.Postgres {
		if valid("postgres", e.Role, e.Limit) {
			pg = append(pg, entry{e.Role, e.Limit})
		}
	}

	// read returns current limits by name for the entries: one query per
	// engine. A failed read fails that engine's entries only.
	read := func(engine string, es []entry, query string, quote func(string) (string, error)) (map[string]int, bool) {
		names := make([]string, len(es))
		for i, e := range es {
			q, err := quote(e.name)
			if err != nil {
				resp.Failed = append(resp.Failed, engine+":"+e.name+": invalid name")
				return nil, false
			}
			names[i] = q
		}
		out, err := dbConnLimitRun(ctx, engine, fmt.Sprintf(query, strings.Join(names, ",")))
		if err != nil {
			for _, e := range es {
				resp.Failed = append(resp.Failed, engine+":"+e.name+": read failed")
			}
			return nil, false
		}
		cur := map[string]int{}
		for _, ln := range strings.Split(out, "\n") {
			f := strings.Split(strings.TrimRight(ln, "\r"), "\t")
			if len(f) != 2 {
				continue
			}
			if n, err := strconv.Atoi(strings.TrimSpace(f[1])); err == nil {
				cur[f[0]] = n
			}
		}
		return cur, true
	}

	if len(maria) > 0 {
		cur, ok := read("mariadb", maria, "SELECT User, max_user_connections FROM mysql.user WHERE Host='localhost' AND User IN (%s)", EscapeMariaDBLiteral)
		if ok {
			for _, e := range maria {
				have, exists := cur[e.name]
				switch {
				case !exists:
					resp.Skipped = append(resp.Skipped, "mariadb:"+e.name)
				case have == e.limit:
					resp.Skipped = append(resp.Skipped, "mariadb:"+e.name)
				default:
					esc, _ := EscapeMariaDBLiteral(e.name)
					if _, err := dbConnLimitRun(ctx, "mariadb", mariaLimitAlter(esc, e.limit)); err != nil {
						resp.Failed = append(resp.Failed, "mariadb:"+e.name+": alter failed")
					} else {
						resp.Changed = append(resp.Changed, "mariadb:"+e.name)
					}
				}
			}
		}
	}
	if len(pg) > 0 {
		// pgValidIdent allows no quote, so a plain quote is a safe literal.
		lit := func(s string) (string, error) { return "'" + s + "'", nil }
		cur, ok := read("postgres", pg, "SELECT rolname, rolconnlimit FROM pg_roles WHERE rolname IN (%s)", lit)
		if ok {
			for _, e := range pg {
				have, exists := cur[e.name]
				switch {
				case !exists || have == e.limit:
					resp.Skipped = append(resp.Skipped, "postgres:"+e.name)
				default:
					if _, err := dbConnLimitRun(ctx, "postgres", pgLimitAlter(`"`+e.name+`"`, e.limit)); err != nil {
						resp.Failed = append(resp.Failed, "postgres:"+e.name+": alter failed")
					} else {
						resp.Changed = append(resp.Changed, "postgres:"+e.name)
					}
				}
			}
		}
	}
	return resp, nil
}

func init() {
	Default.Register("db.connection_limits.apply", dbConnLimitsHandler)
}
