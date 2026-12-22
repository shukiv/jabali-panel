// Package cronops is the shared Cron Job Intake (ADR-0083 shape,
// ADR-0101). It owns the create/update invariant end-to-end:
// validate (name → Linux account → schedule → command) → resolve
// owned docroots → persist → synchronous Agent apply. The REST
// handler (panel-api/internal/api/cron.go) and the `jabali cron`
// cobra subcommand are thin adapters: build the input, call here,
// render/translate the typed sentinel errors in their own format.
//
// ADR-0101: apply is part of the invariant. An enabled job is
// agent-applied synchronously; on create, a failed apply rolls the
// row back (the REST contract — the CLI previously skipped apply
// entirely and leaked stuck rows to the reconciler). The reconciler
// still owns ongoing drift convergence (ADR-0004).
package cronops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// Narrow seams — concrete repository.* types satisfy these
// structurally; tests supply 1-method fakes (no full-repo mock).
type AgentCaller interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}
type UserFinder interface {
	FindByID(ctx context.Context, id string) (*models.User, error)
}
type DomainLister interface {
	ListByUserID(ctx context.Context, userID string, opts repository.ListOptions) ([]models.Domain, int64, error)
}
type CronStore interface {
	Create(ctx context.Context, j *models.CronJob) error
	Delete(ctx context.Context, id string) error
	FindByID(ctx context.Context, id string) (*models.CronJob, error)
	Update(ctx context.Context, j *models.CronJob) error
}

// PackageFinder loads a hosting package: a tenant job may run the account's
// own shell scripts when its package includes SSH (GH #2290).
type PackageFinder interface {
	FindByID(ctx context.Context, id string) (*models.HostingPackage, error)
}

type Deps struct {
	Users    UserFinder
	Domains  DomainLister
	CronJobs CronStore
	Agent    AgentCaller
	// Packages is optional: nil keeps every job on the closed list (the app
	// cron jobs, which never run shell scripts).
	Packages PackageFinder
	// Containments tells whether a containment holds an owner's cron jobs;
	// such a job is saved but not installed. Wired in production by every
	// caller (see the wiring tests); nil skips the check.
	Containments repository.AccountContainmentRepository
}

// ShellPolicy is the command policy for userID's jobs (GH #2290): the
// account's own shell scripts when its hosting package includes SSH, since a
// tenant job runs in the same SSH sandbox as its shell. A root job, an account
// without a package, and any lookup that fails get the closed list.
func ShellPolicy(ctx context.Context, users UserFinder, pkgs PackageFinder, userID string, runAsRoot bool) cronvalidate.Policy {
	if runAsRoot || users == nil || pkgs == nil {
		return cronvalidate.Policy{}
	}
	if v := reflect.ValueOf(pkgs); v.Kind() == reflect.Ptr && v.IsNil() {
		return cronvalidate.Policy{}
	}
	u, err := users.FindByID(ctx, userID)
	if err != nil || u == nil || u.PackageID == nil || *u.PackageID == "" {
		return cronvalidate.Policy{}
	}
	pkg, err := pkgs.FindByID(ctx, *u.PackageID)
	if err != nil || pkg == nil {
		return cronvalidate.Policy{}
	}
	return cronvalidate.Policy{ShellScripts: pkg.SSHEnabled}
}

// shellOffErr refuses an enabled shell job whose account's package has no
// SSH (GH #2290): the reconciler stops such a job's timer, so turning it on
// or saving it waits until the package includes SSH again.
func shellOffErr(job *models.CronJob, pol cronvalidate.Policy) error {
	if !job.Enabled || pol.ShellScripts || !cronvalidate.UsesShell(job.Command) {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrCommandInvalid, &cronvalidate.ValidationError{
		Code:   cronvalidate.ErrCodeShellNeedsSSH,
		Detail: "shell scripts need SSH access in the account's hosting plan, and never run as root",
	})
}

// CreateInput / UpdatePatch — both adapters build these from their
// own argument parsing. Authorization (who may touch the job) stays
// in the adapter; cronops owns the intake invariant only.
type CreateInput struct {
	UserID    string
	Name      string
	Schedule  string
	Command   string
	Enabled   bool
	RunAsRoot bool
}

type UpdatePatch struct {
	Name     *string
	Command  *string
	Schedule *string
	Enabled  *bool
}

// Sentinels — adapters errors.Is these to map HTTP status / CLI exit.
// cronvalidate.ErrNoLinuxAccount is propagated (wrapped) so the
// existing 409 user_has_no_linux_account mapping is preserved.
var (
	ErrDeps                 = errors.New("cronops: dependencies not wired")
	ErrUserNotFound         = errors.New("cronops: user not found")
	ErrJobNotFound          = errors.New("cronops: cron job not found")
	ErrNameInvalid          = errors.New("cronops: invalid cron name")
	ErrScheduleInvalid      = errors.New("cronops: invalid schedule")
	ErrCommandInvalid       = errors.New("cronops: invalid command")
	ErrAgentFailed          = errors.New("cronops: agent dispatch failed")
	ErrDisabledTimerPending = errors.New("saved as disabled; the timer could not be removed now and will be removed automatically")
	ErrInternal             = errors.New("cronops: internal error")
	// ErrRootOwnerNotAdmin: a root job (RunAsRoot) must be owned by an admin
	// account. Its command is validated against the owner's docroots, so a
	// tenant-owned root job would run a tenant-writable script as uid 0.
	ErrRootOwnerNotAdmin = errors.New("cronops: a root cron job must be owned by an admin account")
)

const agentTimeout = 30 * time.Second

// applyParams / removeParams mirror the panel-agent cron.apply /
// cron.remove wire contract verbatim (verified against
// panel-agent/internal/commands/cron_apply.go). This is the single
// canonical copy; adapters no longer carry their own.
type applyParams struct {
	UserID        string   `json:"user_id"`
	Username      string   `json:"username"`
	JobID         string   `json:"job_id"`
	Name          string   `json:"name"`
	Command       string   `json:"command"`
	Schedule      string   `json:"schedule"`
	OwnedDocroots []string `json:"owned_docroots"`
	OwnedDomains  []string `json:"owned_domains"`
	RunAsRoot     bool     `json:"run_as_root,omitempty"`
	// AllowShellScripts: the account's package includes SSH (GH #2290). The
	// agent checks the command again with it.
	AllowShellScripts bool `json:"allow_shell_scripts,omitempty"`
}

type removeParams struct {
	UserID    string `json:"user_id"`
	Username  string `json:"username"`
	JobID     string `json:"job_id"`
	RunAsRoot bool   `json:"run_as_root,omitempty"`
}

func depsWired(d Deps) bool {
	return d.Users != nil && d.Domains != nil && d.CronJobs != nil && !agentIsNil(d.Agent)
}

// agentIsNil reports whether the AgentCaller is unusable: a nil
// interface, or a typed-nil pointer boxed in the interface. A CLI
// path that runs PreRunE: requireDB (not requireDBAndAgent) wires
// Agent: (*agent.Client)(nil) — which is != nil as an interface but
// SIGSEGVs on Call. Catching it here turns a panic into ErrDeps even
// when a future command forgets to require the agent.
func agentIsNil(a AgentCaller) bool {
	if a == nil {
		return true
	}
	v := reflect.ValueOf(a)
	return v.Kind() == reflect.Ptr && v.IsNil()
}

// resolveLinuxUser loads the user and enforces the Linux-account
// precondition (single rule, cronvalidate). Returns the username.
func resolveLinuxUser(ctx context.Context, d Deps, userID string) (string, error) {
	u, err := d.Users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return "", ErrUserNotFound
		}
		return "", fmt.Errorf("%w: load user: %v", ErrInternal, err)
	}
	uname := ""
	if u != nil && u.Username != nil {
		uname = *u.Username
	}
	if err := cronvalidate.ValidateLinuxAccount(uname); err != nil {
		return "", fmt.Errorf("cronops: %w", err) // preserves errors.Is(ErrNoLinuxAccount)
	}
	return uname, nil
}

// requireAdminOwner enforces the root-job owner invariant: a RunAsRoot job
// must be owned by an admin account. The command is validated against the
// owner's docroots/domains, so a tenant-owned root job would have root run a
// script the tenant can edit — and the tenant could also edit the job itself.
// Checked on Create and Update (a pre-existing tenant-owned root row is frozen
// until deleted); Delete stays ungated because deleting is the remedy.
func requireAdminOwner(ctx context.Context, d Deps, userID string) error {
	u, err := d.Users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return ErrUserNotFound
		}
		return fmt.Errorf("%w: load owner: %v", ErrInternal, err)
	}
	if u == nil || !u.IsAdmin {
		return ErrRootOwnerNotAdmin
	}
	return nil
}

// ownedTargets returns the account's docroots (wp/php --path gate) AND its
// domain names (curl/wget http-trigger self-domain gate, GH #400) from a
// single domains query.
func ownedTargets(ctx context.Context, d Deps, userID string) (docroots, domains []string, err error) {
	doms, _, err := d.Domains.ListByUserID(ctx, userID, repository.ListOptions{Limit: 1000})
	if err != nil {
		return nil, nil, fmt.Errorf("%w: resolve docroots: %v", ErrInternal, err)
	}
	docroots = make([]string, 0, len(doms))
	domains = make([]string, 0, len(doms))
	for _, dm := range doms {
		if dm.DocRoot != "" {
			docroots = append(docroots, dm.DocRoot)
		}
		if dm.Name != "" {
			domains = append(domains, dm.Name)
		}
	}
	return docroots, domains, nil
}

// homeForUser is the account's home directory, the containment root for
// python/node cron scripts (GH #1435). Tenant homes are /home/<username>; the
// root cron account is /root.
func homeForUser(username string) string {
	if username == "root" {
		return "/root"
	}
	return "/home/" + username
}

func apply(ctx context.Context, d Deps, job *models.CronJob, username string, docroots, domains []string, pol cronvalidate.Policy) error {
	// A suspended account's job is saved but not installed: its timers stay
	// off until the suspension is lifted, when the reconciler installs it.
	if owner, err := d.Users.FindByID(ctx, job.UserID); err == nil && owner != nil && owner.Suspended {
		return nil
	}
	// Likewise for an account whose cron a containment holds; one whose
	// containment can't be read counts as held.
	if d.Containments != nil {
		if held, _ := containops.CronHeld(ctx, d.Containments, job.UserID); held {
			return nil
		}
	}
	actx, cancel := context.WithTimeout(ctx, agentTimeout)
	defer cancel()
	_, err := d.Agent.Call(actx, "cron.apply", applyParams{
		UserID: job.UserID, Username: username, JobID: job.ID,
		Name: job.Name, Command: job.Command, Schedule: job.Schedule,
		OwnedDocroots:     docroots,
		OwnedDomains:      domains,
		RunAsRoot:         job.RunAsRoot,
		AllowShellScripts: pol.ShellScripts,
	})
	if err != nil {
		return fmt.Errorf("%w: %v", ErrAgentFailed, err)
	}
	return nil
}

// Create runs the full Cron Job Intake invariant. On an enabled job
// it agent-applies synchronously before marking the row enabled (ADR-0101).
func Create(ctx context.Context, d Deps, in CreateInput) (*models.CronJob, error) {
	if !depsWired(d) {
		return nil, ErrDeps
	}
	if err := cronvalidate.ValidateCronName(in.Name); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNameInvalid, err)
	}
	// Root crons skip the per-user linger check. The agent writes a
	// system-scoped timer; no /run/user/<uid> dir is touched.
	username := "root"
	if in.RunAsRoot {
		if err := requireAdminOwner(ctx, d, in.UserID); err != nil {
			return nil, err
		}
	} else {
		var err error
		username, err = resolveLinuxUser(ctx, d, in.UserID)
		if err != nil {
			return nil, err
		}
	}
	if err := cronvalidate.ValidateSchedule(in.Schedule); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrScheduleInvalid, err)
	}
	docroots, domains, err := ownedTargets(ctx, d, in.UserID)
	if err != nil {
		return nil, err
	}
	pol := ShellPolicy(ctx, d.Users, d.Packages, in.UserID, in.RunAsRoot)
	if _, err := cronvalidate.ValidateAnyMultiPolicy(in.Command, docroots, domains, homeForUser(username), pol); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCommandInvalid, err)
	}

	job := &models.CronJob{
		ID:        ids.NewULID(),
		UserID:    in.UserID,
		Name:      in.Name,
		Command:   cronvalidate.NormalizeMultiCommand(in.Command),
		Schedule:  in.Schedule,
		Enabled:   false,
		RunAsRoot: in.RunAsRoot,
	}
	if err := d.CronJobs.Create(ctx, job); err != nil {
		return nil, fmt.Errorf("%w: persist: %v", ErrInternal, err)
	}
	if in.Enabled {
		if err := apply(ctx, d, job, username, docroots, domains, pol); err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if deleteErr := d.CronJobs.Delete(cleanupCtx, job.ID); deleteErr != nil {
				return nil, fmt.Errorf("%w: apply failed; job %s was kept disabled because cleanup failed: %w", ErrAgentFailed, job.ID, deleteErr)
			}
			return nil, err
		}
		job.Enabled = true
		if err := d.CronJobs.Update(ctx, job); err != nil {
			return nil, fmt.Errorf("%w: apply succeeded but enabling job %s failed: %v", ErrInternal, job.ID, err)
		}
	}
	return job, nil
}

// Update applies a partial patch to an existing job, re-validates the
// changed fields, persists, then agent-applies (enabled) or
// agent-removes (disabled — best-effort; the reconciler reconciles).
// Authorization is the adapter's responsibility (REST claims / CLI
// operator); cronops only owns the intake invariant.
func Update(ctx context.Context, d Deps, jobID string, patch UpdatePatch) (*models.CronJob, error) {
	if !depsWired(d) {
		return nil, ErrDeps
	}
	job, err := d.CronJobs.FindByID(ctx, jobID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrJobNotFound
		}
		return nil, fmt.Errorf("%w: load job: %v", ErrInternal, err)
	}
	previous := *job
	username := "root"
	var docroots, domains []string
	if job.RunAsRoot {
		if err := requireAdminOwner(ctx, d, job.UserID); err != nil {
			return nil, err
		}
	} else {
		username, err = resolveLinuxUser(ctx, d, job.UserID)
		if err != nil {
			return nil, err
		}
		docroots, domains, err = ownedTargets(ctx, d, job.UserID)
		if err != nil {
			return nil, err
		}
	}
	pol := ShellPolicy(ctx, d.Users, d.Packages, job.UserID, job.RunAsRoot)
	if patch.Name != nil {
		if err := cronvalidate.ValidateCronName(*patch.Name); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNameInvalid, err)
		}
		job.Name = *patch.Name
	}
	if patch.Command != nil {
		if _, err := cronvalidate.ValidateAnyMultiPolicy(*patch.Command, docroots, domains, homeForUser(username), pol); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrCommandInvalid, err)
		}
		job.Command = cronvalidate.NormalizeMultiCommand(*patch.Command)
	}
	if patch.Schedule != nil {
		if err := cronvalidate.ValidateSchedule(*patch.Schedule); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrScheduleInvalid, err)
		}
		job.Schedule = *patch.Schedule
	}
	enabled := job.Enabled
	if patch.Enabled != nil {
		enabled = *patch.Enabled
	}
	if err := shellOffErr(&models.CronJob{Enabled: enabled, Command: job.Command}, pol); err != nil {
		return nil, err
	}
	job.Enabled = enabled
	if err := d.CronJobs.Update(ctx, job); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrJobNotFound
		}
		return nil, fmt.Errorf("%w: persist: %v", ErrInternal, err)
	}
	if job.Enabled {
		if err := apply(ctx, d, job, username, docroots, domains, pol); err != nil {
			restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if restoreErr := d.CronJobs.Update(restoreCtx, &previous); restoreErr != nil {
				return nil, fmt.Errorf("%w: apply failed and previous values could not be restored: %w", err, restoreErr)
			}
			return nil, err
		}
	} else {
		actx, cancel := context.WithTimeout(ctx, agentTimeout)
		_, removeErr := d.Agent.Call(actx, "cron.remove", removeParams{
			UserID: job.UserID, Username: username, JobID: job.ID,
			RunAsRoot: job.RunAsRoot, // JAB-293: a root job's timer is system-scoped
		})
		cancel()
		if removeErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrAgentFailed, ErrDisabledTimerPending)
		}
	}
	return job, nil
}

// Delete removes a cron job: resolve the owner, SYNCHRONOUSLY remove the host
// timer, and drop the row only after host success. JAB-293: the CLI previously
// deleted only the row (always orphaning the timer) and REST removed the timer
// best-effort then deleted the row regardless — but the reconciler sweeps host
// orphans ONLY for owners who still have ≥1 desired job, so deleting an owner's
// FINAL job on a failed/absent remove leaves a live timer forever. On agent
// failure the row is kept as the retry handle. A non-root job whose owner has no
// Linux account (deleted user) has no live user-scoped timer to remove, so the
// agent call is skipped and the row is dropped (mirrors the REST handler).
func Delete(ctx context.Context, d Deps, jobID string) error {
	if !depsWired(d) {
		return ErrDeps
	}
	job, err := d.CronJobs.FindByID(ctx, jobID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return ErrJobNotFound
		}
		return fmt.Errorf("%w: load job: %v", ErrInternal, err)
	}

	username := "root"
	skipAgent := false
	if !job.RunAsRoot {
		username, err = resolveLinuxUser(ctx, d, job.UserID)
		if err != nil {
			// Owner gone / no Linux account: nothing user-scoped to remove.
			if errors.Is(err, cronvalidate.ErrNoLinuxAccount) || errors.Is(err, ErrUserNotFound) {
				skipAgent = true
			} else {
				return err
			}
		}
	}

	if !skipAgent {
		actx, cancel := context.WithTimeout(ctx, agentTimeout)
		_, aerr := d.Agent.Call(actx, "cron.remove", removeParams{
			UserID: job.UserID, Username: username, JobID: job.ID,
			RunAsRoot: job.RunAsRoot,
		})
		cancel()
		if aerr != nil {
			// Keep the row: it is the reconciler's only handle, and a
			// last-job orphan would otherwise never be swept.
			return fmt.Errorf("%w: %v", ErrAgentFailed, aerr)
		}
	}

	if err := d.CronJobs.Delete(ctx, jobID); err != nil {
		return fmt.Errorf("%w: delete row: %v", ErrInternal, err)
	}
	return nil
}
