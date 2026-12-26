// Package dbops is the shared create/delete/list logic for user
// databases (M41 ADR target 0083).
//
// Both the REST handler at panel-api/internal/api/databases.go and
// the `jabali db` cobra subcommand at panel-api/cmd/server/db_cmd.go
// call into this package so validation, agent dispatch, prefix
// handling, and quota enforcement live in one place. Either caller
// is a thin wrapper that builds CreateInput / DeleteInput, calls
// the function, and renders the result in its own format (JSON
// envelope vs text/JSON for CLI).
//
// Error model: typed Err* sentinels so HTTP can map to status codes
// (errors.Is(err, ErrNameInvalid) → 400) and CLI can exit with
// distinct codes. Wrap with %w to preserve the chain.
package dbops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// AgentCaller is the slice of agent functionality dbops needs.
// Mirrors the interface used by eventsources so tests can supply
// a one-method fake without pulling in the full agent.Client.
type AgentCaller interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

// Deps wires the collaborator repos + the agent.
//
// Create needs Users, Packages, Databases and Agent (plus ServerSettings
// for the postgres gate). Delete additionally needs DatabaseGrants,
// DatabaseUsers and Installs so the deletion path owns attachment
// detection and grant teardown itself, rather than leaving those to
// whichever Adapter happened to remember them (JAB-275). A nil repo that
// an operation needs is ErrDeps — fail closed, never a silent skip of the
// attachment or grant step.
type Deps struct {
	Users          repository.UserRepository
	Packages       repository.PackageRepository
	Databases      repository.DatabaseRepository
	ServerSettings repository.ServerSettingsRepository
	// Delete-path collaborators.
	DatabaseGrants repository.DatabaseUserGrantRepository
	DatabaseUsers  repository.DatabaseUserRepository
	Installs       repository.ApplicationInstallRepository
	Agent          AgentCaller
	// Log is optional; when set, Delete records best-effort failures (a
	// grant revoke that did not take) that do not abort the operation.
	Log *slog.Logger
}

// logWarn guards the optional logger.
func logWarn(d Deps, msg string, args ...any) {
	if d.Log != nil {
		d.Log.Warn(msg, args...)
	}
}

// logInfo guards the optional logger. Used by the reassign path to record each
// completed row write so an operator can finish a rare mid-flight failure by
// hand (GH #1609).
func logInfo(d Deps, msg string, args ...any) {
	if d.Log != nil {
		d.Log.Info(msg, args...)
	}
}

// CreateInput is the shared input shape. Both callers (REST + CLI)
// build this from their own argument parsing.
//
// AsAdmin = true skips the username-prefix step (admin can create
// arbitrary DB names) and still enforces the engine + name regex
// gates. AsAdmin = false applies `<username>_` prefix to the raw
// name, matching the REST handler's pre-M41 behaviour exactly.
type CreateInput struct {
	UserID  string
	RawName string // user-supplied; gets prefixed when !AsAdmin
	Engine  string // "" → "mariadb", "mariadb", "postgres"
	AsAdmin bool
}

// DeleteInput identifies a database to drop. ID is the panel-side
// ULID — caller looks up by name → ID first if needed.
type DeleteInput struct {
	ID string
}

// nameRe is the per-spec database name regex shared by both callers.
// Lowercase start, alnum + underscore, 2-30 chars (leaves room
// for the username prefix at insert time).
var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,29}$`)

// Sentinel errors. Callers use errors.Is to map to HTTP / exit code.
var (
	ErrDeps           = errors.New("dbops: dependencies not wired")
	ErrUserNotFound   = errors.New("dbops: user not found")
	ErrUserNoUsername = errors.New("dbops: user has no Linux username")
	ErrNameInvalid    = errors.New("dbops: invalid database name")
	ErrEngineInvalid  = errors.New("dbops: invalid engine")
	ErrPostgresOff    = errors.New("dbops: postgres engine disabled in server_settings")
	ErrQuotaExceeded  = errors.New("dbops: package database quota exceeded")
	ErrNameTaken      = errors.New("dbops: database name already exists for user")
	ErrAgentFailed    = errors.New("dbops: agent dispatch failed")
	ErrInternal       = errors.New("dbops: internal error")
	ErrNotFound       = errors.New("dbops: database not found")
	// ErrAttached reports that the database still backs an application
	// install and must not be dropped until the app is torn down. Since
	// application_installs.db_id is ON DELETE CASCADE (migration 000107),
	// dropping the database row would silently delete the install row with
	// it — so the deletion path refuses up front. Match with errors.Is;
	// use errors.As on *AttachedError to recover the install id.
	ErrAttached = errors.New("dbops: database is attached to an application install")
)

// AttachedError carries the blocking install's id so an Adapter can tell
// the caller what to tear down first (REST surfaces it as the 409
// in_use_by_wordpress body). It satisfies errors.Is(err, ErrAttached).
type AttachedError struct{ InstallID string }

func (e *AttachedError) Error() string {
	return fmt.Sprintf("dbops: database is attached to application install %s", e.InstallID)
}
func (e *AttachedError) Is(target error) bool { return target == ErrAttached }
func (e *AttachedError) Unwrap() error        { return ErrAttached }

// DropDatabaseCommand returns the Agent command that drops a DATABASE for the
// given engine. MariaDB and PostgreSQL use distinct verbs, and getting it wrong
// is silent: db.drop reaches MariaDB, whose DROP DATABASE IF EXISTS succeeds on
// a name that was never there, so a Postgres database sent db.drop is orphaned
// on the host on the happy path (GH #1013). An unknown or empty engine falls to
// db.drop (MariaDB), preserving the historical default at every call site.
func DropDatabaseCommand(engine string) string {
	if engine == "postgres" {
		return "db.postgres.drop_db"
	}
	return "db.drop"
}

// BackupDatabaseCommand returns the Agent command that dumps a database for
// the given engine: pg_dump for Postgres, mysqldump otherwise. Both write the
// dump to the panel-readable staging dir and answer {path, size_bytes}.
// Shared by the REST handler and the CLI so neither sends a Postgres database
// to the MariaDB verb.
func BackupDatabaseCommand(engine string) string {
	if engine == "postgres" {
		return "db.postgres.backup"
	}
	return "db.backup"
}

// RestoreDatabaseCommand returns the Agent command that loads a dump into a
// database for the given engine. Postgres also needs the database's granted
// tenant roles (see PGGrantedRoles). Both verbs open the dump only under the
// restore staging roots and delete it after a successful load.
func RestoreDatabaseCommand(engine string) string {
	if engine == "postgres" {
		return "db.postgres.restore"
	}
	return "db.restore"
}

// PGGrantedRoles resolves the Postgres roles granted on a database for the
// restore post-pass (GH #1045): all is every granted postgres role, owner is
// a deterministic primary (the first granted role) that restored objects are
// reassigned to. Empty owner when the database has no postgres grants, or
// when a repo is nil or fails — the agent then leaves restored objects owned
// by postgres.
func PGGrantedRoles(ctx context.Context, grants repository.DatabaseUserGrantRepository, users repository.DatabaseUserRepository, dbID string) (owner string, all []string) {
	if grants == nil || users == nil {
		return "", nil
	}
	rows, err := grants.ListByDatabaseID(ctx, dbID)
	if err != nil {
		return "", nil
	}
	for _, g := range rows {
		u, uErr := users.FindByID(ctx, g.DatabaseUserID)
		if uErr != nil || u == nil || u.Engine != "postgres" || u.Username == "" {
			continue
		}
		all = append(all, u.Username)
	}
	if len(all) > 0 {
		owner = all[0]
	}
	return owner, all
}

// DropDatabaseHost drops the database named dbName on the host, dispatching the
// correct Agent command for engine (see DropDatabaseCommand). It is the single
// lifecycle operation that every deletion path routes its host-side DROP
// through — REST/CLI (Delete, below), account teardown (userops delete cascade),
// and application teardown (api/app_delete) — so the engine dispatch lives in
// exactly one place instead of being copied per cascade (JAB-275 AC6).
//
// It intentionally does NOT detect attachments, revoke grants, or touch panel
// metadata; those remain the caller's concern. An Agent failure is wrapped as
// ErrAgentFailed so a caller can errors.Is it; best-effort callers that only
// keep the panel row as a retry handle can simply test err != nil.
func DropDatabaseHost(ctx context.Context, agent AgentCaller, engine, dbName string) error {
	if _, err := agent.Call(ctx, DropDatabaseCommand(engine), map[string]any{
		"db_name": dbName,
	}); err != nil {
		return fmt.Errorf("%w: %v", ErrAgentFailed, err)
	}
	return nil
}

// DropDatabaseUserCommand returns the Agent command that drops a database LOGIN
// (a MariaDB user / a PostgreSQL role) for the given engine. Like the database
// verbs, the two engines diverge and getting it wrong is silent: db_user.drop
// reaches MariaDB, whose DROP USER IF EXISTS succeeds on a name that was never
// there, so a Postgres role sent db_user.drop is left live on the host (GH
// #1013). An unknown or empty engine falls to db_user.drop (MariaDB), preserving
// the historical default at every call site.
func DropDatabaseUserCommand(engine string) string {
	if engine == "postgres" {
		return "db.postgres.drop_role"
	}
	return "db_user.drop"
}

// dropDatabaseUserParams returns the payload the drop command expects. The key
// differs by engine and BOTH matter: a Postgres db.postgres.drop_role reads
// "role", while MariaDB db_user.drop reads "db_user_name". Sending the MariaDB
// shape to Postgres is a silent no-op even when the command name is right, so
// the picker and the payload are kept together here.
func dropDatabaseUserParams(engine, username string) map[string]any {
	if engine == "postgres" {
		return map[string]any{"role": username}
	}
	return map[string]any{"db_user_name": username}
}

// DropDatabaseUserHost drops the database login named username on the host,
// dispatching the correct Agent command and payload for engine (see
// DropDatabaseUserCommand / dropDatabaseUserParams). It is the sibling of
// DropDatabaseHost for the login half of a teardown: account teardown (userops
// delete cascade) and application teardown (api/app_delete) route their
// db-user/role drop through it so the engine dispatch lives in one place
// instead of being copied per cascade (JAB-275 AC6).
//
// A Postgres role that still owns objects cannot be dropped, so callers that
// tear down a paired database must drop the DATABASE first (which removes the
// role's owned objects) and the login second — the order the cascade already
// uses. Like DropDatabaseHost this op does not touch panel metadata; an Agent
// failure is wrapped as ErrAgentFailed so a caller can errors.Is it, and
// best-effort callers can simply test err != nil.
func DropDatabaseUserHost(ctx context.Context, agent AgentCaller, engine, username string) error {
	if _, err := agent.Call(ctx, DropDatabaseUserCommand(engine), dropDatabaseUserParams(engine, username)); err != nil {
		return fmt.Errorf("%w: %v", ErrAgentFailed, err)
	}
	return nil
}

// Create materialises a database and inserts the panel-side row.
// Returns the persisted *models.Database on success.
//
// Pipeline (matches the pre-M41 REST handler exactly so the
// behavioural change set is "REST + CLI now share code", not
// "REST + CLI behave subtly differently"):
//  1. validate input + load user
//  2. compute final prefixed name
//  3. quota check via package.MaxDatabases
//  4. collision check on (user_id, finalName)
//  5. engine gate (postgres requires server_settings)
//  6. agent.db.create / db.postgres.create_db
//  7. insert databases row, re-checking the quota under a row lock; on a
//     failed insert, drop the database step 6 made
func Create(ctx context.Context, d Deps, in CreateInput) (*models.Database, error) {
	if d.Users == nil || d.Packages == nil || d.Databases == nil || d.Agent == nil {
		return nil, ErrDeps
	}
	if in.UserID == "" || in.RawName == "" {
		return nil, fmt.Errorf("%w: user_id and name required", ErrNameInvalid)
	}
	if !nameRe.MatchString(in.RawName) {
		return nil, fmt.Errorf("%w: name must match ^[a-z][a-z0-9_]{1,29}$ (2-30 chars)", ErrNameInvalid)
	}
	engine := in.Engine
	if engine == "" {
		engine = "mariadb"
	}
	if engine != "mariadb" && engine != "postgres" {
		return nil, fmt.Errorf("%w: must be 'mariadb' or 'postgres'", ErrEngineInvalid)
	}

	user, err := d.Users.FindByID(ctx, in.UserID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("%w: load user: %v", ErrInternal, err)
	}
	if !in.AsAdmin && (user.Username == nil || *user.Username == "") {
		return nil, ErrUserNoUsername
	}

	// Quota check: the early answer before any agent call. The row insert
	// below re-checks it under a row lock, so creates at the same time can't
	// both take the last slot. A package that is set but can't be loaded
	// refuses the create rather than lifting the cap.
	maxDatabases, err := PackageLimit(ctx, d.Packages, user, MaxDatabases)
	if err != nil {
		return nil, err
	}
	if maxDatabases > 0 {
		count, err := d.Databases.CountByUserID(ctx, user.ID)
		if err != nil {
			return nil, fmt.Errorf("%w: count databases: %v", ErrInternal, err)
		}
		if count >= int64(maxDatabases) {
			return nil, fmt.Errorf("%w: %d/%d databases", ErrQuotaExceeded, count, maxDatabases)
		}
	}

	finalName := in.RawName
	if !in.AsAdmin {
		finalName = *user.Username + "_" + in.RawName
	}

	exists, err := d.Databases.ExistsByUserAndName(ctx, user.ID, finalName)
	if err != nil {
		return nil, fmt.Errorf("%w: collision check: %v", ErrInternal, err)
	}
	if exists {
		return nil, fmt.Errorf("%w: %q", ErrNameTaken, finalName)
	}

	// Postgres gate — server_settings flip required.
	if engine == "postgres" {
		if d.ServerSettings == nil {
			return nil, fmt.Errorf("%w: server_settings unwired", ErrInternal)
		}
		ss, sErr := d.ServerSettings.Get(ctx)
		if sErr != nil {
			return nil, fmt.Errorf("%w: server_settings: %v", ErrInternal, sErr)
		}
		if ss == nil || !ss.PostgresEnabled {
			return nil, ErrPostgresOff
		}
	}

	// Agent dispatch.
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if engine == "mariadb" {
		_, err = d.Agent.Call(agentCtx, "db.create", map[string]any{
			"db_name":   finalName,
			"charset":   "utf8mb4",
			"collation": "utf8mb4_unicode_ci",
		})
	} else {
		_, err = d.Agent.Call(agentCtx, "db.postgres.create_db", map[string]any{
			"db_name": finalName,
			"owner":   "postgres",
		})
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAgentFailed, err)
	}

	now := time.Now().UTC()
	charset, collation := "utf8mb4", "utf8mb4_unicode_ci"
	if engine == "postgres" {
		charset, collation = "UTF8", ""
	}
	row := &models.Database{
		ID:        ids.NewULID(),
		UserID:    user.ID,
		Name:      finalName,
		Engine:    engine,
		Charset:   charset,
		Collation: collation,
		CreatedAt: now,
		UpdatedAt: now,
	}
	var insertErr error
	if maxDatabases > 0 {
		insertErr = d.Databases.CreateWithinCap(ctx, row, maxDatabases)
	} else {
		insertErr = d.Databases.Create(ctx, row)
	}
	if insertErr != nil {
		// The engine database is already there, and it is ours: db.create
		// and db.postgres.create_db are a plain CREATE DATABASE, which fails
		// when the name exists, so a success above means this call made it,
		// empty. Drop it so a failed insert leaves no database without a row.
		// A fresh context, so a caller near its deadline still drops it.
		dropCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		dropErr := DropDatabaseHost(dropCtx, d.Agent, engine, finalName)
		cancel()
		if dropErr != nil && d.Log != nil {
			d.Log.Warn("database create: dropping the new database after a failed insert", "db", finalName, "engine", engine, "err", dropErr)
		}
		if errors.Is(insertErr, repository.ErrDatabaseCapExceeded) {
			return nil, fmt.Errorf("%w: %d databases", ErrQuotaExceeded, maxDatabases)
		}
		return nil, fmt.Errorf("%w: row insert: %v", ErrInternal, insertErr)
	}
	return row, nil
}

// Delete owns the complete database deletion path so the REST handler and
// the operator CLI produce the same transcript (JAB-275). It runs in three
// strictly ordered phases so no failure can half-tear-down the database:
//
//	Phase 0 — refuse (zero mutation): load the row, refuse with ErrAttached
//	  if an application install still backs it, then load its grants.
//	Phase 1 — host: load each grant's user and revoke MariaDB grants before
//	  dropping the schema on the engine the row was created with. Any revoke
//	  or drop failure returns ErrAgentFailed with the
//	  database row and all management metadata still intact, so the row stays
//	  the addressable handle and a retry is safe (db.drop / db.postgres.drop_db
//	  are DROP ... IF EXISTS, idempotent on a name that is already gone).
//	Phase 2 — metadata: delete the grant rows, then the database row. This
//	  runs only after the host drop succeeded; a failure here leaves the row
//	  in place for a durable retry.
//
// Engine dispatch is by row.Engine, never a hard-coded command, so a
// postgres row never reaches MariaDB (GH #1013).
func Delete(ctx context.Context, d Deps, in DeleteInput) error {
	if d.Databases == nil || d.Agent == nil ||
		d.DatabaseGrants == nil || d.DatabaseUsers == nil || d.Installs == nil {
		return ErrDeps
	}
	if in.ID == "" {
		return fmt.Errorf("%w: id required", ErrNotFound)
	}

	// Phase 0 — refuse, zero mutation.
	row, err := d.Databases.FindByID(ctx, in.ID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return ErrNotFound
		}
		return fmt.Errorf("%w: find: %v", ErrInternal, err)
	}
	inst, iErr := d.Installs.FindByDBID(ctx, row.ID)
	if iErr != nil && !errors.Is(iErr, repository.ErrNotFound) {
		return fmt.Errorf("%w: install probe: %v", ErrInternal, iErr)
	}
	if inst != nil {
		return &AttachedError{InstallID: inst.ID}
	}
	grants, err := d.DatabaseGrants.ListByDatabaseID(ctx, row.ID)
	if err != nil {
		return fmt.Errorf("%w: list grants: %v", ErrInternal, err)
	}

	// Phase 1 — host mutations.
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, g := range grants {
		u, uErr := d.DatabaseUsers.FindByID(ctx, g.DatabaseUserID)
		if errors.Is(uErr, repository.ErrNotFound) || (uErr == nil && (u == nil || u.Username == "")) {
			continue
		}
		if uErr != nil {
			return fmt.Errorf("%w: load database user %s: %v", ErrInternal, g.DatabaseUserID, uErr)
		}
		// MariaDB DROP DATABASE does not remove grants from mysql.db, so a
		// failed revoke must abort before the drop. The database row remains
		// the retryable handle; db_user.revoke treats an already absent grant
		// as success. PostgreSQL drops the database's privileges with its
		// schema, and the MariaDB revoke command cannot reach that engine.
		if row.Engine == "postgres" {
			continue
		}
		if _, rErr := d.Agent.Call(agentCtx, "db_user.revoke", map[string]any{
			"db_name":      row.Name,
			"db_user_name": u.Username,
			// The agent requires privileges; ALL removes whatever subset the user holds.
			"privileges": []string{"ALL"},
		}); rErr != nil {
			return fmt.Errorf("%w: %v", ErrAgentFailed, rErr)
		}
	}
	if err := DropDatabaseHost(agentCtx, d.Agent, row.Engine, row.Name); err != nil {
		return err
	}

	// Phase 2 — metadata cleanup, durably retryable.
	for _, g := range grants {
		if dErr := d.DatabaseGrants.Delete(ctx, g.ID); dErr != nil {
			return fmt.Errorf("%w: delete grant %s: %v", ErrInternal, g.ID, dErr)
		}
	}
	if err := d.Databases.Delete(ctx, row.ID); err != nil {
		return fmt.Errorf("%w: delete row: %v", ErrInternal, err)
	}
	return nil
}
