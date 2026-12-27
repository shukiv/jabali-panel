// Package userops is the shared user-create logic (M41 ADR-0083
// follow-up to internal/dbops). REST handler at panel-api/internal/
// api/users.go and migrate-stage CreateUser orchestrator both call
// userops.Create so validation, kratos atomic, agent.user.create,
// and the panel-side row insert live in one place.
//
// Error model: typed Err* sentinels so HTTP can map to status codes
// (errors.Is(err, ErrUsernameTaken) → 409) and CLI / migration code
// can branch on stable kinds. Wrap with %w to preserve the chain.
package userops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/mailcreds"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/notifications"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/suspendops"
)

// AgentCaller is the slice of agent functionality userops needs.
// One method — Call — keeps tests trivial.
type AgentCaller interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
}

// OwnerChangeNotifier is the slice of notifications.Queue the owner-change
// notice needs.
type OwnerChangeNotifier interface {
	Publish(ctx context.Context, env notifications.Envelope) (string, error)
}

// MailCredentialSweeper is the slice of mailcreds.Sweeper Suspend needs.
type MailCredentialSweeper interface {
	SweepMailCredentials(ctx context.Context) ([]mailcreds.Removal, error)
}

// Deps wires the collaborator repos + kratos client + agent. Repo
// + BcryptCost are required; Agent / Kratos / Packages are
// optional (callbacks gracefully skip when nil).
type Deps struct {
	AccountContainments repository.AccountContainmentRepository
	ApplyContainment    func(ctx context.Context) []string
	AppSecSync          func(ctx context.Context, name string) error
	Users               repository.UserRepository
	Packages            repository.PackageRepository
	Resellers           repository.ResellerRepository
	Domains             repository.DomainRepository
	DockerApps          repository.DockerAppRepository
	// WebDomainAliases adds a contained account's domain aliases to the mail
	// names its delete tombstone keeps held (C2b-1). Required in production
	// wherever a user can be deleted: a delete of a mail-contained account
	// stops when it is nil.
	WebDomainAliases repository.WebDomainAliasRepository
	// DomainTeardowns persists the JAB-236 tombstones that make domain
	// deletion durable. Optional: nil keeps the pre-tombstone behaviour
	// (teardown attempted once, not retried).
	DomainTeardowns repository.DomainTeardownRepository
	UserTeardowns   repository.UserTeardownRepository
	// PortAllocations releases a domain's shared loopback-port reservation
	// (GH #1175 reverse proxy) when the row is deleted. Optional: nil skips
	// the release (a domain with no allocation is a no-op regardless). Handed
	// to domainops.Delete — the single shared row-delete path — so the API,
	// account-cascade, and billing-cancel deletes all release without any
	// caller having to remember to.
	PortAllocations repository.PortAllocationRepository
	// DNSZones + SSLCerts let RenameDomain re-key the domain_id-scoped zone row
	// and force an SSL reissue for the NEW name (GH #1579). Both optional: a
	// panel without PowerDNS / with no cert row simply skips that heal.
	DNSZones repository.DNSZoneRepository
	SSLCerts repository.SSLCertificateRepository
	// MailCerts re-queues the per-domain mail TLS cert for reissuance under the
	// NEW name on a rename (GH #1579) — the row is domain_id-keyed and survives
	// the rename, but its lineage still covers mail.<old>. Optional: nil skips
	// the reset (the reconciler's renewal window eventually reissues regardless).
	MailCerts MailCertReissuer
	// AppInstalls lets RenameDomain rewrite a WordPress install's stored site
	// URL to the new name (GH #1579) — a WordPress install keeps an absolute
	// site URL in its OWN database, which the docroot move + DNS/SSL re-key do
	// not touch. Optional: nil skips the rewrite (the rename still succeeds).
	AppInstalls AppInstallLister
	// FtpAccounts serves two purposes: (1) RenameDomain refuses when an
	// FTP/SFTP subaccount is homed at or under the docroot being moved
	// (GH #1579) — its jail/chroot is not moved automatically; (2) Suspend/
	// Unsuspend call SyncFtpHostAccess to re-render the sshd drop-in
	// immediately (AC4/AC5). Must satisfy both FtpDocrootLister (for domain
	// rename) and ftpsync.FtpAccountLister (for suspend/sync). Both are
	// satisfied by repository.FtpAccountRepository. Optional: nil skips both
	// (rename proceeds, sshd re-render deferred to reconcile).
	FtpAccounts FtpDocrootLister
	// DMARC / TLSRPT move the domain's stored DMARC + TLS-RPT aggregate history
	// onto the new name on a rename (GH #1579) so those dashboards are not
	// orphaned. Optional: nil skips the re-key (the rename still succeeds).
	DMARC  DMARCReKeyer
	TLSRPT TLSRPTReKeyer
	// Forwarders rewrites the domain's alias forwarder targets to the new name on
	// a rename (GH #1579). Optional: nil skips (the rename still succeeds).
	Forwarders ForwarderAliasReKeyer
	// Settings lets RenameDomain skip the mail-carry agent verb on a server where
	// the mail module is not installed (GH #1579): the mail.domain.rename verb
	// reads the Stalwart admin token, which is absent on a mail-less box, so it
	// would fail the whole rename. Gated on the same ServerSettings.MailEnabled
	// flag that middleware.ModuleMail uses, so the rename honours the optional
	// module exactly like every other mail surface. Optional and FAIL-CLOSED:
	// nil, a read error, or MailEnabled=true all keep the mail verb in the flow
	// (a domain that has mail must never rename without carrying it), so only a
	// positive "mail module disabled" reading skips it.
	Settings     repository.ServerSettingsRepository
	Agent        AgentCaller
	KratosClient *kratosclient.Client
	BcryptCost   int
	Log          *slog.Logger

	// MailCredentials removes the mail server's app passwords and API keys a
	// mailbox may no longer use (mailcreds.Sweeper), so Suspend takes them
	// off the user's mailboxes at once. Optional: nil skips it (the
	// reconciler's mail.credentials pass removes them on its next tick).
	MailCredentials MailCredentialSweeper
	// Suspension holds a suspended account's cron jobs, Python/Node.js apps
	// and database accounts (suspendops). Suspend and Unsuspend report a
	// warning when it is nil; the reconciler still converges them.
	Suspension *suspendops.Deps
	// Notify delivers the notice to a customer whose owner changed. Optional:
	// nil skips the notice (the tokens are revoked either way).
	Notify OwnerChangeNotifier
}

// CreateInput is the shared input shape. Both callers (REST + the
// future migration CreateUser orchestrator) build this from their
// own argument parsing.
//
// SkipProvision matches the existing REST handler's flag: when
// true, the agent.user.create call is skipped (DB row + kratos
// identity only). Used by tests + dev paths.
type CreateInput struct {
	Email         string
	Password      string
	Username      *string // optional; derived from email when nil
	NameFirst     string
	NameLast      string
	IsAdmin       bool
	PackageID     *string
	ResellerID    string
	SkipProvision bool
}

// CreateResult is the success envelope. ProvisionWarning is set
// when the panel row + kratos identity were created cleanly but
// agent.user.create failed best-effort — caller surfaces the
// warning to the operator without rolling back.
type CreateResult struct {
	User             *models.User
	ProvisionWarning string // populated only when agent.user.create soft-failed
}

// Sentinel errors — callers use errors.Is to map to HTTP status
// codes / CLI exit codes / migration-stage failure kinds.
var (
	ErrDeps            = errors.New("userops: dependencies not wired")
	ErrInvalidUsername = errors.New("userops: invalid username")
	// ErrReservedPoolSuffix: a new account name must not end like a dedicated PHP pool slug.
	ErrReservedPoolSuffix = errors.New("this name is reserved: it ends like a PHP pool name")
	ErrInvalidPackage     = errors.New("userops: invalid package id")
	ErrUsernameTaken      = errors.New("userops: username already exists")
	ErrOSAccountExists    = errors.New("userops: OS account already exists")
	ErrEmailTaken         = errors.New("userops: email already exists")
	ErrKratosFailed       = errors.New("userops: kratos identity create failed")
	ErrInternal           = errors.New("userops: internal error")
	ErrIdentityExists     = errors.New("userops: identity already exists")
)

var usernameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// ValidateNewUsername is the one check for the name of an account about to be
// created or renamed to. Every path that writes a new users row calls it before
// any write. Errors wrap ErrInvalidUsername.
func ValidateNewUsername(name string) error {
	if name == "" || !usernameRe.MatchString(name) || !agentwire.IsAccountUsername(name) {
		return fmt.Errorf("%w: must match ^[a-z_][a-z0-9_-]{0,31}$", ErrInvalidUsername)
	}
	if agentwire.ReservedPoolSuffix(name) {
		return fmt.Errorf("%w: %w", ErrInvalidUsername, ErrReservedPoolSuffix)
	}
	if accountguard.IsReservedAccount(name) {
		return fmt.Errorf("%w: reserved account name %q", ErrInvalidUsername, name)
	}
	return nil
}

// Create produces a new panel user + (when wired) a Kratos identity
// + (when SkipProvision=false and not admin) an OS account.
// Pipeline matches the pre-extraction REST handler exactly:
//
//  1. validate username (effective username = req.Username when
//     set, else derived from email prefix)
//  2. validate package_id (when supplied)
//  3. bcrypt hash password
//  4. insert users row (rolled back on kratos failure)
//  5. kratos atomic CreateIdentityWithPassword (when client wired)
//  6. LinkKratosIdentity (with double-rollback on failure)
//  7. agent.user.create (best-effort; warning, not rollback)
//  8. malware-monitor reload (fire-and-forget goroutine)
//
// Returns ErrUsernameTaken / ErrEmailTaken on conflict; caller
// surfaces 409. ErrKratosFailed on kratos failure (panel row
// already rolled back). ErrInternal for unexpected failures.
func Create(ctx context.Context, d Deps, in CreateInput) (*CreateResult, error) {
	if d.Users == nil || d.BcryptCost == 0 {
		return nil, ErrDeps
	}
	if in.ResellerID != "" && (in.IsAdmin || in.PackageID == nil || *in.PackageID == "") {
		return nil, ErrInvalidPackage
	}
	// M54/GH#176: username is the login identifier; email is optional contact.
	// Require a password + a resolvable username (validated below). An empty
	// email is fine — the Kratos email trait is omitempty, so it's simply
	// omitted from the identity rather than sent as an invalid "".
	if in.Password == "" {
		return nil, fmt.Errorf("%w: password required", ErrInvalidUsername)
	}
	if err := CheckPasswordLength(in.Password); err != nil {
		return nil, err
	}

	// Effective username — caller-supplied OR derived from email prefix.
	// Admins need one too: it is the login identifier (ADR-0119), and
	// migration 000164 made users.username NOT NULL, so an admin row without
	// one failed to insert (GH #1938). An admin still gets no Linux account
	// (see the provisioning step below).
	var effectiveUsername *string
	if in.Username != nil {
		effectiveUsername = in.Username
	} else {
		derived := UserFromEmail(in.Email)
		effectiveUsername = &derived
	}
	if err := ValidateNewUsername(*effectiveUsername); err != nil {
		return nil, err
	}
	if accountguard.IsReservedNewAccountName(*effectiveUsername) {
		return nil, fmt.Errorf("%w: reserved account name %q", ErrInvalidUsername, *effectiveUsername)
	}

	// Package validation — when supplied + Packages wired.
	if in.PackageID != nil && *in.PackageID != "" && d.Packages != nil {
		if _, err := d.Packages.FindByID(ctx, *in.PackageID); err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return nil, ErrInvalidPackage
			}
			return nil, fmt.Errorf("%w: load package: %v", ErrInternal, err)
		}
	}

	// A reseller's own package goes only to that reseller's customers. The
	// users trigger (migration 000374) is the backstop; this gives the message.
	if in.PackageID != nil {
		var parent *string
		if in.ResellerID != "" {
			parent = &in.ResellerID
		}
		if err := CheckPackageOwner(ctx, d, *in.PackageID, parent); err != nil {
			return nil, err
		}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), d.BcryptCost)
	if err != nil {
		return nil, fmt.Errorf("%w: bcrypt: %v", ErrInternal, err)
	}

	u := &models.User{
		ID:           ids.NewULID(),
		Email:        in.Email,
		Username:     effectiveUsername,
		NameFirst:    in.NameFirst,
		NameLast:     in.NameLast,
		PasswordHash: string(hash),
		IsAdmin:      in.IsAdmin,
		PackageID:    in.PackageID,
	}
	var insertErr error
	if in.ResellerID != "" {
		if d.Resellers == nil {
			return nil, ErrDeps
		}
		insertErr = d.Resellers.CreateCustomer(ctx, in.ResellerID, u)
	} else {
		insertErr = d.Users.Create(ctx, u)
	}
	if insertErr != nil {
		mapped := mapInsertErr(insertErr, effectiveUsername)
		if in.ResellerID != "" {
			switch {
			case errors.Is(insertErr, repository.ErrPackageNotAllowed):
				return nil, fmt.Errorf("%w: create customer %q for reseller %s: %v", ErrPackageNotAllowed, *effectiveUsername, in.ResellerID, insertErr)
			case errors.Is(insertErr, repository.ErrQuotaAccounts), errors.Is(insertErr, repository.ErrQuotaDisk), errors.Is(insertErr, repository.ErrQuotaBandwidth):
				return nil, fmt.Errorf("%w: create customer %q for reseller %s: %v", ErrResellerQuotaExceeded, *effectiveUsername, in.ResellerID, insertErr)
			case errors.Is(insertErr, repository.ErrPackageUnlimited):
				return nil, fmt.Errorf("%w: create customer %q for reseller %s: %v", ErrResellerPackageUnlimited, *effectiveUsername, in.ResellerID, insertErr)
			}
		}
		return nil, mapped
	}

	// Kratos atomic — when KratosClient wired. Rollback panel row
	// on failure so retries don't hit a username/email conflict.
	if d.KratosClient != nil {
		traits := kratosclient.AdminTraits{
			Email:   u.Email,
			IsAdmin: u.IsAdmin,
		}
		if u.Username != nil {
			traits.Username = *u.Username
		}
		identityID, kErr := d.KratosClient.CreateIdentityWithPassword(ctx, traits, u.PasswordHash)
		// ErrIdentityExisted = 409 conflict but we resolved the
		// existing identity id by email lookup. Reuse it instead of
		// rolling back the panel row — keeps migration reruns +
		// destroy-then-recreate cycles idempotent.
		//
		// The identity holding this username is replaced, never reused: only
		// when no other panel account is linked to it (an orphan grants no
		// panel access) it is deleted, with every credential and session it
		// had, and a fresh one is created with this account's password
		// (GH #1993). The holder can be another account's (its panel email
		// changed, its traits didn't) and then the create fails. Either
		// failure fails the create and rolls back like any Kratos failure.
		if errors.Is(kErr, kratosclient.ErrIdentityExisted) && identityID != "" {
			if in.ResellerID != "" {
				kErr = ErrIdentityExists
			} else {
				kErr = nil
				if owner, oErr := d.Users.FindByKratosIdentityID(ctx, identityID); oErr == nil && owner != nil {
					kErr = fmt.Errorf("a sign-in identity with this username belongs to another account (%s)", owner.ID)
				} else if oErr != nil && !errors.Is(oErr, repository.ErrNotFound) {
					kErr = fmt.Errorf("check the existing identity's account: %w", oErr)
				} else if newID, rErr := d.KratosClient.ReplaceOrphanIdentity(ctx, identityID, traits, u.PasswordHash); rErr != nil {
					kErr = fmt.Errorf("replace the existing identity: %w", rErr)
				} else {
					if d.Log != nil {
						d.Log.Warn("kratos identity already existed with no account; replaced with a new one",
							"user_id", u.ID, "email", u.Email, "old_kratos_id", identityID, "kratos_id", newID)
					}
					identityID = newID
				}
			}
		}
		if kErr != nil {
			if delErr := d.Users.Delete(ctx, u.ID); delErr != nil && d.Log != nil {
				d.Log.Error("kratos create failed AND panel rollback failed — orphan row",
					"user_id", u.ID, "email", u.Email,
					"kratos_err", kErr, "rollback_err", delErr)
			}
			if errors.Is(kErr, ErrIdentityExists) {
				return nil, ErrIdentityExists
			}
			return nil, fmt.Errorf("%w: %v", ErrKratosFailed, kErr)
		}
		u.KratosIdentityID = &identityID
		if linkErr := d.Users.LinkKratosIdentity(ctx, u.ID, identityID); linkErr != nil {
			// Undo both sides; best-effort.
			if delErr := d.KratosClient.DeleteIdentity(ctx, identityID); delErr != nil && d.Log != nil {
				d.Log.Error("panel link failed AND kratos rollback failed — orphan identity",
					"user_id", u.ID, "identity_id", identityID,
					"link_err", linkErr, "rollback_err", delErr)
			}
			if delErr := d.Users.Delete(ctx, u.ID); delErr != nil && d.Log != nil {
				d.Log.Error("panel link failed AND panel rollback failed — orphan row",
					"user_id", u.ID, "link_err", linkErr, "rollback_err", delErr)
			}
			return nil, fmt.Errorf("%w: link: %v", ErrInternal, linkErr)
		}
	}

	// Best-effort OS provisioning. Agent failure → warning, not
	// rollback (the user can SSH-into / FTP a re-provisioned
	// account later via the existing reprovision REST endpoint).
	res := &CreateResult{User: u}
	if d.Agent != nil && !in.SkipProvision && !in.IsAdmin && effectiveUsername != nil {
		raw, err := d.Agent.Call(ctx, "user.create", map[string]any{
			"username": *effectiveUsername,
			"home_dir": "/home/" + *effectiveUsername,
			"shell":    "/usr/local/bin/jabali-ssh-shell",
			"password": in.Password,
		})
		if err != nil {
			var agentErr *agentwire.AgentError
			// Fail closed on a refusal about the NAME: the account can never be
			// provisioned under it, so nothing is kept. Transient failures
			// (CodeInternal, unavailable, timeouts, cancelled context) keep the
			// saved + warning path below so a retry or reprovision can finish.
			if errors.As(err, &agentErr) {
				switch agentErr.Code {
				case agentwire.CodeAlreadyExists:
					rollbackCreate(ctx, d, u, "OS account already exists", agentErr)
					return nil, fmt.Errorf("%w: %s", ErrOSAccountExists, *effectiveUsername)
				case agentwire.CodeInvalidArgument, agentwire.CodePermissionDenied:
					rollbackCreate(ctx, d, u, "OS account name refused", agentErr)
					return nil, fmt.Errorf("%w: %s", ErrInvalidUsername, agentErr.Message)
				}
			}
			if d.Log != nil {
				d.Log.Warn("user agent provisioning failed",
					"user_id", u.ID, "email", u.Email, "err", err)
			}
			res.ProvisionWarning = "user saved but OS account provisioning failed: " + err.Error()
		} else {
			// JAB-33: user.create returns the provisioned OS UID. Persist it to
			// users.linux_uid so downstream (egress policy, quotas, SFTP) can map
			// the panel row to the Linux account. Previously the response was
			// discarded, leaving linux_uid NULL for every userops-created user
			// (admin UI + migration alike). Best-effort: a failed update is a
			// warning, not a rollback of the already-provisioned account.
			var pr struct {
				UID int `json:"uid"`
			}
			if jErr := json.Unmarshal(raw, &pr); jErr == nil && pr.UID > 0 {
				uid := uint32(pr.UID)
				u.LinuxUID = &uid
				if uErr := d.Users.SetLinuxUID(ctx, u.ID, u.LinuxUID); uErr != nil && d.Log != nil {
					d.Log.Warn("persist linux_uid failed", "user_id", u.ID, "uid", pr.UID, "err", uErr)
				}
			}
			// M33: re-evaluate maldet inotify watches now that a new
			// tenant home exists. Fire-and-forget; LMD inotify_minutes=45
			// covers missed reloads automatically. Use a fresh ctx
			// because the request ctx may already be cancelled by the
			// time the caller returns.
			if d.Agent != nil {
				go func(a AgentCaller) {
					bgCtx, bgCancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer bgCancel()
					_, _ = a.Call(bgCtx, "security.malware.monitor.reload", map[string]any{})
				}(d.Agent)
			}
		}
	}
	return res, nil
}

// rollbackCreate removes the row and its newly-created Kratos identity after
// an OS account collision. The OS account is left untouched.
func rollbackCreate(ctx context.Context, d Deps, u *models.User, reason string, cause error) {
	if d.KratosClient != nil && u.KratosIdentityID != nil && *u.KratosIdentityID != "" {
		if err := d.KratosClient.DeleteIdentity(ctx, *u.KratosIdentityID); err != nil && d.Log != nil {
			d.Log.Error("user create failed and Kratos rollback failed", "user_id", u.ID, "identity_id", *u.KratosIdentityID, "reason", reason, "cause", cause, "rollback_err", err)
		}
	}
	if err := d.Users.Delete(ctx, u.ID); err != nil && d.Log != nil {
		d.Log.Error("user create failed and panel rollback failed", "user_id", u.ID, "reason", reason, "cause", cause, "rollback_err", err)
	}
}

// mapInsertErr translates a Users.Create error into the right
// sentinel. Username collision is the common case + caller wants
// 409 not 500 for it.
func mapInsertErr(err error, effective *string) error {
	if err == nil {
		return nil
	}
	// The users trigger refused the package (migration 000374).
	if errors.Is(err, repository.ErrPackageOwnerMismatch) {
		return err
	}
	// Repository abstraction layer returns a typed sentinel for any
	// unique-index collision. Treat as username/email collision based
	// on whether an effective username was derived for this create.
	if errors.Is(err, repository.ErrConflict) {
		if effective != nil {
			return fmt.Errorf("%w: %v", ErrUsernameTaken, *effective)
		}
		return ErrEmailTaken
	}
	s := err.Error()
	if strings.Contains(s, "Duplicate entry") || strings.Contains(s, "1062") {
		// Mariadb duplicate-key. Could be username OR email — the
		// error string contains the index name; cheap substring
		// match resolves which.
		switch {
		case strings.Contains(s, "username"):
			return fmt.Errorf("%w: %v", ErrUsernameTaken, *effective)
		case strings.Contains(s, "email"):
			return ErrEmailTaken
		default:
			// Fall back to ErrUsernameTaken when we can tell from
			// the effective username path; else generic conflict.
			if effective != nil {
				return fmt.Errorf("%w: %v", ErrUsernameTaken, *effective)
			}
			return ErrEmailTaken
		}
	}
	return fmt.Errorf("%w: %v", ErrInternal, err)
}

// UserFromEmail derives a Linux username from an email. Takes the
// part before '@'. Callers validate downstream (usernameRe). Same
// shape as the legacy linuxUserFromEmail in internal/api.
func UserFromEmail(email string) string {
	if i := strings.IndexByte(email, '@'); i > 0 {
		return email[:i]
	}
	return ""
}
