// userops_lifecycle.go — JAB-190 (ADR-0164) extractions so the REST
// handlers and the automation API share ONE write path for password
// rotation, package assignment, and the destructive delete cascade.
//
// Every function here is a verbatim move of the logic that previously
// lived inline in panel-api/internal/api/users.go; behavior changes are
// bugs. The gin-specific parts (claims checks, JSON shapes) stay in the
// handlers — these functions speak typed sentinels.
package userops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbshadow"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dbops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ftpops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// LimitsReconciler is the narrow reconciler slice SetPackage needs
// (satisfied by *reconciler.Reconciler).
type LimitsReconciler interface {
	ReconcileUserLimits(ctx context.Context)
}

// Lifecycle sentinels. Callers map to HTTP codes:
// ErrNoKratosIdentity→409, ErrKratosUnavailable→503,
// ErrKratosSetPassword→502, ErrAgentPassword→502 (kratos already
// synced), ErrDockerTeardown→409.
var (
	ErrNoKratosIdentity  = errors.New("userops: user has no kratos identity")
	ErrKratosUnavailable = errors.New("userops: kratos client not wired")
	ErrKratosSetPassword = errors.New("userops: kratos set password failed")
	ErrAgentPassword     = errors.New("userops: agent password sync failed")
	// ErrAgentRelock: the password changed but the suspended account could not
	// be locked again, so it must not be reported as done.
	ErrAgentRelock = errors.New("userops: re-locking the suspended account failed")
)

// DockerTeardownError reports the docker apps whose host teardown failed
// during DeleteCascade. The user row is NOT deleted when this is returned
// (Gitea #532: never orphan live containers).
type DockerTeardownError struct {
	Slugs []string
}

func (e *DockerTeardownError) Error() string {
	return "userops: docker app teardown failed for " + strings.Join(e.Slugs, ", ")
}

// DBCleanupError reports database engine objects (MariaDB schemas + logins and
// the _mysqladmin shadow, plus the PostgreSQL _pgadmin shadow role) whose
// host-side drop failed during DeleteCascade. The user row is NOT deleted when
// this is returned: deleting it CASCADEs the databases/database_users metadata
// away, so a failed drop would strand the engine object on the host with no
// panel row left to name it — invisible to `jabali db list`, excluded from
// backups, grants still live (#1010 / db fix 541612543+4d455c150, originally
// inline in the delete handler; kept here so the automation delete path gets the
// same guarantee; JAB-289 added the PG shadow role). Retrying the delete is
// safe: the domain/docker/ACL steps are idempotent and re-list empty on the retry.
type DBCleanupError struct {
	Objects []string
}

// CronCleanupError reports root cron timers that could not be removed. The
// user row remains available for a retry.
type CronCleanupError struct {
	JobIDs []string
	Err    error
}

func (e *CronCleanupError) Error() string {
	msg := "userops: root cron cleanup failed for " + strings.Join(e.JobIDs, ", ")
	if e.Err != nil {
		return msg + ": " + e.Err.Error()
	}
	return msg
}

func (e *CronCleanupError) Unwrap() error { return e.Err }

func (e *DBCleanupError) Error() string {
	return "userops: host-side database engine drop failed for " + strings.Join(e.Objects, ", ")
}

// RotatePassword rotates a user's auth password. Order is load-bearing
// (moved verbatim from the REST update handler): length check
// (ErrPasswordTooLong, before anything changes) → bcrypt hash → Kratos
// SetPassword (authoritative post-M20; failure = old password keeps
// working) → agent user.password for non-admin OS accounts (failure =
// Kratos already rotated, DB hash intentionally NOT updated — matches
// the pre-extraction handler) → DB hash update.
//
// Owner re-authentication (current_password) is the REST handler's
// concern; callers of RotatePassword act with admin authority.
func RotatePassword(ctx context.Context, d Deps, user *models.User, password string) error {
	if d.Users == nil || d.BcryptCost == 0 {
		return ErrDeps
	}
	if err := CheckPasswordLength(password); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), d.BcryptCost)
	if err != nil {
		return fmt.Errorf("%w: bcrypt: %v", ErrInternal, err)
	}
	if user.KratosIdentityID == nil || *user.KratosIdentityID == "" {
		return ErrNoKratosIdentity
	}
	if d.KratosClient == nil {
		return ErrKratosUnavailable
	}
	kctx, kcancel := context.WithTimeout(ctx, 10*time.Second)
	if err := d.KratosClient.SetPassword(kctx, *user.KratosIdentityID, string(hash)); err != nil {
		kcancel()
		if d.Log != nil {
			d.Log.Warn("kratos SetPassword failed", "user_id", user.ID, "err", err)
		}
		// %w twice: callers can still tell a missing identity
		// (kratosclient.ErrIdentityNotFound) from any other refusal.
		return fmt.Errorf("%w: %w", ErrKratosSetPassword, err)
	}
	kcancel()
	if !user.IsAdmin && user.Username != nil && *user.Username != "" && user.LinuxUID == nil && d.Agent != nil {
		BackfillLinuxUID(ctx, d, user)
	}
	if !user.IsAdmin && user.Username != nil && *user.Username != "" && user.LinuxUID == nil {
		logWarn(d, "OS password sync skipped: account not recorded as created by the panel", "user_id", user.ID, "username", *user.Username)
	}
	if !user.IsAdmin && user.Username != nil && *user.Username != "" && user.LinuxUID != nil && d.Agent != nil {
		actx, acancel := context.WithTimeout(ctx, 10*time.Second)
		_, agentErr := d.Agent.Call(actx, "user.password", map[string]any{
			"username":     *user.Username,
			"password":     password,
			"expected_uid": *user.LinuxUID,
		})
		acancel()
		// chpasswd writes a new hash, which drops the lock a suspension put on
		// the account. Lock it again even when the password call failed (the
		// hash may still have changed), and detached from the caller's
		// cancellation so a closed request cannot leave the account open.
		if lockErr := RelockSuspended(ctx, d, user); lockErr != nil {
			return lockErr
		}
		if agentErr != nil {
			if d.Log != nil {
				d.Log.Warn("agent user.password failed", "user_id", user.ID, "err", agentErr)
			}
			return fmt.Errorf("%w: %v", ErrAgentPassword, agentErr)
		}
	}
	user.PasswordHash = string(hash)
	if err := d.Users.SetPasswordHash(ctx, user.ID, user.PasswordHash); err != nil {
		return fmt.Errorf("%w: persist hash: %v", ErrInternal, err)
	}
	return nil
}

// RelockSuspended locks the OS password of a suspended account again. Every
// path that writes a new OS password (chpasswd drops the lock) calls it right
// after. It does nothing for an active account, and it uses the agent's
// idempotent suspend verb, not the whole suspend cascade.
func RelockSuspended(ctx context.Context, d Deps, user *models.User) error {
	if !user.Suspended || d.Agent == nil || user.Username == nil || *user.Username == "" {
		return nil
	}
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := d.Agent.Call(lctx, "user.suspend", map[string]any{"username": *user.Username}); err != nil {
		if d.Log != nil {
			d.Log.Warn("agent user.suspend (re-lock) failed", "user_id", user.ID, "err", err)
		}
		return fmt.Errorf("%w: %v", ErrAgentRelock, err)
	}
	return nil
}

// ValidatePackage checks a non-empty package id resolves to a hosting
// package. Shared by the REST update handler and SetPackage.
func ValidatePackage(ctx context.Context, d Deps, packageID string) error {
	if d.Packages == nil {
		return fmt.Errorf("%w: packages repo not wired", ErrInternal)
	}
	if _, err := d.Packages.FindByID(ctx, packageID); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return ErrInvalidPackage
		}
		return fmt.Errorf("%w: load package: %v", ErrInternal, err)
	}
	return nil
}

// SetPackage assigns (or, with nil, clears) a user's hosting package and,
// on an actual change, kicks the limits reconciler so POSIX quota +
// cgroup drop-ins land without waiting for the next 60s tick — the same
// sequence the REST update handler performs.
func SetPackage(ctx context.Context, d Deps, user *models.User, packageID *string, rec LimitsReconciler) error {
	if d.Users == nil {
		return ErrDeps
	}
	// A reseller's own package goes only to that reseller's customers. The
	// users trigger (migration 000374) is the backstop; this gives the message.
	if packageID != nil && *packageID != "" {
		if err := CheckPackageOwner(ctx, d, *packageID, user.ParentUserID); err != nil {
			return err
		}
	}
	if user.ParentUserID != nil {
		if d.Resellers == nil {
			return ErrDeps
		}
		parent, err := d.Users.FindByID(ctx, *user.ParentUserID)
		if err != nil {
			return fmt.Errorf("load reseller for customer %q: %w", usernameOf(user), err)
		}
		if packageID != nil && *packageID != "" {
			if err := ValidatePackage(ctx, d, *packageID); err != nil {
				return err
			}
		}
		if err := d.Resellers.SetCustomerPackage(ctx, user.ID, packageID); err != nil {
			if errors.Is(err, repository.ErrQuotaAccounts) || errors.Is(err, repository.ErrQuotaDisk) || errors.Is(err, repository.ErrQuotaBandwidth) {
				return fmt.Errorf("%w: set package for customer %q of reseller %q: %v", ErrResellerQuotaExceeded, usernameOf(user), usernameOf(parent), err)
			}
			if errors.Is(err, repository.ErrPackageUnlimited) {
				return fmt.Errorf("%w: set package for customer %q of reseller %q: %v", ErrResellerPackageUnlimited, usernameOf(user), usernameOf(parent), err)
			}
			return fmt.Errorf("set package for customer %q of reseller %q: %w", usernameOf(user), usernameOf(parent), err)
		}
	}
	prev := ""
	if user.PackageID != nil {
		prev = *user.PackageID
	}
	next := ""
	if packageID != nil && *packageID != "" {
		if err := ValidatePackage(ctx, d, *packageID); err != nil {
			return err
		}
		user.PackageID = packageID
		next = *packageID
	} else {
		user.PackageID = nil
	}
	if user.ParentUserID == nil {
		if err := d.Users.SetPackageID(ctx, user.ID, user.PackageID); err != nil {
			if errors.Is(err, repository.ErrPackageOwnerMismatch) {
				return fmt.Errorf("persist package for %q: %w", usernameOf(user), err)
			}
			return fmt.Errorf("%w: persist package: %v", ErrInternal, err)
		}
	}
	if next != prev && rec != nil {
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			rec.ReconcileUserLimits(bgCtx)
		}()
	}
	return nil
}

// DeleteDeps carries the cascade-only collaborators DeleteCascade needs
// beyond Deps. All optional — nil skips that stage best-effort, exactly
// like the pre-extraction handler's nil checks.
type DeleteDeps struct {
	CronJobs      repository.CronJobRepository
	Databases     repository.DatabaseRepository
	DatabaseUsers repository.DatabaseUserRepository
	// FtpAccounts reaps the tenant's FTP/SFTP subaccounts on delete (JAB-265):
	// user_id is index-only with NO FK, and nothing else in the cascade touched
	// them, so a deleted tenant left live Unix credentials + jails + DB rows
	// orphaned (and the stray-alias reaper never swept them — it keys on a
	// MISSING row, but the rows survived). Optional: nil skips FTP reap.
	FtpAccounts repository.FtpAccountRepository
	// RevokeCacheACLs revokes the tenant's wp_<osuser> Redis cache ACLs
	// (GH #408 / ADR-0148). Passed as a callback so userops stays free of
	// the redis client dependency.
	RevokeCacheACLs func(ctx context.Context, osUser string) error
	// PythonApps lists the user's Python and Node.js apps, whose rows go
	// with their domains, so their units are removed at once rather than on
	// the reconciler's next sweep. Optional: nil leaves them to the sweep.
	PythonApps repository.PythonAppRepository
	// SyncOSTeardown removes the OS account (agent user.delete: FPM pools,
	// slice, account and home) before the user row, and fails the delete
	// with *OSTeardownError when that does not happen. A short-lived caller
	// must set it: the default runs the teardown in a goroutine after the row
	// delete, and a process that exits right after DeleteCascade returns (the
	// CLI) exits before that goroutine runs, leaving the tenant's
	// login-capable account and /home on the host. The long-running panel
	// leaves it false so a large home does not hold the HTTP request past its
	// write timeout.
	SyncOSTeardown bool
	// BackupSchedules lets the delete disable an account backup schedule whose
	// last listed account is being deleted: an empty list means "every
	// account", so leaving it enabled would back up every tenant. Optional:
	// nil skips the step.
	BackupSchedules repository.BackupScheduleRepository
	// Notify tells the admins about each schedule that was disabled. Optional.
	Notify ScheduleNotifier
}

// ScheduleNotifier publishes a notification (notifications.Queue satisfies it).
type ScheduleNotifier interface {
	Publish(ctx context.Context, env notifications.Envelope) (string, error)
}

// disableSchedulesOfLastAccount disables the account backup schedules that
// list only this user, before the row (and with it the list entry) goes. A
// failure stops the delete: an enabled schedule with an empty list backs up
// every tenant.
func disableSchedulesOfLastAccount(ctx context.Context, d Deps, dd DeleteDeps, userID string) error {
	if dd.BackupSchedules == nil {
		return nil
	}
	disabled, err := dd.BackupSchedules.DisableAccountSchedulesOfLastUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("%w: disable the backup schedules of the account: %v", ErrInternal, err)
	}
	for _, s := range disabled {
		logWarn(d, "backup schedule disabled: its last account is being deleted", "schedule_id", s.ID, "user_id", userID)
		if dd.Notify == nil {
			continue
		}
		nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_, _ = dd.Notify.Publish(nctx, notifications.Envelope{
			EventKind: "backup.fail",
			Severity:  "error",
			Title:     "Backup schedule disabled",
			Body: fmt.Sprintf("The account backup schedule %q (%s) was disabled because its last account was deleted; edit it to choose accounts or delete it.",
				s.CronExpr, s.ID),
		})
		cancel()
	}
	return nil
}

// OSTeardownError means the OS account could not be removed. It is returned
// only with SyncOSTeardown, before the user row is deleted, so the row stays
// and the delete can be run again.
type OSTeardownError struct {
	Username string
	Err      error
}

func (e *OSTeardownError) Error() string {
	return fmt.Sprintf("OS account %q could not be removed: %v", e.Username, e.Err)
}

func (e *OSTeardownError) Unwrap() error { return e.Err }

const (
	// A synchronous teardown removes the whole home before returning; give a
	// large one time to finish instead of reporting a failure the agent then
	// completes anyway.
	osTeardownSyncTimeout = 10 * time.Minute
)

// removeOSAccount runs the agent's user.delete for username and then asks
// the malware monitor to drop the home's watches. An account that does not
// exist counts as removed.
// RemoveOSAccount removes a panel-owned OS account and re-evaluates malware
// monitor watches after the attempt. It is shared by the delete path and the
// reconciler's durable retry worker.
func RemoveOSAccount(ctx context.Context, a AgentCaller, username string, uid uint32, timeout time.Duration) error {
	tctx, cancel := context.WithTimeout(ctx, timeout)
	_, err := a.Call(tctx, "user.delete", map[string]any{
		"username":     username,
		"remove_home":  true,
		"expected_uid": uid,
	})
	cancel()
	var ae *agentwire.AgentError
	if errors.As(err, &ae) && ae.Code == agentwire.CodeNotFound {
		err = nil
	}
	// M33: re-evaluate maldet inotify watches after teardown. Best-effort.
	rctx, rcancel := context.WithTimeout(ctx, 10*time.Second)
	defer rcancel()
	_, _ = a.Call(rctx, "security.malware.monitor.reload", map[string]any{})
	return err
}

// BackfillLinuxUID records an existing UID only after the agent confirms the
// account has the panel's home, tenant-range UID, and login shell.
func BackfillLinuxUID(ctx context.Context, d Deps, user *models.User) {
	if d.Agent == nil || d.Users == nil || user == nil || user.LinuxUID != nil || user.Username == nil || *user.Username == "" {
		return
	}
	name := *user.Username
	inspectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	raw, err := d.Agent.Call(inspectCtx, "user.inspect", map[string]string{"username": name})
	cancel()
	if err != nil {
		logWarn(d, "OS account left in place: could not verify panel ownership", "user_id", user.ID, "username", name, "err", err)
		return
	}
	var info struct {
		UID    uint32 `json:"uid"`
		Home   string `json:"home"`
		Shell  string `json:"shell"`
		UIDMin uint32 `json:"uid_min"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		logWarn(d, "OS account left in place: invalid ownership response", "user_id", user.ID, "username", name, "err", err)
		return
	}
	if info.Home != "/home/"+name || info.Shell != "/usr/local/bin/jabali-ssh-shell" || info.UID < info.UIDMin || info.UID == 0 {
		logWarn(d, "OS account left in place: account does not match panel provisioning", "user_id", user.ID, "username", name, "uid", info.UID, "uid_min", info.UIDMin, "home", info.Home, "shell", info.Shell)
		return
	}
	user.LinuxUID = &info.UID
	if err := d.Users.SetLinuxUID(ctx, user.ID, user.LinuxUID); err != nil {
		user.LinuxUID = nil
		logWarn(d, "OS account left in place: could not save verified UID", "user_id", user.ID, "username", name, "err", err)
		return
	}
	if d.Log != nil {
		d.Log.Info("backfilled verified Linux UID", "user_id", user.ID, "username", name, "uid", info.UID)
	}
}

// reapTenantFtpAccounts tears down every FTP/SFTP subaccount a tenant owns as
// part of DeleteCascade (JAB-265) through the FTP Account Lifecycle Module
// (JAB-276), which shares the host teardown with the per-account delete but
// keeps the cascade's policy: the row is deleted regardless of the host
// result, and failures are logged, never fail the user delete.
func reapTenantFtpAccounts(ctx context.Context, d Deps, dd DeleteDeps, userID, username string) {
	ftpops.ReapOwner(ctx, ftpops.Deps{
		Agent:    d.Agent,
		Accounts: dd.FtpAccounts,
		Users:    d.Users,
		Packages: d.Packages,
		Log:      d.Log,
	}, userID, username)
}

// DeleteCascade removes EVERYTHING a user owns, then the user row, then
// the OS account — a verbatim move of the REST delete handler's cascade
// (docs and scar-comments preserved there in spirit; see ADR-0164). With
// DeleteDeps.SyncOSTeardown the OS account goes before the row instead, and
// a failure returns *OSTeardownError with the row kept.
//
// Caller-side protections (self-delete, last-admin, authorization) are
// NOT here — handlers enforce them before calling. On a docker teardown
// failure the cascade stops BEFORE the user row is touched and returns
// *DockerTeardownError (Gitea #532).
//
// actor is recorded in the structured audit log line.
func DeleteCascade(ctx context.Context, d Deps, dd DeleteDeps, target *models.User, actor string) error {
	if d.Users == nil {
		return ErrDeps
	}
	suspendedHere, err := suspendResellerForDelete(ctx, d, target)
	if err != nil {
		return err
	}
	if err := deleteCascade(ctx, d, dd, target, actor); err != nil {
		if suspendedHere {
			return fmt.Errorf("%w (the delete suspended the reseller account %q and it stays suspended)", err, usernameOf(target))
		}
		return err
	}
	return nil
}

// deleteSuspendReason is the suspend reason a reseller account carries while
// its delete runs.
const deleteSuspendReason = "account delete in progress"

// suspendResellerForDelete closes a reseller account to new customers and
// packages before its delete starts: CreateCustomer and CreateResellerPackage
// refuse a suspended reseller under the reseller row lock. It refuses while
// the reseller has customers and changes nothing then. The customers are
// counted again after the suspend, for one created between the first count
// and the suspend; the suspend waits on the reseller row lock, so nothing
// gets in after it. It reports whether this call set the flag.
func suspendResellerForDelete(ctx context.Context, d Deps, target *models.User) (bool, error) {
	if target == nil || !target.IsReseller || target.IsAdmin || d.Resellers == nil {
		return false, nil
	}
	refused := func(count int64) error {
		return fmt.Errorf("%w: %s still has %d customer(s)", ErrResellerHasCustomers, usernameOf(target), count)
	}
	count, err := d.Resellers.CountCustomers(ctx, target.ID)
	if err != nil {
		return false, fmt.Errorf("count customers before deleting %q: %w", usernameOf(target), err)
	}
	if count > 0 {
		return false, refused(count)
	}
	suspendedHere := false
	if !target.Suspended {
		if err := d.Users.SetSuspended(ctx, target.ID, true, deleteSuspendReason); err != nil {
			return false, fmt.Errorf("suspend %q before deleting it: %w", usernameOf(target), err)
		}
		suspendedHere = true
	}
	// Counted again in every case: an admin can attach a customer to a
	// reseller that is already suspended.
	count, err = d.Resellers.CountCustomers(ctx, target.ID)
	if err == nil && count == 0 {
		return suspendedHere, nil
	}
	if err != nil {
		err = fmt.Errorf("count customers before deleting %q: %w", usernameOf(target), err)
	} else {
		err = refused(count)
	}
	if !suspendedHere {
		return false, err
	}
	// Not deleting after all: give the account back as it was.
	if undoErr := d.Users.SetSuspended(ctx, target.ID, false, ""); undoErr != nil {
		logError(d, "delete refused, and the reseller account could not be unsuspended", "user_id", target.ID, "err", undoErr)
		return false, fmt.Errorf("%w (the account stays suspended: %v)", err, undoErr)
	}
	return false, err
}

// containmentForDelete reports whether the target is contained and, when the
// async delete will write a teardown tombstone, the containment the tombstone
// carries. An unreadable row counts as contained (fail safe: egress on, no
// mail names). A row holding mail needs the account's mail names, built with
// the reconciler's builder; failing to build them returns an error so the
// delete stops before anything is changed.
func containmentForDelete(ctx context.Context, d Deps, dd DeleteDeps, target *models.User) (bool, *repository.TeardownContainment, error) {
	if target == nil || d.AccountContainments == nil {
		return false, nil, nil
	}
	row, err := d.AccountContainments.Get(ctx, target.ID)
	if errors.Is(err, repository.ErrNotFound) {
		return false, nil, nil
	}
	if err != nil {
		logWarn(d, "cascade delete: check containment — treating the account as contained", "user_id", target.ID, "err", err)
		row = &models.AccountContainment{UserID: target.ID, Egress: true}
	}
	tombstone := !dd.SyncOSTeardown && target.Username != nil && *target.Username != "" && target.LinuxUID != nil
	if !tombstone {
		return true, nil, nil
	}
	contain := &repository.TeardownContainment{Egress: row.Egress}
	if row.Mail {
		var names []string
		var leftOut []string
		var nErr error
		if d.Domains == nil || d.WebDomainAliases == nil {
			nErr = errors.New("domain or alias repository is not wired")
		} else {
			names, leftOut, nErr = containops.MailDomainNames(ctx, containops.MailNameDeps{
				Domains: d.Domains, Aliases: d.WebDomainAliases, Log: d.Log,
			}, []string{target.ID})
		}
		if errors.Is(nErr, containops.ErrTooManyMailNames) {
			logError(d, "cascade delete: too many contained mail domain names — delete not started",
				"user_id", target.ID, "err", nErr)
			return false, nil, fmt.Errorf("%w: containment: the account has more mail domain names than its containment can record; release its mail containment first, then delete (%v)", ErrInternal, nErr)
		}
		if nErr != nil {
			logError(d, "cascade delete: could not collect the contained mail domains — delete not started",
				"user_id", target.ID, "err", nErr)
			return false, nil, fmt.Errorf("%w: containment: could not record the contained mail domains; retry the delete (%v)", ErrInternal, nErr)
		}
		for _, lo := range leftOut {
			logWarn(d, "cascade delete: contained mail domain left out of the tombstone", "user_id", target.ID, "name", lo)
		}
		contain.MailDomains = names
	}
	return true, contain, nil
}

func deleteCascade(ctx context.Context, d Deps, dd DeleteDeps, target *models.User, actor string) error {
	// C2a/C2b-1: read the containment row before anything is changed. The FK
	// cascade deletes it with the user row, so the async path copies what it
	// holds onto the teardown tombstone: the account stays contained until its
	// Linux account is gone. The mail names are collected here, before the
	// domain cascade below deletes the domains they come from. A mail-name
	// failure aborts the delete while nothing has been touched.
	wasContained, tombstone, cErr := containmentForDelete(ctx, d, dd, target)
	if cErr != nil {
		return cErr
	}

	// Before anything is torn down: a schedule that lists only this account
	// must not be left enabled with an empty list ("every account").
	if err := disableSchedulesOfLastAccount(ctx, d, dd, target.ID); err != nil {
		return err
	}

	// The reseller's own packages go first, before any teardown below: their
	// owner foreign key is RESTRICT, so a package left behind would fail the
	// row delete after the account's files and services are already gone.
	if target != nil && !target.IsAdmin && (d.Resellers != nil || target.IsReseller) {
		if d.Resellers == nil {
			return ErrDeps
		}
		if err := d.Resellers.DeleteOwnedPackages(ctx, target.ID); err != nil {
			return fmt.Errorf("delete the packages of %q: %w", usernameOf(target), mapOwnedPackagesErr(err, target))
		}
	}
	id := target.ID

	// The user's apps, listed before their rows go with the domains below.
	var apps []*models.PythonApp
	if dd.PythonApps != nil {
		var err error
		if apps, err = dd.PythonApps.ListByUser(ctx, id); err != nil {
			logWarn(d, "cascade delete: list user apps failed — the reconciler removes their units", "user_id", id, "err", err)
		}
	}

	// Cascade-delete all domains owned by this user. DB first, then
	// out-of-band agent teardown via the reconciler. Best-effort: any
	// per-domain failure is logged, never fails the user delete.
	if d.Domains != nil {
		const batchSize = 500
		for {
			owned, _, err := d.Domains.ListByUserID(ctx, id, repository.ListOptions{Limit: batchSize})
			if err != nil {
				return fmt.Errorf("%w: list user domains: %v", ErrInternal, err)
			}
			if len(owned) == 0 {
				break
			}
			for i := range owned {
				dom := &owned[i]
				// JAB-236: the domain lifecycle module's durable delete —
				// tombstone before the row delete, teardown (Stalwart purge +
				// vhost + pdns zone) after it, retried by the reconciler if the
				// async attempt fails or the panel restarts mid-cascade.
				// Per-domain failure is logged, never fails the user delete.
				if _, err := domainops.Delete(ctx, domainDeleteDeps(d), dom.ID, dom.Name, true); err != nil {
					logWarn(d, "cascade delete: domain DB delete failed",
						"user_id", id, "domain_id", dom.ID, "domain", dom.Name, "err", err)
				}
			}
			if len(owned) < batchSize {
				break
			}
		}
	}

	// The apps' rows went with their domains, so no apply writes their units
	// back. Remove the units now: an enabled unit left with User=<this name>
	// fails at every boot, and would start as a later account given the same
	// name.
	if d.Agent != nil {
		for _, app := range apps {
			if _, err := d.Agent.Call(ctx, "app.python.remove", map[string]any{"app_id": app.ID}); err != nil {
				logWarn(d, "cascade delete: removing an app's unit failed — the reconciler removes it later", "user_id", id, "app_id", app.ID, "err", err)
			}
		}
	}

	// Capture username BEFORE deleting so the OS teardown works after the
	// DB row is gone. For admins, username is NULL.
	var username string
	if target.Username != nil {
		username = *target.Username
	}
	// Root jobs use system units and outlive the admin's database row unless
	// explicitly removed while the row is still the retry handle.
	if target.IsAdmin && dd.CronJobs == nil {
		return &CronCleanupError{JobIDs: []string{"list"}}
	}
	if target.IsAdmin && dd.CronJobs != nil {
		jobs, err := dd.CronJobs.ListByUserID(ctx, id)
		if err != nil {
			return &CronCleanupError{JobIDs: []string{"list"}, Err: fmt.Errorf("list user's cron jobs: %w", err)}
		}
		var failed []string
		for _, job := range jobs {
			if job.RunAsRoot {
				if d.Agent == nil {
					failed = append(failed, job.ID)
					continue
				}
				cronCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				_, err := d.Agent.Call(cronCtx, "cron.remove", map[string]any{"user_id": id, "username": "root", "job_id": job.ID, "run_as_root": true})
				cancel()
				if err != nil {
					failed = append(failed, job.ID)
				}
			}
		}
		if len(failed) > 0 {
			return &CronCleanupError{JobIDs: failed}
		}
	}
	if target.LinuxUID == nil && username != "" && !target.IsAdmin && d.Agent != nil {
		BackfillLinuxUID(ctx, d, target)
	}

	// JAB-265: reap the tenant's FTP/SFTP subaccounts BEFORE the OS user is
	// deleted (ftpaccount.delete resolves the tenant by name, which must still
	// exist).
	reapTenantFtpAccounts(ctx, d, dd, id, username)

	// The database and database_user drops both dispatch per engine through
	// dbops.DropDatabaseHost / DropDatabaseUserHost — two things differ per
	// engine and BOTH matter: the command name, and the payload key. Before
	// AC6 the MariaDB defaults were used for every row, so a Postgres role
	// survived the cascade — and because `db_user.drop` reaches MariaDB, whose
	// DROP USER IF EXISTS succeeds on a name that was never there, the failure
	// never surfaced (GH #1013).

	// Cascade-drop MariaDB schemas + grants BEFORE the panel row goes
	// (which CASCADEs the metadata rows). A failed drop is NOT best-effort:
	// collect the failures and abort before the row delete below, so the panel
	// row stays as the only handle on the orphaned MariaDB object (see
	// DBCleanupError).
	var undropped []string
	if dd.Databases != nil && d.Agent != nil && username != "" {
		const batchSize = 500
		for {
			dbs, _, dbErr := dd.Databases.ListByUserID(ctx, id, repository.ListOptions{Limit: batchSize})
			if dbErr != nil {
				undropped = append(undropped, "databases (list failed)")
				logError(d, "cascade delete: list user databases failed — aborting so the row stays addressable", "user_id", id, "err", dbErr)
				break
			}
			if len(dbs) == 0 {
				break
			}
			for i := range dbs {
				dbName := dbs[i].Name
				// Dispatch on the engine the row was created with. Sending
				// db.drop at a postgres row reaches MariaDB, whose
				// `DROP DATABASE IF EXISTS` cheerfully succeeds on a name that
				// was never there — so the abort below never fires and the real
				// Postgres database is orphaned on the HAPPY path, with the
				// panel row cascaded away behind it (GH #1013).
				//
				// databases.go's own delete already picks the command this way.
				// Route the drop through the one lifecycle operation so the
				// engine dispatch is not copied here (JAB-275 AC6); dropCmd is
				// the same command DropDatabaseHost sends, kept only to name it
				// in the failure log.
				dropCmd := dbops.DropDatabaseCommand(dbs[i].Engine)
				agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				dropErr := dbops.DropDatabaseHost(agentCtx, d.Agent, dbs[i].Engine, dbName)
				cancel()
				if dropErr != nil {
					undropped = append(undropped, dbName)
					logError(d, "cascade delete: database drop failed — aborting so the row stays addressable",
						"user_id", id, "db_name", dbName, "engine", dbs[i].Engine, "cmd", dropCmd, "err", dropErr)
				}
			}
			if len(dbs) < batchSize {
				break
			}
		}
	}
	if dd.DatabaseUsers != nil && d.Agent != nil && username != "" {
		const batchSize = 500
		for {
			dbus, _, duErr := dd.DatabaseUsers.ListByUserID(ctx, id, repository.ListOptions{Limit: batchSize})
			if duErr != nil {
				undropped = append(undropped, "database users (list failed)")
				logError(d, "cascade delete: list user database_users failed — aborting so the row stays addressable", "user_id", id, "err", duErr)
				break
			}
			if len(dbus) == 0 {
				break
			}
			for i := range dbus {
				duName := dbus[i].Username
				// Only a row that alone names its account drops it. Another
				// row for the same account, or a sign-in account's name, means
				// the account may be another tenant's: the row goes with the
				// user, the account stays.
				sole, soleErr := dbops.SoleAccountRow(ctx, dd.DatabaseUsers, dbus[i].Engine, duName)
				if soleErr != nil {
					undropped = append(undropped, duName)
					logError(d, "cascade delete: database user owner check failed — aborting so the row stays addressable",
						"user_id", id, "db_user_name", duName, "engine", dbus[i].Engine, "err", soleErr)
					continue
				}
				if !sole {
					logWarn(d, "cascade delete: database user account not solely this row's — row removed, account kept",
						"user_id", id, "db_user_name", duName, "engine", dbus[i].Engine)
					continue
				}
				// A Postgres ROLE is not dropped by db_user.drop, and the
				// payload key differs too. Route the login drop through the one
				// lifecycle operation so the engine dispatch is not copied here
				// (JAB-275 AC6); cmd is the same command DropDatabaseUserHost
				// sends, kept only to name it in the failure log. The databases
				// loop above already ran, so a Postgres role no longer owns its
				// database and DROP ROLE can succeed.
				cmd := dbops.DropDatabaseUserCommand(dbus[i].Engine)
				agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				dropErr := dbops.DropDatabaseUserHost(agentCtx, d.Agent, dbus[i].Engine, duName)
				cancel()
				if dropErr != nil {
					undropped = append(undropped, duName)
					logError(d, "cascade delete: database user drop failed — aborting so the row stays addressable",
						"user_id", id, "db_user_name", duName, "engine", dbus[i].Engine, "cmd", cmd, "err", dropErr)
				}
			}
			if len(dbus) < batchSize {
				break
			}
		}
	}

	// Drop the per-user MariaDB shadow-admin (<osuser>_mysqladmin) — not a
	// database_users row, so the loop above never reaps it. db_user.drop is
	// an idempotent DROP USER IF EXISTS; no shadow account = harmless no-op.
	// The name is derived, never read from the row: users.mysqladmin_username
	// can arrive from an uploaded backup, and a forged one would drop another
	// account's login. No name is asked when the agent never makes a shadow
	// for the username (one starting with "_"): db_user.drop refuses such a
	// name, and asking it anyway kept the account from ever being deleted.
	if d.Agent != nil && username != "" {
		derived := username + dbshadow.MysqladminSuffix
		stored := ""
		if target.MysqladminUsername != nil {
			stored = *target.MysqladminUsername
		}
		if _, droppable := dbshadow.MysqladminUser(username); droppable {
			agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, dropErr := d.Agent.Call(agentCtx, "db_user.drop", map[string]any{"db_user_name": derived})
			cancel()
			if dropErr != nil {
				// Counts toward the abort like any other login: it has a valid
				// password and is not a database_users row, so nothing downstream
				// would ever find it again — the exact orphan class this guards.
				undropped = append(undropped, derived)
				logError(d, "cascade delete: mysqladmin shadow drop failed — aborting so the login is not orphaned",
					"user_id", id, "mysqladmin_user", derived, "err", dropErr)
			}
		} else if stored == derived {
			// A rename onto a username starting with "_" renames the shadow
			// with it (db.rename_user allows a leading "_"), but db_user.drop
			// refuses that name. Keep the account rather than orphan a live
			// login.
			undropped = append(undropped, derived)
			logError(d, "cascade delete: mysqladmin shadow name the agent cannot drop — aborting so the login is not orphaned",
				"user_id", id, "mysqladmin_user", derived)
		}
		if stored != "" && stored != derived {
			logWarn(d, "cascade delete: stored mysqladmin name is not this account's — not dropped",
				"user_id", id, "mysqladmin_user", stored)
		}
	}

	// Drop the per-user PostgreSQL shadow-admin ROLE (<osuser>_pgadmin) — the
	// Adminer-SSO counterpart to the MariaDB _mysqladmin shadow above (JAB-289).
	// Like it, the role is not a database_users row, so the reap loop never
	// touches it; unlike it, it lives on Postgres, so db_user.drop (MariaDB)
	// would never reach it. Left unreaped, deleting a tenant who used Adminer
	// SSO against Postgres orphaned a live LOGIN role with a decryptable
	// password (pgadmin_password_enc) — the same orphan class this guards.
	//
	// Guarded on a provisioned pgadmin_username: only PG-SSO tenants have one,
	// and the guard also avoids calling db.postgres.drop_role on boxes where the
	// optional Postgres engine isn't installed. db.postgres.drop_role is an
	// idempotent DROP ROLE IF EXISTS.
	if d.Agent != nil && target.PgadminUsername != nil && *target.PgadminUsername != "" {
		pgShadow := *target.PgadminUsername
		// Databases the role made in Adminer (it used to have CREATEDB) are
		// the account's own and block DROP ROLE: drop them first. Only for the
		// role this account derives — a stored name from an uploaded backup
		// could name another tenant's role. A failure keeps the role (and so
		// the login and the row handle) and aborts the delete below.
		ownedDropFailed := false
		if pgShadow == username+"_pgadmin" {
			ownedCtx, ownedCancel := context.WithTimeout(ctx, 5*time.Minute)
			res, ownedErr := d.Agent.Call(ownedCtx, "db.postgres.drop_shadow_owned_dbs", map[string]any{"role": pgShadow})
			ownedCancel()
			if ownedErr != nil {
				ownedDropFailed = true
				undropped = append(undropped, pgShadow)
				logError(d, "cascade delete: databases owned by the pgadmin shadow role not dropped — aborting",
					"user_id", id, "pgadmin_user", pgShadow, "err", ownedErr)
			} else if dropped := droppedShadowDBs(res); len(dropped) > 0 {
				logWarn(d, "cascade delete: dropped databases owned by the pgadmin shadow role",
					"user_id", id, "pgadmin_user", pgShadow, "databases", fmt.Sprintf("%q", dropped))
				if d.Log != nil {
					d.Log.Info("audit", "event", "pgadmin_owned_databases_dropped", "user_id", id, "pgadmin_user", pgShadow, "databases", fmt.Sprintf("%q", dropped))
				}
			}
		}
		if !ownedDropFailed {
			agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, dropErr := d.Agent.Call(agentCtx, "db.postgres.drop_role", map[string]any{"role": pgShadow})
			cancel()
			if dropErr != nil {
				undropped = append(undropped, pgShadow)
				logError(d, "cascade delete: pgadmin shadow role drop failed — aborting so the login is not orphaned",
					"user_id", id, "pgadmin_user", pgShadow, "err", dropErr)
			}
		}
	}

	// Docker apps: tear down containers + data BEFORE the panel row
	// CASCADEs the metadata. If ANY teardown fails, stop — never leave a
	// live container with no owner row (Gitea #532).
	if d.DockerApps != nil && d.Agent != nil {
		apps, derr := d.DockerApps.ListByUserID(ctx, id)
		if derr != nil {
			logError(d, "cascade delete: list user docker apps failed", "user_id", id, "err", derr)
			return &DockerTeardownError{Slugs: []string{"list"}}
		}
		var teardownFailed []string
		for _, app := range apps {
			agentCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			// purge_volumes=true: rm -rf the app data tree, not just compose
			// down — otherwise deleted users orphan data under
			// /var/lib/jabali/docker-apps (Gitea #523).
			_, delErr := d.Agent.Call(agentCtx, "docker_app.delete", map[string]any{"slug": app.EffectiveSlug(), "purge_volumes": true})
			cancel()
			if delErr != nil {
				logWarn(d, "cascade delete: docker_app.delete failed",
					"user_id", id, "slug", app.EffectiveSlug(), "err", delErr)
				teardownFailed = append(teardownFailed, app.EffectiveSlug())
			}
		}
		if len(teardownFailed) > 0 {
			return &DockerTeardownError{Slugs: teardownFailed}
		}
	}

	// Remove the Kratos identity so username + email free up immediately
	// (GH#132 follow-up). Synchronous + before the DB delete; best-effort
	// on a Kratos outage.
	if d.KratosClient != nil && target.KratosIdentityID != nil && *target.KratosIdentityID != "" {
		kctx, kcancel := context.WithTimeout(ctx, 15*time.Second)
		if kerr := d.KratosClient.DeleteIdentity(kctx, *target.KratosIdentityID); kerr != nil {
			logWarn(d, "user delete: kratos identity delete failed (orphan may block recreate)",
				"user_id", id, "identity_id", *target.KratosIdentityID, "err", kerr)
		}
		kcancel()
	}

	// Revoke the tenant's WordPress-cache Redis ACL user (GH #408 /
	// ADR-0148). Best-effort.
	if dd.RevokeCacheACLs != nil && username != "" {
		rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
		if rErr := dd.RevokeCacheACLs(rctx, username); rErr != nil {
			logWarn(d, "cascade delete: revoke tenant cache ACL failed",
				"user_id", id, "username", username, "err", rErr)
		}
		rcancel()
	}

	// Point of no return: deleting the row CASCADEs databases/database_users
	// away. If any host-side drop above failed, stop here — the panel rows are
	// the only remaining handle on those MariaDB objects. Placed after the
	// best-effort kratos/redis steps, mirroring the original inline order.
	if len(undropped) > 0 {
		logError(d, "cascade delete: aborted, host-side drops failed",
			"user_id", id, "objects", undropped)
		return &DBCleanupError{Objects: undropped}
	}

	// Always-destructive OS teardown — the operator chose delete; the
	// cascade follows. With SyncOSTeardown it runs here, before the row
	// delete, so a failure keeps the row as the handle to run the delete
	// again. The caller's deadline is dropped: the teardown has its own.
	if username != "" && target.LinuxUID == nil {
		logWarn(d, "OS account left in place: not created by the panel", "user_id", id, "username", username)
		if d.Log != nil {
			d.Log.Info("audit", "event", "os_account_left_in_place", "reason", "not created by the panel", "user_id", id, "username", username)
		}
	}
	if dd.SyncOSTeardown && d.Agent != nil && username != "" && target.LinuxUID != nil {
		if err := RemoveOSAccount(context.WithoutCancel(ctx), d.Agent, username, *target.LinuxUID, osTeardownSyncTimeout); err != nil {
			logError(d, "cascade delete: OS account teardown failed — user row kept",
				"user_id", id, "username", username, "err", err)
			return &OSTeardownError{Username: username, Err: err}
		}
	}
	// A package may have been created after the initial cleanup. Remove it
	// again immediately before deleting the reseller row, whose owner FK is
	// restrictive.
	if target != nil && !target.IsAdmin && (d.Resellers != nil || target.IsReseller) {
		if d.Resellers == nil {
			return ErrDeps
		}
		if err := d.Resellers.DeleteOwnedPackages(ctx, target.ID); err != nil {
			return fmt.Errorf("delete the packages of %q: %w", usernameOf(target), mapOwnedPackagesErr(err, target))
		}
	}

	// Again, right before the row goes: the teardown above is slow, and a
	// concurrent delete of the schedule's other account may have run its own
	// check while this account was still listed. Only newly disabled
	// schedules are reported, so nothing is notified twice.
	if err := disableSchedulesOfLastAccount(ctx, d, dd, id); err != nil {
		return err
	}

	if !dd.SyncOSTeardown && username != "" && target.LinuxUID != nil {
		if d.UserTeardowns == nil {
			return fmt.Errorf("%w: user teardown repository is not wired", ErrInternal)
		}
		if err := d.UserTeardowns.DeleteUserAndEnsure(ctx, id, username, *target.LinuxUID, tombstone); err != nil {
			return fmt.Errorf("%w: delete user row and queue OS teardown: %v", ErrInternal, err)
		}
	} else if err := d.Users.Delete(ctx, id); err != nil {
		return fmt.Errorf("%w: delete user row: %v", ErrInternal, err)
	}

	// C2a: after the row is deleted (FK cascade removed the containment row),
	// apply containment so the resolver/mail lists drop the account at once.
	// Only for the sync path: the async path applies inside the goroutine after
	// RemoveOSAccount succeeds.
	if wasContained && d.ApplyContainment != nil && dd.SyncOSTeardown {
		warns := d.ApplyContainment(ctx)
		for _, w := range warns {
			logWarn(d, "cascade delete: containment apply after row delete",
				"user_id", id, "warning", w)
		}
	}

	// Default: fire-and-forget after the row delete (see SyncOSTeardown).
	if !dd.SyncOSTeardown && d.Agent != nil && username != "" && target.LinuxUID != nil {
		agentRef := d.Agent
		uid := *target.LinuxUID
		repo := d.UserTeardowns
		userWasContained := wasContained
		applyFn := d.ApplyContainment
		go func() {
			err := RemoveOSAccount(context.Background(), agentRef, username, uid, osTeardownSyncTimeout)
			if err == nil {
				// The tombstone goes first, so the apply below already
				// drops the account from the containment lists.
				if derr := repo.Delete(context.Background(), username); derr != nil {
					logWarn(d, "user teardown tombstone delete failed", "username", username, "err", derr)
				}
				if userWasContained && applyFn != nil {
					actx, acancel := context.WithTimeout(context.Background(), 2*time.Minute)
					warns := applyFn(actx)
					acancel()
					for _, w := range warns {
						logWarn(d, "cascade delete: containment apply after async OS teardown",
							"user_id", id, "warning", w)
					}
				}
				return
			}
			if merr := repo.MarkAttempt(context.Background(), username, err.Error()); merr != nil {
				logWarn(d, "user teardown attempt record failed", "username", username, "err", merr)
			}
			logWarn(d, "user agent teardown failed", "user_id", id, "username", username, "err", err)
		}()
	}

	if d.Log != nil {
		d.Log.Info("audit",
			"event", "user_deleted",
			"actor_id", actor,
			"target_id", id,
			"target_email", target.Email,
			"os_account_left_in_place", username != "" && target.LinuxUID == nil)
	}
	return nil
}

// CascadePreview is the read-only dry-run enumeration of what
// DeleteCascade would remove (ADR-0164: dry_run never rehearses).
type CascadePreview struct {
	Domains       int `json:"domains"`
	Databases     int `json:"databases"`
	DatabaseUsers int `json:"database_users"`
	DockerApps    int `json:"docker_apps"`
}

// PreviewDeleteCascade counts the user's cascade-affected resources
// without touching anything.
func PreviewDeleteCascade(ctx context.Context, d Deps, dd DeleteDeps, userID string) (CascadePreview, error) {
	var p CascadePreview
	if d.Domains != nil {
		if _, n, err := d.Domains.ListByUserID(ctx, userID, repository.ListOptions{Limit: 1}); err == nil {
			p.Domains = int(n)
		}
	}
	if dd.Databases != nil {
		if _, n, err := dd.Databases.ListByUserID(ctx, userID, repository.ListOptions{Limit: 1}); err == nil {
			p.Databases = int(n)
		}
	}
	if dd.DatabaseUsers != nil {
		if _, n, err := dd.DatabaseUsers.ListByUserID(ctx, userID, repository.ListOptions{Limit: 1}); err == nil {
			p.DatabaseUsers = int(n)
		}
	}
	if d.DockerApps != nil {
		if apps, err := d.DockerApps.ListByUserID(ctx, userID); err == nil {
			p.DockerApps = len(apps)
		}
	}
	return p, nil
}

// logWarn guards the optional logger.
// domainDeleteDeps hands the domain lifecycle module (JAB-279) the slice of
// Deps a domain delete needs.
func domainDeleteDeps(d Deps) domainops.DeleteDeps {
	return domainops.DeleteDeps{
		AppSecSync: d.AppSecSync,
		Domains:    d.Domains,
		Teardowns:  d.DomainTeardowns,
		Ports:      d.PortAllocations,
		Agent:      d.Agent,
		Log:        d.Log,
	}
}

func logWarn(d Deps, msg string, args ...any) {
	if d.Log != nil {
		d.Log.Warn(msg, args...)
	}
}

func logError(d Deps, msg string, args ...any) {
	if d.Log != nil {
		d.Log.Error(msg, args...)
	}
}

// droppedShadowDBs reads the database names db.postgres.drop_shadow_owned_dbs
// answers with; a reply it cannot read counts as none dropped.
func droppedShadowDBs(raw json.RawMessage) []string {
	var r struct {
		Dropped []string `json:"dropped"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	return r.Dropped
}
