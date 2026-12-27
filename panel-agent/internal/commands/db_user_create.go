package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// dbUserCreateParams is the input shape for db_user.create.
type dbUserCreateParams struct {
	DBUserName string `json:"db_user_name"`
	// Password is the plaintext for normal panel-driven creation.
	Password string `json:"password,omitempty"`
	// PasswordHash is the mysql_native_password old-style hash
	// (`*` + 40 hex). Set ONLY by the M35 migration importer when
	// recreating the source-side MySQL user from a cpmove `mysql.sql`
	// grant so the migrated app's hardcoded creds keep working with
	// zero config rewrite. Mutually exclusive with Password.
	PasswordHash string `json:"password_hash,omitempty"`
	// CreateOnly creates the account only when none of this name exists, and
	// never changes one that does: the call fails with already_exists. A
	// backup restore sets it (GH #1993): an existing account is not the
	// restored row's to take over, whoever holds it.
	CreateOnly bool `json:"create_only,omitempty"`
	// ConnectionLimit, when > 0, is the account's MAX_USER_CONNECTIONS from
	// its first moment. Absent: no limit is set here and the panel's
	// connection-limit converger sets it.
	ConnectionLimit int `json:"connection_limit,omitempty"`
}

// maxConnectionLimit is the highest connection limit any verb accepts.
const maxConnectionLimit = 10000

// mariaLimitClause is " WITH MAX_USER_CONNECTIONS n" for n > 0, else "".
func mariaLimitClause(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" WITH MAX_USER_CONNECTIONS %d", n)
}

// nativePwdHashRe pins the supported hash format (mysql_native_password).
var nativePwdHashRe = regexp.MustCompile(`^\*[0-9A-Fa-f]{40}$`)

// dbUserCreateResponse is the output shape for db_user.create.
type dbUserCreateResponse struct {
	OK bool `json:"ok"`
}

// dbUserNameRegex validates MariaDB database user name format, for every
// db_user.* command. Must start with a letter, then letters, digits,
// underscores and hyphens: a tenant's names are <panel username>_<name>, and
// a panel username may hold "-". The name only ever reaches SQL as a quoted
// literal (EscapeMariaDBLiteral), so "-" cannot change a statement.
var dbUserNameRegex = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

func dbUserCreateHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p dbUserCreateParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	// Validate db_user_name format.
	if !dbUserNameRegex.MatchString(p.DBUserName) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid database user name",
		}
	}
	if err := reservedDBUserRefusal(p.DBUserName); err != nil {
		return nil, err
	}
	if err := reservedHelperSuffixRefusal(p.DBUserName); err != nil {
		return nil, err
	}
	if p.ConnectionLimit < 0 || p.ConnectionLimit > maxConnectionLimit {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "connection_limit out of range"}
	}

	if (p.Password == "" && p.PasswordHash == "") || (p.Password != "" && p.PasswordHash != "") {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "exactly one of password or password_hash must be provided",
		}
	}
	if p.PasswordHash != "" && !nativePwdHashRe.MatchString(p.PasswordHash) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid password_hash format (expected mysql_native_password '*' + 40 hex)",
		}
	}

	// Escape the username literal for the 'name'@'localhost' form.
	escapedUsername, err := EscapeMariaDBLiteral(p.DBUserName)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "invalid username",
		}
	}

	// Build the CREATE USER command. IF NOT EXISTS makes the M35
	// importer's repeat invocations idempotent (a re-run / resume
	// must not 1396 ER_CANNOT_USER on an already-created compat user).
	var sql string
	if p.CreateOnly {
		return dbUserCreateOnly(ctx, escapedUsername, p)
	}
	if p.PasswordHash != "" {
		// Migration-compat path. Hash format already validated above;
		// no escaping needed (hex + '*' is shell+SQL-safe and the
		// MariaDB grammar requires literal single-quotes around it).
		//
		// CREATE ... IF NOT EXISTS keeps resume idempotent, but on its own it
		// LEAVES an existing user's password untouched — and jabali's own dump
		// loop may have already created a panel-managed user of the SAME name
		// (whenever the target jabali username matches the source account
		// prefix, e.g. johnnyq_wp -> johnnyq_wp). Without the ALTER the source
		// hash then never lands and the migrated app authenticates with a fresh
		// random password instead of its original one (GH #633). ALTER forces
		// the hash on whether the user was just created or pre-existed; it is a
		// harmless re-set in the freshly-created case.
		sql = fmt.Sprintf(
			"CREATE USER IF NOT EXISTS %[1]s@'localhost' IDENTIFIED BY PASSWORD '%[2]s'; "+
				"ALTER USER %[1]s@'localhost' IDENTIFIED BY PASSWORD '%[2]s'%[3]s",
			escapedUsername,
			p.PasswordHash,
			mariaLimitClause(p.ConnectionLimit),
		)
	} else {
		escapedPassword, perr := EscapeMariaDBLiteral(p.Password)
		if perr != nil {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: "invalid password",
			}
		}
		sql = fmt.Sprintf(
			"CREATE USER IF NOT EXISTS %s@'localhost' IDENTIFIED BY %s%s",
			escapedUsername,
			escapedPassword,
			mariaLimitClause(p.ConnectionLimit),
		)
	}

	cmd := sqlOnStdin(ctx, sql, "mysql")
	if err := cmd.Run(); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: "failed to create user",
		}
	}

	return dbUserCreateResponse{OK: true}, nil
}

// dbUserCreateOnly runs db_user.create with create_only: a plain CREATE USER,
// which MariaDB refuses (1396) when the account exists.
func dbUserCreateOnly(ctx context.Context, escapedUsername string, p dbUserCreateParams) (any, error) {
	var sql string
	if p.PasswordHash != "" {
		// Format validated by the caller: '*' + 40 hex.
		sql = fmt.Sprintf("CREATE USER %s@'localhost' IDENTIFIED BY PASSWORD '%s'%s", escapedUsername, p.PasswordHash, mariaLimitClause(p.ConnectionLimit))
	} else {
		escapedPassword, err := EscapeMariaDBLiteral(p.Password)
		if err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid password"}
		}
		sql = fmt.Sprintf("CREATE USER %s@'localhost' IDENTIFIED BY %s%s", escapedUsername, escapedPassword, mariaLimitClause(p.ConnectionLimit))
	}
	out, err := sqlOnStdin(ctx, sql, "mysql").CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "ERROR 1396") {
			return nil, &agentwire.AgentError{Code: agentwire.CodeAlreadyExists, Message: "a MariaDB account with this name already exists"}
		}
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "failed to create user"}
	}
	return dbUserCreateResponse{OK: true}, nil
}

func init() {
	Default.Register("db_user.create", dbUserCreateHandler)
}
