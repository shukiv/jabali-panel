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
	"strings"

	"github.com/google/shlex"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/execspec"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/cronops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

// MaxWorkersPerAccount is how many workers one account may own.
const MaxWorkersPerAccount = 10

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
)

// Deps are the seams Create needs.
type Deps struct {
	Users    cronops.UserFinder
	Packages cronops.PackageFinder
	Workers  repository.BackgroundWorkerRepository
	// SSOKey seals env; nil means no key is configured.
	SSOKey *ssokey.Key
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
	if err := execspec.Validate(spec, home); err != nil {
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
	if len(argv) == 0 || len(argv) > execspec.MaxArgs {
		return nil, fmt.Errorf("%w: must have 1 to %d arguments", ErrCommandInvalid, execspec.MaxArgs)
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

// Create validates in, checks the gate, and stores a new worker for userID.
// The cap is counted and the row inserted in one transaction that first locks
// the owner's users row, so two creates cannot both pass at the limit.
func Create(ctx context.Context, d Deps, userID string, in Input, enabled bool) (*models.BackgroundWorker, error) {
	if d.Users == nil || d.Workers == nil {
		return nil, ErrDeps
	}
	u, err := d.Users.FindByID(ctx, userID)
	if err != nil || u == nil {
		return nil, ErrUserNotFound
	}
	username := ""
	if u.Username != nil {
		username = *u.Username
	}
	if err := cronvalidate.ValidateLinuxAccount(username); err != nil {
		return nil, ErrNoAccount
	}
	if err := RequireShell(ctx, d.Users, d.Packages, userID); err != nil {
		return nil, err
	}
	pkg := packageOf(ctx, d.Packages, u)
	c, err := Validate(in, username, pkg)
	if err != nil {
		return nil, err
	}
	enc, err := SealEnv(d.SSOKey, c.Env)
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
		if n >= MaxWorkersPerAccount {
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
	return w, nil
}

// packageOf is the owner's hosting package, nil when there is none.
func packageOf(ctx context.Context, pkgs cronops.PackageFinder, u *models.User) *models.HostingPackage {
	if pkgs == nil || u.PackageID == nil || *u.PackageID == "" {
		return nil
	}
	if v := reflect.ValueOf(pkgs); v.Kind() == reflect.Ptr && v.IsNil() {
		return nil
	}
	pkg, err := pkgs.FindByID(ctx, *u.PackageID)
	if err != nil {
		return nil
	}
	return pkg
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
