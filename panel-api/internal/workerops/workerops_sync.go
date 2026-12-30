package workerops

// Piece 2c of GH #2878: what the reconciler, a suspension and a containment
// do to an account's workers. Every send goes through callApply, so the
// record of what the host was last given is right whichever door sent it.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// lastSent is, per job id, a hash of the last worker.apply params that
// succeeded. worker.apply of an unchanged enabled unit that is not active
// resets its failure count and starts it, so the reconciler must not send an
// apply every tick: it would restart a crash-looping worker each minute and
// defeat the unit's StartLimitBurst. It sends only when this hash differs.
//
// shortcut: in-memory, so a panel restart re-applies every worker once; move it to a column if that ever matters
var (
	lastSentMu sync.Mutex
	lastSent   = map[string]string{}
)

// paramsSig hashes what the host's unit and spec are built from: the owner,
// argv, env, workdir, restart policy, limits and the effective enabled flag.
// (AllowShellScripts is left out: a package without SSH already turns Enabled
// off.) The hash is kept in memory only.
func paramsSig(p agentwire.WorkerApplyParams) string {
	b, _ := json.Marshal(struct {
		JobID, Username string
		Argv            []string
		Env             map[string]string
		Workdir         string
		Restart         string
		RestartSec      int
		MemoryMaxMB     *int
		CPUQuotaPct     *int
		Enabled         bool
	}{p.JobID, p.Username, p.Argv, p.Env, p.Workdir, p.Restart, p.RestartSec, p.MemoryMaxMB, p.CPUQuotaPct, p.Enabled}) // map keys marshal sorted
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func rememberSent(id string, p agentwire.WorkerApplyParams) {
	lastSentMu.Lock()
	lastSent[id] = paramsSig(p)
	lastSentMu.Unlock()
}

// ForgetSent drops the record for a job whose unit was removed or whose state
// is unknown, so the next pass sends it again.
func ForgetSent(id string) { forgetSent(id) }

func forgetSent(id string) {
	lastSentMu.Lock()
	delete(lastSent, id)
	lastSentMu.Unlock()
}

func sentMatches(id string, p agentwire.WorkerApplyParams) bool {
	lastSentMu.Lock()
	defer lastSentMu.Unlock()
	sig, ok := lastSent[id]
	return ok && sig == paramsSig(p)
}

// Owner reads the account that owns a worker, with its Linux username.
// ErrUserNotFound for a missing user, ErrNoAccount for one without a Linux
// account, any other read error wrapped.
func Owner(ctx context.Context, d Deps, userID string) (*models.User, string, error) {
	if d.Users == nil {
		return nil, "", ErrDeps
	}
	return loadOwner(ctx, d.Users, userID)
}

// OwnerState is what the reconciler read for one owner this pass.
type OwnerState struct {
	Username string
	// Held: the account is suspended or a containment holds its workers.
	Held bool
	// AllowShell: the owner's package includes SSH now.
	AllowShell bool
}

// Converge brings worker w's unit in line with its row for the reconciler. It
// sends worker.apply only when the params it would send differ from the last
// ones that succeeded, or when onHost is false (the host list does not show
// the unit). The row is re-read under the account lock, so a pass working
// from an old list never undoes a newer edit or recreates a deleted worker.
// The send itself re-reads the hold right before the call.
func Converge(ctx context.Context, d Deps, w *models.BackgroundWorker, st OwnerState, onHost bool) (applied bool, err error) {
	if !d.wired() {
		return false, ErrDeps
	}
	defer LockAccount(w.UserID)()
	cur, err := d.Workers.FindByID(ctx, w.ID)
	if errors.Is(err, repository.ErrNotFound) {
		return false, nil // deleted since the pass listed it
	}
	if err != nil {
		return false, notFound(err)
	}
	on := cur.Enabled && st.AllowShell && !st.Held
	env, envErr := OpenEnv(d.SSOKey, cur.EnvEnc)
	if envErr != nil && on {
		return false, envErr
	}
	p := ApplyParams(cur, st.Username, env, st.AllowShell)
	p.Enabled = on
	// A held account's stop is sent on every pass: it is idempotent and never
	// restarts anything, and the record of what was sent cannot say what
	// another process (the CLI's suspend, a failed release) did to the host
	// since. Anything else is sent only when it changed.
	// shortcut: re-sent every pass, 2 systemctl calls per held worker per minute; add the unit's active state to worker.list if many held workers ever make the pass slow
	if onHost && !st.Held && sentMatches(cur.ID, p) {
		return false, nil
	}
	if envErr != nil {
		// Stopping matters more than the spec's env: the next apply that can
		// read the env writes it back.
		if err := callApply(ctx, d, cur, p, nil); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := applyRow(ctx, d, cur, st.Username, st.Held, env); err != nil {
		return false, err
	}
	return true, nil
}

// holdAllTimeout bounds one worker.hold_all call: the agent's 10 second grace
// for workers to exit, plus margin.
const holdAllTimeout = 30 * time.Second

// HoldAll stops all the account's background workers at once with one
// worker.hold_all call, whatever their number. The caller holds LockAccount.
func HoldAll(ctx context.Context, d Deps, username string) error {
	ctx, cancel := context.WithTimeout(ctx, holdAllTimeout)
	defer cancel()
	_, err := d.Agent.Call(ctx, "worker.hold_all", agentwire.WorkerUserParams{Username: username})
	return err
}

// HoldAllIfHeld is HoldAll for an account the caller read as held a while ago:
// under the account lock it reads the owner and the hold again, and sends
// nothing when the account was released since. A read error counts as held,
// because stopping is the safe side; username is then the caller's.
func HoldAllIfHeld(ctx context.Context, d Deps, userID, username string) error {
	if !d.wired() {
		return ErrDeps
	}
	defer LockAccount(userID)()
	isHeld := true
	if u, name, err := loadOwner(ctx, d.Users, userID); err == nil {
		username = name
		if h, err := held(ctx, d, u); err == nil {
			isHeld = h
		}
	}
	if !isHeld {
		return nil
	}
	return HoldAll(ctx, d, username)
}

// HoldWorkers takes every worker of the account off the host: one
// worker.hold_all call stops them all at once, then one worker.apply with
// Enabled=false per row makes the host state match the row, which stops the
// unit and its whole cgroup. The rows keep their enabled flag, so a release
// (or the reconciler, once no hold applies) brings them back. It returns one
// warning per row it could not stop and never aborts early.
func HoldWorkers(ctx context.Context, d Deps, userID, username string) []string {
	if d.Workers == nil || d.Agent == nil {
		return []string{"worker_hold_skipped: not wired"}
	}
	defer LockAccount(userID)()
	// The agent lists the units itself, so a failed rows read still stops them.
	var warns []string
	if err := HoldAll(ctx, d, username); err != nil {
		warns = append(warns, "worker_hold_all_failed: "+err.Error())
	}
	rows, err := d.Workers.ListByUserID(ctx, userID)
	if err != nil {
		return append(warns, "worker_hold_failed: "+err.Error())
	}
	for _, w := range rows {
		env, err := OpenEnv(d.SSOKey, w.EnvEnc)
		if err != nil {
			// Stopping matters more than the spec's env: the next apply that
			// can read the env writes it back.
			warns = append(warns, fmt.Sprintf("worker_hold_env_unreadable(%s): %v", w.ID, err))
			env = nil
		}
		p := ApplyParams(w, username, env, false)
		p.Enabled = false
		if err := callApply(ctx, d, w, p, env); err != nil {
			warns = append(warns, fmt.Sprintf("worker_hold_failed(%s): %v", w.ID, err))
		}
	}
	return warns
}

// ReleaseWorkers applies every worker of the account through the normal path,
// which reads the suspension and the containment again right before each
// call: nothing starts while either still holds, and a read error starts
// nothing. It returns one warning per row that failed.
func ReleaseWorkers(ctx context.Context, d Deps, userID string) []string {
	if !d.wired() {
		return []string{"worker_release_skipped: not wired"}
	}
	defer LockAccount(userID)()
	_, username, err := loadOwner(ctx, d.Users, userID)
	if err != nil {
		return []string{"worker_release_failed: " + err.Error()}
	}
	rows, err := d.Workers.ListByUserID(ctx, userID)
	if err != nil {
		return []string{"worker_release_failed: " + err.Error()}
	}
	var warns []string
	for _, w := range rows {
		if err := applyRow(ctx, d, w, username, false, nil); err != nil {
			warns = append(warns, fmt.Sprintf("worker_release_failed(%s): %v", w.ID, err))
		}
	}
	return warns
}

// HoldFunc and ReleaseFunc are HoldWorkers and ReleaseWorkers with d bound,
// in the shape suspendops.Deps and containops.Deps take.
func HoldFunc(d Deps) func(ctx context.Context, userID, username string) []string {
	return func(ctx context.Context, userID, username string) []string {
		return HoldWorkers(ctx, d, userID, username)
	}
}

func ReleaseFunc(d Deps) func(ctx context.Context, userID string) []string {
	return func(ctx context.Context, userID string) []string {
		return ReleaseWorkers(ctx, d, userID)
	}
}
