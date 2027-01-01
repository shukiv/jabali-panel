// Package workerops is the intake for background workers (GH #2878):
// validation, the SSH-package gate, the per-account cap, env sealing and the
// agent call's params. HTTP handlers and the reconciler call it; neither
// repeats a rule.
//
// Env values are secrets. No error, log line or audit entry built here
// contains one.
package workerops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/shlex"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/execspec"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/cronops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

// MaxWorkersPerAccount is how many workers one account may own when it has no
// hosting package to say otherwise.
const MaxWorkersPerAccount = int(models.NewPackageMaxBackgroundWorkers)

// MaxWorkersLimit is the highest value a hosting package may hold.
const MaxWorkersLimit = models.MaxBackgroundWorkersLimit

// workerCap is how many workers the account may own: the package's setting,
// or MaxWorkersPerAccount without a package.
func workerCap(pkg *models.HostingPackage) int {
	if pkg == nil {
		return MaxWorkersPerAccount
	}
	return int(pkg.MaxBackgroundWorkers)
}

const (
	DefaultRestart    = "on-failure"
	DefaultRestartSec = 5
)

// Sentinels the handlers map to responses. Messages carry no input values.
var (
	ErrNameInvalid       = errors.New("workerops: invalid worker name")
	ErrNameTaken         = errors.New("workerops: a worker with this name already exists")
	ErrCommandInvalid    = errors.New("workerops: invalid command")
	ErrWorkdirInvalid    = errors.New("workerops: invalid working directory")
	ErrEnvInvalid        = errors.New("workerops: invalid environment")
	ErrSpecInvalid       = errors.New("workerops: worker spec refused")
	ErrRestartInvalid    = errors.New("workerops: invalid restart policy")
	ErrRestartSecInvalid = errors.New("workerops: invalid restart delay")
	ErrMemoryInvalid     = errors.New("workerops: invalid memory limit")
	ErrCPUInvalid        = errors.New("workerops: invalid cpu limit")
	ErrShellNotAllowed   = errors.New("workerops: background workers need SSH access in the account's hosting package")
	ErrTooManyWorkers    = errors.New("workerops: worker limit reached")
	ErrNoSecretKey       = errors.New("workerops: no secret key to seal the environment")
	ErrUserNotFound      = errors.New("workerops: user not found")
	ErrNoAccount         = errors.New("workerops: user has no linux account")
	ErrDeps              = errors.New("workerops: dependencies not wired")
	ErrWorkerNotFound    = errors.New("workerops: worker not found")
	ErrWorkerDisabled    = errors.New("workerops: the worker is disabled")
	ErrAccountSuspended  = errors.New("workerops: the account is suspended")
	ErrAccountContained  = errors.New("workerops: the account is contained")
	// ErrAgentFailed wraps an agent error with env values scrubbed out.
	ErrAgentFailed = errors.New("workerops: agent call failed")
)

// Deps are the seams the operations need.
type Deps struct {
	Users    cronops.UserFinder
	Packages cronops.PackageFinder
	Workers  repository.BackgroundWorkerRepository
	// SSOKey seals env; nil means no key is configured.
	SSOKey *ssokey.Key
	// Agent runs the worker.* verbs. Required.
	Agent cronops.AgentCaller
	// Containments tells whether a containment holds the owner's workers.
	// Required: a nil repository is a wiring error, never "not held".
	Containments repository.AccountContainmentRepository
}

func (d Deps) wired() bool {
	return d.Users != nil && d.Workers != nil && d.Agent != nil && d.Containments != nil
}

// Input is what a caller supplies for a worker.
type Input struct {
	Name    string
	Command string
	Workdir string // empty: the account's home
	Env     map[string]string
	// Restart and RestartSec default to on-failure and 5 when zero.
	Restart     string
	RestartSec  int
	MemoryMaxMB *int
	CPUQuotaPct *int
}

// Checked is Input after validation: the parsed argv and defaults filled in.
type Checked struct {
	Argv       []string
	Workdir    string
	Env        map[string]string // nil when empty
	Restart    string
	RestartSec int
}

// HomeFor is the home of a tenant account.
func HomeFor(username string) string { return "/home/" + username }

// Validate checks in for the account username, whose package is pkg (nil =
// no package: caps are then not bounded by one). Nothing here touches the
// database or the host.
func Validate(in Input, username string, pkg *models.HostingPackage) (*Checked, error) {
	if err := cronvalidate.ValidateCronName(in.Name); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNameInvalid, err)
	}
	argv, err := parseCommand(in.Command)
	if err != nil {
		return nil, err
	}
	return validateParsed(in, argv, username, pkg)
}

// validateParsed is Validate for a command already split into argv (an update
// that keeps the stored command re-checks it against the current package).
func validateParsed(in Input, argv []string, username string, pkg *models.HostingPackage) (*Checked, error) {
	if err := cronvalidate.ValidateCronName(in.Name); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNameInvalid, err)
	}
	home := HomeFor(username)
	workdir, err := checkWorkdir(in.Workdir, home)
	if err != nil {
		return nil, err
	}
	if err := checkEnv(in.Env); err != nil {
		return nil, err
	}
	var env map[string]string
	if len(in.Env) > 0 {
		env = in.Env
	}
	// The same checks the agent and jabali-ssh-shell run, so a worker the
	// panel stores is one the agent installs.
	spec := execspec.Spec{V: execspec.Version, Argv: argv, Env: env, Workdir: workdir}
	if err := execspec.ValidateWorker(spec, home); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSpecInvalid, err)
	}
	if _, err := execspec.Encode(spec); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSpecInvalid, err)
	}
	c := &Checked{Argv: argv, Workdir: workdir, Env: env, Restart: in.Restart, RestartSec: in.RestartSec}
	if c.Restart == "" {
		c.Restart = DefaultRestart
	}
	switch c.Restart {
	case "always", "on-failure", "no":
	default:
		return nil, fmt.Errorf("%w: must be always, on-failure or no", ErrRestartInvalid)
	}
	if c.RestartSec == 0 {
		c.RestartSec = DefaultRestartSec
	}
	if c.RestartSec < 1 || c.RestartSec > 3600 {
		return nil, fmt.Errorf("%w: must be 1 to 3600 seconds", ErrRestartSecInvalid)
	}
	if m := in.MemoryMaxMB; m != nil {
		if *m < 16 || *m > 1048576 {
			return nil, fmt.Errorf("%w: must be 16 to 1048576 MB", ErrMemoryInvalid)
		}
		if pkg != nil && pkg.MemoryLimitMB > 0 && uint64(*m) > uint64(pkg.MemoryLimitMB) {
			return nil, fmt.Errorf("%w: the hosting package allows at most %d MB", ErrMemoryInvalid, pkg.MemoryLimitMB)
		}
	}
	if p := in.CPUQuotaPct; p != nil {
		if *p < 1 || *p > 6400 {
			return nil, fmt.Errorf("%w: must be 1 to 6400 percent", ErrCPUInvalid)
		}
		if pkg != nil && pkg.CPUQuotaPercent > 0 && uint64(*p) > uint64(pkg.CPUQuotaPercent) {
			return nil, fmt.Errorf("%w: the hosting package allows at most %d percent", ErrCPUInvalid, pkg.CPUQuotaPercent)
		}
	}
	return c, nil
}

// parseCommand splits one command string into argv. It never quotes the
// command back: argv often carries a token.
func parseCommand(cmd string) ([]string, error) {
	if strings.ContainsAny(cmd, "\x00\r\n") {
		return nil, fmt.Errorf("%w: contains a NUL, CR or LF", ErrCommandInvalid)
	}
	// shlex reads # as a comment and would drop the rest of the line.
	if strings.Contains(cmd, "#") {
		return nil, fmt.Errorf("%w: '#' is not allowed", ErrCommandInvalid)
	}
	argv, err := shlex.Split(cmd)
	if err != nil {
		return nil, fmt.Errorf("%w: unbalanced quote", ErrCommandInvalid)
	}
	if len(argv) == 0 || len(argv) > execspec.MaxWorkerArgs {
		return nil, fmt.Errorf("%w: must have 1 to %d arguments", ErrCommandInvalid, execspec.MaxWorkerArgs)
	}
	for _, a := range argv {
		if len(a) > execspec.MaxArgBytes {
			return nil, fmt.Errorf("%w: an argument is over %d bytes", ErrCommandInvalid, execspec.MaxArgBytes)
		}
	}
	if a := argv[0]; strings.Contains(a, "/") && !filepath.IsAbs(a) {
		return nil, fmt.Errorf("%w: the program must be a bare name or an absolute path", ErrCommandInvalid)
	}
	return argv, nil
}

func checkWorkdir(w, home string) (string, error) {
	if w == "" {
		return home, nil
	}
	if len(w) > execspec.MaxWorkdir {
		return "", fmt.Errorf("%w: longer than %d bytes", ErrWorkdirInvalid, execspec.MaxWorkdir)
	}
	if strings.ContainsAny(w, "\x00\r\n") {
		return "", fmt.Errorf("%w: contains a NUL, CR or LF", ErrWorkdirInvalid)
	}
	if !filepath.IsAbs(w) || filepath.Clean(w) != w {
		return "", fmt.Errorf("%w: must be a clean absolute path", ErrWorkdirInvalid)
	}
	if w != home && !strings.HasPrefix(w, home+"/") {
		return "", fmt.Errorf("%w: must be inside the account's home", ErrWorkdirInvalid)
	}
	return w, nil
}

// checkEnv never names a value, and names a variable only when it is valid.
func checkEnv(env map[string]string) error {
	if len(env) > execspec.MaxEnv {
		return fmt.Errorf("%w: at most %d variables", ErrEnvInvalid, execspec.MaxEnv)
	}
	for name, value := range env {
		// execspec.Validate runs the name rule and the reserved names too;
		// checking here gives the caller the sentinel, and its messages never
		// echo an invalid name.
		if err := execspec.Validate(execspec.Spec{V: execspec.Version, Argv: []string{"x"}, Env: map[string]string{name: ""}, Workdir: "/h"}, "/h"); err != nil {
			return fmt.Errorf("%w: a variable name is invalid or reserved", ErrEnvInvalid)
		}
		if strings.IndexByte(value, 0) >= 0 {
			return fmt.Errorf("%w: a value contains a NUL byte", ErrEnvInvalid)
		}
		if len(value) > execspec.MaxEnvValue {
			return fmt.Errorf("%w: a value is over %d bytes", ErrEnvInvalid, execspec.MaxEnvValue)
		}
	}
	return nil
}

// RequireShell is the gate for creating, enabling or starting a worker: the
// owner's package must include SSH. A NULL package denies (GH #282).
// Disabling and deleting never call it.
func RequireShell(ctx context.Context, users cronops.UserFinder, pkgs cronops.PackageFinder, userID string) error {
	if !cronops.ShellPolicy(ctx, users, pkgs, userID, false).ShellScripts {
		return ErrShellNotAllowed
	}
	return nil
}

// SealEnv seals env for env_enc: nil when env is empty, ErrNoSecretKey when
// there is env and no key. Plaintext is never returned or stored.
func SealEnv(key *ssokey.Key, env map[string]string) ([]byte, error) {
	if len(env) == 0 {
		return nil, nil
	}
	if key == nil {
		return nil, ErrNoSecretKey
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, errors.New("workerops: encode environment")
	}
	enc, err := key.Seal(raw)
	if err != nil {
		return nil, fmt.Errorf("workerops: seal environment: %w", err)
	}
	return enc, nil
}

// OpenEnv is SealEnv's inverse: nil for an empty env_enc.
func OpenEnv(key *ssokey.Key, enc []byte) (map[string]string, error) {
	if len(enc) == 0 {
		return nil, nil
	}
	if key == nil {
		return nil, ErrNoSecretKey
	}
	raw, err := key.Open(enc)
	if err != nil {
		return nil, fmt.Errorf("workerops: open environment: %w", err)
	}
	var env map[string]string
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, errors.New("workerops: decode environment")
	}
	return env, nil
}

var accountLocks sync.Map // user id -> *sync.Mutex

// LockAccount serializes everything that changes one account's workers on the
// host: create, update, delete, restart, and (piece 2c) suspend and contain.
// It is held across the agent call, so an apply that was decided before a
// delete or a hold cannot land after it. The lock is per process; the
// reconciler (a later piece) is what cleans a unit left by a crash between
// the row and the host.
func LockAccount(userID string) (unlock func()) {
	m, _ := accountLocks.LoadOrStore(userID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// loadOwner reads the owning account. A missing user is ErrUserNotFound; any
// other read error is returned wrapped (an internal error, never "not found").
func loadOwner(ctx context.Context, users cronops.UserFinder, userID string) (*models.User, string, error) {
	u, err := users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, "", ErrUserNotFound
		}
		return nil, "", fmt.Errorf("workerops: read user: %w", err)
	}
	if u == nil {
		return nil, "", ErrUserNotFound
	}
	username := ""
	if u.Username != nil {
		username = *u.Username
	}
	if err := cronvalidate.ValidateLinuxAccount(username); err != nil {
		return nil, "", ErrNoAccount
	}
	return u, username, nil
}

// held says whether the owner's workers must not run: the account is
// suspended or a containment holds them. A containment that cannot be read is
// an error, so callers store and send nothing.
func held(ctx context.Context, d Deps, u *models.User) (bool, error) {
	if u.Suspended {
		return true, nil
	}
	h, err := containops.CronHeld(ctx, d.Containments, u.ID)
	if err != nil {
		return true, fmt.Errorf("workerops: read containment: %w", err)
	}
	return h, nil
}

// holdErr is the refusal for a held account, nil when it is not held.
func holdErr(ctx context.Context, d Deps, u *models.User) error {
	if u.Suspended {
		return ErrAccountSuspended
	}
	h, err := held(ctx, d, u)
	if err != nil {
		return err
	}
	if h {
		return ErrAccountContained
	}
	return nil
}

// Create validates in, checks the gate, and stores a new worker for userID,
// then applies it. The cap is counted and the row inserted in one transaction
// that first locks the owner's users row, so two creates cannot both pass at
// the limit. A held owner (suspended, contained) gets the row and an apply
// with Enabled=false. An apply failure keeps the row, stores last_error and
// returns the row with an error that wraps ErrAgentFailed.
func Create(ctx context.Context, d Deps, userID string, in Input, enabled bool) (*models.BackgroundWorker, error) {
	if !d.wired() {
		return nil, ErrDeps
	}
	defer LockAccount(userID)()
	u, username, err := loadOwner(ctx, d.Users, userID)
	if err != nil {
		return nil, err
	}
	// The package is read before the gate: a read error is internal, where
	// the gate alone would answer "no SSH".
	pkg, err := packageOf(ctx, d.Packages, u)
	if err != nil {
		return nil, err
	}
	if err := RequireShell(ctx, d.Users, d.Packages, userID); err != nil {
		return nil, err
	}
	c, err := Validate(in, username, pkg)
	if err != nil {
		return nil, err
	}
	enc, err := SealEnv(d.SSOKey, c.Env)
	if err != nil {
		return nil, err
	}
	isHeld, err := held(ctx, d, u)
	if err != nil {
		return nil, err
	}
	w := &models.BackgroundWorker{
		ID: ids.NewULID(), UserID: userID, Name: in.Name, Argv: c.Argv, Workdir: c.Workdir,
		EnvEnc: enc, Restart: c.Restart, RestartSec: c.RestartSec,
		MemoryMaxMB: in.MemoryMaxMB, CPUQuotaPct: in.CPUQuotaPct, Enabled: enabled,
	}
	err = d.Workers.Transaction(ctx, func(tx repository.BackgroundWorkerRepository) error {
		if err := tx.LockOwner(ctx, userID); err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		n, err := tx.CountByUserID(ctx, userID)
		if err != nil {
			return err
		}
		// Only Create is refused at the cap. Workers above a cap that was
		// lowered later keep running; nothing stops or deletes them.
		limit := workerCap(pkg)
		if limit == 0 {
			return fmt.Errorf("%w: the hosting package includes no background workers", ErrTooManyWorkers)
		}
		if n >= int64(limit) {
			return ErrTooManyWorkers
		}
		return tx.Create(ctx, w)
	})
	if errors.Is(err, repository.ErrConflict) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, err
	}
	return w, applyRow(ctx, d, w, username, isHeld, c.Env)
}

// Patch is a partial update. A nil field keeps the stored value.
type Patch struct {
	Name, Command, Workdir, Restart *string
	// Env nil keeps the sealed env; a non-nil map (even empty) replaces it.
	Env        map[string]string
	RestartSec *int
	// MemoryMaxMB and CPUQuotaPct: 0 clears the cap.
	MemoryMaxMB, CPUQuotaPct *int
	Enabled                  *bool
}

// Update applies p to worker id with Create's validation, then re-applies it.
// Enabling (or editing an enabled worker) needs RequireShell; disabling never
// does. A hold read error changes nothing. The row is re-read and written
// under the owner's row lock, so two edits cannot overwrite each other.
func Update(ctx context.Context, d Deps, id string, p Patch) (*models.BackgroundWorker, error) {
	if !d.wired() {
		return nil, ErrDeps
	}
	first, err := d.Workers.FindByID(ctx, id)
	if err != nil {
		return nil, notFound(err)
	}
	defer LockAccount(first.UserID)()
	u, username, err := loadOwner(ctx, d.Users, first.UserID)
	if err != nil {
		return nil, err
	}
	pkg, err := packageOf(ctx, d.Packages, u)
	if err != nil {
		return nil, err
	}
	isHeld, err := held(ctx, d, u)
	if err != nil {
		return nil, err
	}
	// Read before the transaction opens: nothing else may query while the
	// owner's row is locked.
	shellErr := RequireShell(ctx, d.Users, d.Packages, first.UserID)
	var nw models.BackgroundWorker
	var env map[string]string
	err = d.Workers.Transaction(ctx, func(tx repository.BackgroundWorkerRepository) error {
		if err := tx.LockOwner(ctx, first.UserID); err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		old, err := tx.FindByID(ctx, id)
		if err != nil {
			return notFound(err)
		}
		nw = *old // the caller's row is never touched until the write succeeds
		env = p.Env
		if env == nil {
			if env, err = OpenEnv(d.SSOKey, old.EnvEnc); err != nil {
				return err
			}
		}
		in := Input{Name: old.Name, Workdir: old.Workdir, Env: env, Restart: old.Restart, RestartSec: old.RestartSec, MemoryMaxMB: old.MemoryMaxMB, CPUQuotaPct: old.CPUQuotaPct}
		if p.Name != nil {
			in.Name = *p.Name
		}
		if p.Workdir != nil {
			in.Workdir = *p.Workdir
		}
		if p.Restart != nil {
			in.Restart = *p.Restart
		}
		if p.RestartSec != nil {
			in.RestartSec = *p.RestartSec
		}
		if p.MemoryMaxMB != nil {
			in.MemoryMaxMB = zeroIsNil(*p.MemoryMaxMB)
		}
		if p.CPUQuotaPct != nil {
			in.CPUQuotaPct = zeroIsNil(*p.CPUQuotaPct)
		}
		argv := old.Argv
		if p.Command != nil {
			if argv, err = parseCommand(*p.Command); err != nil {
				return err
			}
		}
		c, err := validateParsed(in, argv, username, pkg)
		if err != nil {
			return err
		}
		if p.Enabled != nil {
			nw.Enabled = *p.Enabled
		}
		if nw.Enabled && shellErr != nil {
			return shellErr
		}
		if p.Env != nil {
			if nw.EnvEnc, err = SealEnv(d.SSOKey, c.Env); err != nil {
				return err
			}
		}
		nw.Name, nw.Argv, nw.Workdir = in.Name, c.Argv, c.Workdir
		nw.Restart, nw.RestartSec = c.Restart, c.RestartSec
		nw.MemoryMaxMB, nw.CPUQuotaPct = in.MemoryMaxMB, in.CPUQuotaPct
		return tx.Update(ctx, &nw)
	})
	switch {
	case errors.Is(err, repository.ErrConflict):
		return nil, ErrNameTaken
	case errors.Is(err, repository.ErrNotFound):
		return nil, ErrWorkerNotFound
	case err != nil:
		return nil, err
	}
	return &nw, applyRow(ctx, d, &nw, username, isHeld, env)
}

func zeroIsNil(v int) *int {
	if v == 0 {
		return nil
	}
	return &v
}

func notFound(err error) error {
	if errors.Is(err, repository.ErrNotFound) {
		return ErrWorkerNotFound
	}
	return fmt.Errorf("workerops: read worker: %w", err)
}

// Get returns worker id; ErrWorkerNotFound when there is none.
func Get(ctx context.Context, d Deps, id string) (*models.BackgroundWorker, error) {
	if d.Workers == nil {
		return nil, ErrDeps
	}
	w, err := d.Workers.FindByID(ctx, id)
	if err != nil {
		return nil, notFound(err)
	}
	return w, nil
}

// ListByUser returns the account's workers.
func ListByUser(ctx context.Context, d Deps, userID string) ([]*models.BackgroundWorker, error) {
	if d.Workers == nil {
		return nil, ErrDeps
	}
	return d.Workers.ListByUserID(ctx, userID)
}

// ListAll returns every account's workers.
func ListAll(ctx context.Context, d Deps) ([]*models.BackgroundWorker, error) {
	if d.Workers == nil {
		return nil, ErrDeps
	}
	return d.Workers.ListAll(ctx)
}

// Delete removes the worker's unit from the host first and deletes the row
// only when that succeeded, so no unit outlives its row. A unit that is
// already gone is a success (the agent treats it so).
func Delete(ctx context.Context, d Deps, id string) error {
	if !d.wired() {
		return ErrDeps
	}
	w, err := d.Workers.FindByID(ctx, id)
	if err != nil {
		return notFound(err)
	}
	defer LockAccount(w.UserID)()
	if w, err = d.Workers.FindByID(ctx, id); err != nil { // gone while we waited
		return notFound(err)
	}
	_, username, err := loadOwner(ctx, d.Users, w.UserID)
	if err != nil {
		return err
	}
	if _, err := d.Agent.Call(ctx, "worker.remove", agentwire.WorkerJobParams{JobID: w.ID, Username: username}); err != nil {
		return fmt.Errorf("%w: %w", ErrAgentFailed, err)
	}
	forgetSent(w.ID)
	if err := d.Workers.Delete(ctx, w.ID); err != nil {
		return fmt.Errorf("workerops: delete worker row: %w", err)
	}
	return nil
}

// Restart restarts a worker. Nothing reaches the agent when the worker is
// disabled, the package lacks SSH, or the account is suspended or contained.
func Restart(ctx context.Context, d Deps, w *models.BackgroundWorker) error {
	if !d.wired() {
		return ErrDeps
	}
	defer LockAccount(w.UserID)()
	w, err := d.Workers.FindByID(ctx, w.ID) // the row as it is now
	if err != nil {
		return notFound(err)
	}
	if !w.Enabled {
		return ErrWorkerDisabled
	}
	u, username, err := loadOwner(ctx, d.Users, w.UserID)
	if err != nil {
		return err
	}
	if err := RequireShell(ctx, d.Users, d.Packages, w.UserID); err != nil {
		return err
	}
	if err := holdErr(ctx, d, u); err != nil {
		return err
	}
	if _, err := d.Agent.Call(ctx, "worker.restart", agentwire.WorkerJobParams{JobID: w.ID, Username: username}); err != nil {
		return fmt.Errorf("%w: %w", ErrAgentFailed, err)
	}
	return nil
}

// Status asks the agent for the state of the account's workers.
func Status(ctx context.Context, d Deps, userID string) (json.RawMessage, error) {
	if !d.wired() {
		return nil, ErrDeps
	}
	_, username, err := loadOwner(ctx, d.Users, userID)
	if err != nil {
		return nil, err
	}
	out, err := d.Agent.Call(ctx, "worker.status", agentwire.WorkerUserParams{Username: username})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAgentFailed, err)
	}
	return out, nil
}

// MaxLogLines and DefaultLogLines bound worker.logs.
const (
	MaxLogLines     = 500
	DefaultLogLines = 100
)

// Logs reads the last lines of w's journal; lines outside 1..MaxLogLines get
// the default.
func Logs(ctx context.Context, d Deps, w *models.BackgroundWorker, lines int) (json.RawMessage, error) {
	if !d.wired() {
		return nil, ErrDeps
	}
	if lines < 1 {
		lines = DefaultLogLines
	}
	if lines > MaxLogLines {
		lines = MaxLogLines
	}
	_, username, err := loadOwner(ctx, d.Users, w.UserID)
	if err != nil {
		return nil, err
	}
	out, err := d.Agent.Call(ctx, "worker.logs", agentwire.WorkerLogsParams{JobID: w.ID, Username: username, Lines: lines})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAgentFailed, err)
	}
	return out, nil
}

// lastErrorMax is background_workers.last_error's VARCHAR(1024), in bytes.
const lastErrorMax = 1024

// scrubInputMax bounds the agent message scrub works on.
const scrubInputMax = 64 << 10

// applyRow sends worker.apply for w. The agent gets Enabled only when the row
// is enabled, the owner's package has SSH now, and nothing holds the account;
// the row itself is not changed by that. The hold is read once more right
// before the call (a read error sends a disabled apply and is returned). A
// failure keeps the row, stores a scrubbed last_error (that column alone) and
// returns ErrAgentFailed; a success clears last_error.
func applyRow(ctx context.Context, d Deps, w *models.BackgroundWorker, username string, wasHeld bool, env map[string]string) error {
	if env == nil {
		var err error
		if env, err = OpenEnv(d.SSOKey, w.EnvEnc); err != nil {
			return err
		}
	}
	var holdErr error
	isHeld := wasHeld
	if !isHeld {
		if u, err := d.Users.FindByID(ctx, w.UserID); err != nil || u == nil {
			isHeld, holdErr = true, fmt.Errorf("workerops: re-read user: %w", err)
		} else if isHeld, err = held(ctx, d, u); err != nil {
			holdErr = err
		}
	}
	allow := cronops.ShellPolicy(ctx, d.Users, d.Packages, w.UserID, false).ShellScripts
	p := ApplyParams(w, username, env, allow)
	p.Enabled = w.Enabled && allow && !isHeld
	if callErr := callApply(ctx, d, w, p, env); callErr != nil {
		return callErr
	}
	if holdErr != nil {
		return holdErr
	}
	if w.LastError != nil {
		w.LastError = nil
		if err := d.Workers.SetLastError(ctx, w.ID, nil); err != nil {
			return fmt.Errorf("workerops: clear last_error: %w", err)
		}
	}
	return nil
}

// callApply sends p. A failure stores a scrubbed last_error (that column
// alone), forgets what was last sent (the host state is unknown now, so the
// reconciler sends again) and returns ErrAgentFailed; a success records p as
// what the host has.
func callApply(ctx context.Context, d Deps, w *models.BackgroundWorker, p agentwire.WorkerApplyParams, env map[string]string) error {
	if _, err := d.Agent.Call(ctx, "worker.apply", p); err != nil {
		forgetSent(w.ID)
		msg := scrub(err.Error(), env)
		w.LastError = &msg
		_ = d.Workers.SetLastError(ctx, w.ID, &msg) // best effort: the apply error is the answer
		return fmt.Errorf("%w: %s", ErrAgentFailed, msg)
	}
	rememberSent(w.ID, p)
	return nil
}

// scrub removes every env value from msg in one pass (longest value first, so
// a value inside another still goes) and cuts it to last_error's size on a
// character boundary. The input is capped first; when it was, the tail an
// unfinished value could sit in is cut too, so no fragment of one is kept.
func scrub(msg string, env map[string]string) string {
	truncated := len(msg) > scrubInputMax
	if truncated {
		msg = msg[:scrubInputMax]
	}
	seen := map[string]bool{}
	var vals []string
	for _, v := range env {
		if v != "" && !seen[v] {
			seen[v] = true
			vals = append(vals, v)
		}
	}
	if len(vals) > 0 {
		sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
		pairs := make([]string, 0, 2*len(vals))
		for _, v := range vals {
			pairs = append(pairs, v, "***")
		}
		msg = strings.NewReplacer(pairs...).Replace(msg)
	}
	limit := lastErrorMax
	if truncated {
		if limit = len(msg) - execspec.MaxEnvValue; limit <= 0 {
			return "agent error (message too long)"
		}
		if limit > lastErrorMax {
			limit = lastErrorMax
		}
	}
	if len(msg) > limit {
		msg = msg[:limit]
		for len(msg) > 0 && !utf8.ValidString(msg) {
			msg = msg[:len(msg)-1]
		}
	}
	return msg
}

// packageOf is the owner's hosting package: nil when there is none (no
// package, or the row is gone), an error when it cannot be read.
func packageOf(ctx context.Context, pkgs cronops.PackageFinder, u *models.User) (*models.HostingPackage, error) {
	if pkgs == nil || u.PackageID == nil || *u.PackageID == "" {
		return nil, nil
	}
	if v := reflect.ValueOf(pkgs); v.Kind() == reflect.Ptr && v.IsNil() {
		return nil, nil
	}
	pkg, err := pkgs.FindByID(ctx, *u.PackageID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("workerops: read package: %w", err)
	}
	return pkg, nil
}

// ApplyParams builds the worker.apply call from a row and its opened env.
// allowShell is the gate's answer for the owner now; with it false the agent
// stops the unit even for an enabled row.
func ApplyParams(w *models.BackgroundWorker, username string, env map[string]string, allowShell bool) agentwire.WorkerApplyParams {
	if len(env) == 0 {
		env = nil // the size Validate measured
	}
	return agentwire.WorkerApplyParams{
		JobID: w.ID, Username: username, Argv: w.Argv, Env: env, Workdir: w.Workdir,
		Restart: w.Restart, RestartSec: w.RestartSec,
		MemoryMaxMB: w.MemoryMaxMB, CPUQuotaPct: w.CPUQuotaPct,
		Enabled: w.Enabled, AllowShellScripts: allowShell,
	}
}
