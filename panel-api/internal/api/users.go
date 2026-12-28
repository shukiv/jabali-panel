package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/emailaddr"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/audit"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

// UserHandlerConfig plugs the users resource handlers into the router. Repo
// is the only required field; BcryptCost defaults to bcrypt.DefaultCost;
// Agent is optional and used for best-effort OS user provisioning.

// userReconciler is the reconciler surface the users handlers need: the limits
// reconcile after a package change (this satisfies userops.LimitsReconciler, so
// it can be handed straight to SetPackage) and the SSH-key reconcile after a
// forwarding toggle. An interface so a nil is a genuine nil and tests can fake it.
type userReconciler interface {
	ReconcileUserLimits(ctx context.Context)
	ReconcileSSHKeysForUser(ctx context.Context, userID string) error
}

type UserHandlerConfig struct {
	AppSecSync      func(ctx context.Context, name string) error
	Repo            repository.UserRepository
	BcryptCost      int
	Agent           agent.AgentInterface
	StrictRateLimit gin.HandlerFunc
	Domains         repository.DomainRepository
	Databases       repository.DatabaseRepository
	DatabaseUsers   repository.DatabaseUserRepository
	// DBUserGrants drives the GH #1238 grant re-point on rename.
	DBUserGrants repository.DatabaseUserGrantRepository
	// ResourceStats batch-computes the GH #1242 at-a-glance per-user counts +
	// monthly bandwidth for the Users list. Optional; nil omits the stats.
	ResourceStats repository.UserResourceStatsRepository
	// FtpAccounts is reaped on user delete (JAB-265). It's also the GH #1238
	// rename preflight's refusal check (a tenant with FTP/SFTP subaccounts is
	// refused in v1 — their jails are bind-mounted under the home).
	FtpAccounts repository.FtpAccountRepository
	// PythonApps is the other GH #1238 rename refusal check (a tenant with
	// Python apps is refused in v1 — their app-roots need move handling).
	PythonApps repository.PythonAppRepository
	DockerApps repository.DockerAppRepository
	Mailboxes  repository.MailboxRepository
	Packages   repository.PackageRepository
	Resellers  repository.ResellerRepository
	// PortAllocations frees a domain's reverse-proxy loopback port (GH #1175)
	// during the account-delete cascade. Optional.
	PortAllocations repository.PortAllocationRepository
	// DomainTeardowns persists the JAB-236 tombstones that make the
	// cascade's domain teardown durable across panel restarts.
	DomainTeardowns repository.DomainTeardownRepository
	UserTeardowns   repository.UserTeardownRepository
	// Reconciler is the reconciler surface the user handlers dispatch to: the
	// limits reconcile after an admin package change (via userops.SetPackage,
	// which it satisfies) and the SSH-key reconcile after a forwarding toggle.
	// Typed as an interface (JAB-283) so tests can inject a fake and an unset
	// field is a genuine nil; prod passes the real *reconciler.Reconciler.
	Reconciler userReconciler
	Log        *slog.Logger
	// AuditEvents records the admin SSH-forwarding toggle (GH #1229), a
	// hardening-relaxation control. Optional; nil skips the audit write.
	AuditEvents repository.AuditEventRepository
	// BackupSchedules + Notify: deleting the last account of an account backup
	// schedule disables the schedule and tells the admins. Optional.
	BackupSchedules repository.BackupScheduleRepository
	Notify          userops.ScheduleNotifier
	// Redis is the shared client used to revoke a tenant's wp_<osuser> cache
	// ACL user on the delete cascade (GH #408). Optional; nil skips revoke.
	Redis *redis.Client

	// KratosClient is the (required in production) identity-provider client.
	// POST /users atomically creates both a panel user row and a Kratos
	// identity; if the client is nil (dev-without-Kratos), the identity
	// write is skipped and the panel row is created in isolation.
	KratosClient *kratosclient.Client

	// MailCredentials removes the suspended user's mail app passwords and API
	// keys at once (mailcreds.Sweeper). Optional: nil leaves it to the
	// reconciler's next tick.
	MailCredentials userops.MailCredentialSweeper

	// CronJobs: a suspension takes the account's cron timers off at once.
	CronJobs repository.CronJobRepository

	// BackgroundWorkers and SSOKey: a suspension stops the account's
	// background workers, and a lifted one starts them again (GH #2878).
	BackgroundWorkers repository.BackgroundWorkerRepository
	SSOKey            *ssokey.Key

	// C2a containment: repository + apply function for delete cascade / rename guard.
	AccountContainments repository.AccountContainmentRepository
	ApplyContainment    func(ctx context.Context) []string
	// WebDomainAliases: the delete of a mail-contained account records its
	// aliases on the teardown tombstone (C2b-1).
	WebDomainAliases repository.WebDomainAliasRepository

	// Containment is the one containops.Deps (containwire.Build) behind the
	// admin contain / release routes; unset, those routes answer 503.
	Containment containops.Deps
	// Recorder takes the audit event the detached containment apply writes
	// when it finishes. Optional.
	Recorder audit.Recorder
}

// kratosEnabled reports whether the Kratos client is wired up on this handler
// config. Dev/test paths leave it nil; production always sets it.
func (c UserHandlerConfig) kratosEnabled() bool {
	return c.KratosClient != nil
}

// Paging defaults/limits chosen so a misbehaving client can't issue
// million-row sweeps, and the SPA can ask for reasonable page sizes without
// extra config.
const (
	defaultUsersPageSize = 20
	maxUsersPageSize     = 200
)

// RegisterUserRoutes mounts /users* on g. g must already enforce RequireAuth.
//
// Authorisation:
//   - list / create / delete → admin only (RequireAdmin)
//   - get / patch            → admin or owner (RequireOwner)
//
// Fine-grained rules (can't demote the last admin, owner must provide
// current_password to change their own password, etc.) live inside the
// handler functions where they can return informative errors.
func RegisterUserRoutes(g *gin.RouterGroup, cfg UserHandlerConfig) {
	if cfg.BcryptCost == 0 {
		cfg.BcryptCost = bcrypt.DefaultCost
	}
	h := &userHandler{cfg: cfg}

	g.GET("/users", middleware.RequireAdmin(), h.list)
	g.POST("/users", middleware.RequireAdmin(), h.create)
	g.GET("/users/:id", middleware.RequireOwner("id"), h.get)
	g.PATCH("/users/:id", middleware.RequireOwner("id"), h.update)
	g.DELETE("/users/:id", middleware.RequireAdmin(), h.delete)
	reprov := []gin.HandlerFunc{middleware.RequireAdmin()}
	if cfg.StrictRateLimit != nil {
		reprov = append(reprov, cfg.StrictRateLimit)
	}
	reprov = append(reprov, h.reprovision)
	g.POST("/users/:id/reprovision", reprov...)

	// Admin-only per-user systemd slice status (Step 8 of per-user-slices).
	g.GET("/admin/users/:id/slice-status", middleware.RequireAdmin(), h.sliceStatus)
	// GH #338 active sessions.
	g.GET("/admin/sessions", middleware.RequireAdmin(), h.listSessions)
	g.DELETE("/admin/sessions/:id", middleware.RequireAdmin(), h.revokeSession)

	// Admin-only 2FA reset for locked-out users (Kratos JSON-Patch
	// removes totp, lookup_secret and webauthn credentials).
	g.POST("/admin/users/:id/2fa/reset", middleware.RequireAdmin(), h.reset2FA)
	g.POST("/admin/users/:id/password/reset", middleware.RequireAdmin(), h.resetPassword)

	// Admin-only user suspend / unsuspend. Suspending pushes the
	// user offline in three steps: flag, Kratos state=inactive,
	// bulk-disable owned domains. See users_suspend.go.
	g.POST("/admin/users/:id/suspend", middleware.RequireAdmin(), h.suspend)
	g.POST("/admin/users/:id/unsuspend", middleware.RequireAdmin(), h.unsuspend)

	// Account containment (users_contain.go).
	g.GET("/admin/users/:id/containment", middleware.RequireAdmin(), h.getContainment)
	g.POST("/admin/users/:id/contain", middleware.RequireAdmin(), h.contain)
	g.POST("/admin/users/:id/release", middleware.RequireAdmin(), h.release)

	// GH #1229: admin opt-in for a user's SSH TCP forwarding (VS Code
	// Remote-SSH). Admin-only to flip; the tenant can read their own status.
	g.GET("/admin/users/:id/ssh-forwarding", middleware.RequireAdmin(), h.getSSHForwarding)
	g.POST("/admin/users/:id/ssh-forwarding", middleware.RequireAdmin(), h.setSSHForwarding)

	// GH #1238: rename a tenant's Linux/login username in place. Admin-only,
	// and JAB-380 recent-auth step-up is enforced inside the handler (it's a
	// data-moving, login-changing operation).
	g.POST("/admin/users/:id/rename", middleware.RequireAdmin(), h.rename)
	g.GET("/me/ssh-forwarding", h.mySSHForwarding)
}

type userHandler struct{ cfg UserHandlerConfig }

// ---------- request / response shapes ----------

type createUserRequest struct {
	Email         string  `json:"email"                    binding:"omitempty,email"`
	Password      string  `json:"password"                 binding:"required,min=10"`
	Username      *string `json:"username,omitempty"       binding:"omitempty,min=1,max=32"`
	NameFirst     string  `json:"name_first"`
	NameLast      string  `json:"name_last"`
	IsAdmin       bool    `json:"is_admin"`
	PackageID     *string `json:"package_id,omitempty"`
	SkipProvision bool    `json:"skip_provision,omitempty"`
}

// updateUserRequest uses pointers so the handler can distinguish "omit this
// field" from "set this field to the zero value" (e.g. clearing a name).
// Passwords are intentionally absent: they live in Kratos post-M20, and
// users change them through the Kratos self-service settings flow rather
// than PATCHing a panel row.
type updateUserRequest struct {
	// Email is validated in the handler, not via the binding `email` tag: a
	// *string pointer to "" is non-nil, so validator omitempty does NOT skip
	// it and the empty string fails `email` (GH #258 — email is optional).
	Email     *string `json:"email,omitempty"`
	NameFirst *string `json:"name_first,omitempty"`
	NameLast  *string `json:"name_last,omitempty"`
	IsAdmin   *bool   `json:"is_admin,omitempty"`
	PackageID *string `json:"package_id,omitempty"`
	// Password, when set, rotates the user's auth password: bcrypt-hashed
	// into the DB row, pushed to Kratos via Identity API, and (for users
	// with an OS account) synced to the system passwd via the agent's
	// user.password command. Empty string is treated as "no change" so the
	// admin UI can omit the field on submits where the form left it blank.
	Password *string `json:"password,omitempty" binding:"omitempty,min=10"`
	// CurrentPassword is required when a non-admin OWNER rotates their own
	// password (GH #482): re-authentication before a password change. Admins
	// resetting another user's password do not supply it.
	CurrentPassword *string `json:"current_password,omitempty"`
}

type reprovisionRequest struct {
	Password string `json:"password" binding:"required,min=10"`
}

type listUsersResponse struct {
	Data     []userListRow `json:"data"`
	Total    int64         `json:"total"`
	Page     int           `json:"page"`
	PageSize int           `json:"page_size"`
}

// userListRow is a Users-list row: the user, plus the GH #1242 at-a-glance
// resource roll-up (counts + monthly bandwidth). The embedded User inlines its
// JSON fields, so the shape is the old user object with an extra `resources`.
type userListRow struct {
	models.User
	Resources      repository.UserResourceStats `json:"resources"`
	IsReseller     bool                         `json:"is_reseller"`
	ParentUsername *string                      `json:"parent_username"`
	// Contained: the account has a containment record. Display only.
	Contained bool `json:"contained"`
}

// ---------- handlers ----------

func (h *userHandler) list(c *gin.Context) {
	page, pageSize, opts := parseListOptions(c, defaultUsersPageSize, maxUsersPageSize)
	// Optional ?is_admin=true|false scopes the result. Anything else is
	// silently ignored so the legacy "list all" behaviour stays intact.
	switch c.Query("is_admin") {
	case "true":
		t := true
		opts.IsAdmin = &t
	case "false":
		f := false
		opts.IsAdmin = &f
	}
	// Optional ?suspended=true|false filter. Admin Users page chips
	// All / Active / Suspended map to absent / false / true respectively.
	switch c.Query("suspended") {
	case "true":
		t := true
		opts.Suspended = &t
	case "false":
		f := false
		opts.Suspended = &f
	}
	users, total, err := h.cfg.Repo.List(c.Request.Context(), opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}

	// GH #1242: attach the at-a-glance per-user counts + monthly bandwidth,
	// batched over the page's ids. Non-fatal — a stats failure still renders the
	// list (rows just carry zero resources).
	var stats map[string]repository.UserResourceStats
	if h.cfg.ResourceStats != nil && len(users) > 0 {
		ids := make([]string, len(users))
		for i := range users {
			ids[i] = users[i].ID
		}
		now := time.Now()
		monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		// GH #1242: use whatever came back even on a partial error — the
		// aggregator now returns the metrics that succeeded instead of nil, so one
		// failing query no longer zeros the whole Resources column.
		s, serr := h.cfg.ResourceStats.Fetch(c.Request.Context(), ids, monthStart)
		stats = s
		if serr != nil {
			h.log().WarnContext(c.Request.Context(), "users list: resource stats partial", "error", serr)
		}
	}

	parentIDs := make([]string, 0, len(users))
	for i := range users {
		if users[i].ParentUserID != nil {
			parentIDs = append(parentIDs, *users[i].ParentUserID)
		}
	}
	parentNames := map[string]*string{}
	if len(parentIDs) > 0 {
		parents, parentErr := h.cfg.Repo.FindByIDs(c.Request.Context(), parentIDs)
		if parentErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		for i := range parents {
			parentNames[parents[i].ID] = parents[i].Username
		}
	}
	contained := h.containedSet(c.Request.Context())
	rows := make([]userListRow, len(users))
	for i := range users {
		row := userListRow{User: users[i], Resources: stats[users[i].ID], IsReseller: users[i].IsReseller, Contained: contained[users[i].ID]}
		if users[i].ParentUserID != nil {
			row.ParentUsername = parentNames[*users[i].ParentUserID]
		}
		rows[i] = row
	}
	c.JSON(http.StatusOK, listUsersResponse{
		Data:     rows,
		Total:    total,
		Page:     page,
		PageSize: pageSize,
	})
}

// containedSet is the ids of the accounts that have a containment record. It
// only feeds a list badge, so a missing repo or a read error logs once and
// returns an empty set instead of failing the list.
func (h *userHandler) containedSet(ctx context.Context) map[string]bool {
	set := map[string]bool{}
	if h.cfg.AccountContainments == nil {
		return set
	}
	rows, err := h.cfg.AccountContainments.ListAll(ctx)
	if err != nil {
		h.log().WarnContext(ctx, "users list: containment read failed", "error", err)
		return set
	}
	for i := range rows {
		set[rows[i].UserID] = true
	}
	return set
}

func (h *userHandler) get(c *gin.Context) {
	u, err := h.cfg.Repo.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.translateErr(c, err)
		return
	}
	c.JSON(http.StatusOK, u)
}

// create is a thin REST wrapper around panel-api/internal/userops.Create.
// All validation, kratos atomic, agent provisioning, prefix handling
// and the panel-side row insert live in userops; this handler is
// purely HTTP envelope + status mapping (M41 ADR-0083 follow-up).
func (h *userHandler) create(c *gin.Context) {
	var req createUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "detail": err.Error()})
		return
	}
	// GH #2942: the same refusal an invalid address gets from the binding tag.
	if req.Email != "" && !emailaddr.FullyQualified(req.Email) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "detail": "Key: 'createUserRequest.Email' Error:Field validation for 'Email' failed on the 'email' tag"})
		return
	}
	// Creating an admin account requires a recent interactive sign-in.
	if req.IsAdmin && !requireRecentAuth(c, h.cfg.KratosClient, stepUpWindow) {
		return
	}
	res, err := userops.Create(c.Request.Context(), userops.Deps{
		Users:        h.cfg.Repo,
		Packages:     h.cfg.Packages,
		Agent:        h.cfg.Agent,
		KratosClient: h.cfg.KratosClient,
		BcryptCost:   h.cfg.BcryptCost,
		Log:          h.cfg.Log,
	}, userops.CreateInput{
		Email:         req.Email,
		Password:      req.Password,
		Username:      req.Username,
		NameFirst:     req.NameFirst,
		NameLast:      req.NameLast,
		IsAdmin:       req.IsAdmin,
		PackageID:     req.PackageID,
		SkipProvision: req.SkipProvision,
	})
	if err != nil {
		userOpsRESTError(c, h.cfg.Log, err)
		return
	}
	if res.ProvisionWarning != "" {
		c.JSON(http.StatusCreated, struct {
			*models.User
			ProvisionWarning string `json:"provision_warning"`
		}{
			User:             res.User,
			ProvisionWarning: res.ProvisionWarning,
		})
		return
	}
	c.JSON(http.StatusCreated, res.User)
}

// passwordTooLong answers a password bcrypt cannot hash (over
// userops.MaxPasswordBytes bytes).
func passwordTooLong(c *gin.Context) {
	c.JSON(http.StatusBadRequest, gin.H{
		"error":  "password_too_long",
		"detail": fmt.Sprintf("password must be at most %d bytes", userops.MaxPasswordBytes),
	})
}

// packageOwnerMismatch answers an admin who gave a reseller's own package to
// an account that is not that reseller's customer. The detail names the
// package and the reseller (never an id); the users trigger's error carries
// no names, so it gets a plain sentence.
func packageOwnerMismatch(c *gin.Context, err error) {
	c.JSON(http.StatusConflict, gin.H{"error": "package_owner_mismatch", "detail": packageOwnerMismatchDetail(err)})
}

func packageOwnerMismatchDetail(err error) string {
	var named *userops.PackageOwnerMismatchError
	if errors.As(err, &named) {
		return named.Error()
	}
	return "this package belongs to a reseller; only that reseller's customers can use it"
}

// userOpsRESTError translates userops sentinels to HTTP status + JSON. An
// error it cannot map is a 500 the caller sees only as "internal", so it is
// logged (GH #1938: an admin create failed with nothing in the journal).
func userOpsRESTError(c *gin.Context, log *slog.Logger, err error) {
	switch {
	case errors.Is(err, userops.ErrInvalidUsername):
		c.JSON(http.StatusBadRequest, gin.H{
			"error":  "invalid_username",
			"detail": err.Error(),
		})
	case errors.Is(err, userops.ErrInvalidPackage):
		c.JSON(http.StatusBadRequest, gin.H{
			"error":  "invalid_package_id",
			"detail": "hosting package not found",
		})
	case errors.Is(err, userops.ErrPackageOwnerMismatch):
		packageOwnerMismatch(c, err)
	case errors.Is(err, userops.ErrPasswordTooLong):
		passwordTooLong(c)
	case errors.Is(err, userops.ErrUsernameTaken):
		c.JSON(http.StatusConflict, gin.H{"error": "username_taken"})
	case errors.Is(err, userops.ErrPasswordInvalid):
		passwordRejected(c, err)
	case errors.Is(err, userops.ErrOSAccountExists):
		c.JSON(http.StatusConflict, gin.H{"error": "os_account_exists", "detail": fmt.Sprintf("an account named %s already exists on this server; choose another username", strings.TrimPrefix(err.Error(), userops.ErrOSAccountExists.Error()+": "))})
	case errors.Is(err, userops.ErrEmailTaken):
		c.JSON(http.StatusConflict, gin.H{"error": "email_taken"})
	case errors.Is(err, userops.ErrKratosFailed):
		c.JSON(http.StatusInternalServerError, gin.H{
			"error":  "identity_provider_failed",
			"detail": err.Error(),
		})
	default:
		if log != nil {
			log.Error("user create failed", "path", c.FullPath(), "err", err)
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
	}
}

func (h *userHandler) update(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		// Defence in depth — RequireAuth + RequireOwner should have stopped this.
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
		return
	}

	var req updateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "detail": err.Error()})
		return
	}
	// Checked up front: the other fields are saved before the password is
	// rotated, and a 400 must mean nothing was applied.
	if req.Password != nil {
		if err := userops.CheckPasswordLength(*req.Password); err != nil {
			passwordRejected(c, err)
			return
		}
	}

	// GH #258: email is optional. An empty string clears it; a non-empty value
	// must be a valid address. (createUserRequest's plain-string field already
	// allows empty via omitempty; the update pointer needs this explicit pass.)
	if req.Email != nil {
		if e := strings.TrimSpace(*req.Email); e != "" {
			if _, perr := mail.ParseAddress(e); perr != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_email", "detail": "email must be a valid address or empty"})
				return
			}
			*req.Email = e
		} else {
			*req.Email = ""
		}
	}

	// Only admins may toggle is_admin. A non-admin owner who sends the field
	// (even with their own current value) gets 403 — easier to reason about
	// than silently stripping it.
	if req.IsAdmin != nil && !authz.CanManageServer(authz.FromClaims(claims)) {
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return
	}

	ctx := c.Request.Context()
	id := c.Param("id")

	existing, err := h.cfg.Repo.FindByID(ctx, id)
	if err != nil {
		h.translateErr(c, err)
		return
	}

	// A reseller acting as a customer cannot change its email (the reseller's
	// own customer route cannot either). Refused before any write; an
	// unchanged address, which the settings form may resend, is not a change.
	if req.Email != nil && actingAsCustomerOfReseller(claims) {
		if strings.ToLower(strings.TrimSpace(*req.Email)) != strings.ToLower(strings.TrimSpace(existing.Email)) {
			c.JSON(http.StatusForbidden, gin.H{
				"error":   "act_as_cannot_change_email",
				"message": "The email address cannot be changed while a reseller acts as a customer",
			})
			return
		}
		// Same address: leave the stored value byte-for-byte.
		req.Email = nil
	}

	// GH #2942: a changed address must be fully qualified; an unchanged stored
	// one never blocks an unrelated edit.
	if req.Email != nil && *req.Email != "" && *req.Email != existing.Email && !emailaddr.FullyQualified(*req.Email) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_email", "detail": "email must be a valid address or empty"})
		return
	}

	// An address another account already holds cannot be taken by a caller who
	// is not a server admin (admins may set a shared address on purpose). The
	// compare is the column's own (`email = ?`), not a Go-side fold.
	if req.Email != nil && *req.Email != "" && *req.Email != existing.Email && !authz.CanManageServer(authz.FromClaims(claims)) {
		holders, ferr := h.cfg.Repo.FindAllByEmail(ctx, *req.Email, 2)
		if ferr != nil {
			h.translateErr(c, ferr)
			return
		}
		for i := range holders {
			if holders[i].ID != existing.ID {
				c.JSON(http.StatusConflict, gin.H{"error": "email_taken"})
				return
			}
		}
	}

	// Refuse demoting the last admin — otherwise a careless PATCH locks
	// everyone out. Check BEFORE mutating anything.
	if req.IsAdmin != nil && existing.IsAdmin && !*req.IsAdmin {
		n, err := h.cfg.Repo.CountAdmins(ctx)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		if n <= 1 {
			c.JSON(http.StatusConflict, gin.H{"error": "cannot_demote_last_admin"})
			return
		}
	}

	// Granting or removing admin, or setting an admin account's password (the
	// caller's own included), requires a recent interactive sign-in. Checked
	// before anything is written.
	changesAdmin := req.IsAdmin != nil && *req.IsAdmin != existing.IsAdmin
	setsAdminPassword := req.Password != nil && *req.Password != "" && existing.IsAdmin
	if (changesAdmin || setsAdminPassword) && !requireRecentAuth(c, h.cfg.KratosClient, stepUpWindow) {
		return
	}

	// Apply field-level updates. Repo.Update writes only the profile columns.
	profileChanged := (req.Email != nil && *req.Email != existing.Email) ||
		(req.NameFirst != nil && *req.NameFirst != existing.NameFirst) ||
		(req.NameLast != nil && *req.NameLast != existing.NameLast)
	if req.Email != nil {
		existing.Email = *req.Email
	}
	if req.NameFirst != nil {
		existing.NameFirst = *req.NameFirst
	}
	if req.NameLast != nil {
		existing.NameLast = *req.NameLast
	}
	// GH #1628 slice 3: the per-user webmail toggle (#316) is retired — the
	// webmail entitlement lives on the hosting package now, so there is no
	// per-user webmail field to apply here.

	// Persist. When an admin assigns/replaces/clears the package (admin-only,
	// GH #481 — the owner UI never sends the field), route through the User
	// Account Lifecycle operation (JAB-283): SetPackage validates the package
	// and every refusal answers BEFORE anything is written, writes the package
	// alone, and schedules the limits reconcile exactly once on an actual
	// change — the same operation the automation billing API already uses. The
	// profile fields follow, for every account, only when the request changed
	// one. Every other update persists the profile directly.
	if req.PackageID != nil && authz.CanManageServer(authz.FromClaims(claims)) {
		if err := userops.SetPackage(ctx, h.userOpsDeps(), existing, req.PackageID, h.cfg.Reconciler); err != nil {
			if errors.Is(err, userops.ErrInvalidPackage) {
				c.JSON(http.StatusBadRequest, gin.H{
					"error":  "invalid_package_id",
					"detail": "hosting package not found",
				})
				return
			}
			if errors.Is(err, userops.ErrPackageOwnerMismatch) {
				packageOwnerMismatch(c, err)
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		if profileChanged {
			if err := h.cfg.Repo.Update(ctx, existing); err != nil {
				h.translateErr(c, err)
				return
			}
		}
	} else if err := h.cfg.Repo.Update(ctx, existing); err != nil {
		h.translateErr(c, err)
		return
	}

	// Flip is_admin in its own call so the repo's privilege-safe Update
	// doesn't have to widen. Admin-only guard was checked above.
	if req.IsAdmin != nil {
		if err := h.cfg.Repo.SetAdmin(ctx, id, *req.IsAdmin); err != nil {
			h.translateErr(c, err)
			return
		}
		existing.IsAdmin = *req.IsAdmin
	}

	// Password rotation. Order: hash -> Kratos -> OS (agent) -> DB.
	// Kratos is the authoritative auth backend post-M20; if it fails the
	// DB hash stays old so login keeps working with the previous password.
	// OS sync is best-effort; failure surfaces as 500 with detail but the
	// Kratos+DB sides have already converged so login still works.
	if req.Password != nil && *req.Password != "" {
		// Re-authentication (GH #482): a non-admin owner changing their OWN
		// password must prove knowledge of the current one. Verified against the
		// stored bcrypt hash (kept in sync on every rotation). Admins are exempt
		// — they legitimately reset other accounts' passwords.
		if !authz.CanManageServer(authz.FromClaims(claims)) {
			if req.CurrentPassword == nil || *req.CurrentPassword == "" {
				c.JSON(http.StatusForbidden, gin.H{
					"error":  "current_password_required",
					"detail": "changing your password requires current_password",
				})
				return
			}
			if existing.PasswordHash == "" || !auth.VerifyPassword(existing.PasswordHash, *req.CurrentPassword) {
				c.JSON(http.StatusForbidden, gin.H{
					"error":  "current_password_invalid",
					"detail": "current_password does not match",
				})
				return
			}
		}
		// Shared rotation pipeline (ADR-0164): hash → Kratos → agent → DB.
		// The automation API calls the same userops.RotatePassword.
		if err := userops.RotatePassword(ctx, h.userOpsDeps(), existing, *req.Password); err != nil {
			switch {
			case errors.Is(err, userops.ErrPasswordTooLong):
				passwordTooLong(c)
			case errors.Is(err, userops.ErrPasswordInvalid):
				passwordRejected(c, err)
			case errors.Is(err, userops.ErrNoKratosIdentity):
				c.JSON(http.StatusConflict, gin.H{
					"error":  "no_kratos_identity",
					"detail": "user has no Kratos identity to update",
				})
			case errors.Is(err, userops.ErrKratosUnavailable):
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "kratos_unavailable"})
			case errors.Is(err, userops.ErrKratosSetPassword):
				c.JSON(http.StatusInternalServerError, gin.H{
					"error":  "kratos_error",
					"detail": errDetail(err, userops.ErrKratosSetPassword),
				})
			case errors.Is(err, userops.ErrAgentPassword):
				// JAB-114/#995: the agent error is logged inside
				// userops.RotatePassword, NEVER echoed. This path is reachable
				// by a NON-ADMIN owner via PATCH /users/:id, so echoing the
				// agent error would hand a tenant the root daemon's raw stderr
				// and filesystem paths. The sync flags below are the part the
				// client legitimately needs.
				c.JSON(http.StatusInternalServerError, gin.H{
					"error":         "agent_error",
					"kratos_synced": true,
					"db_synced":     false,
					"os_synced":     false,
				})
			default:
				c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			}
			return
		}
	}

	c.JSON(http.StatusOK, existing)
}

func (h *userHandler) delete(c *gin.Context) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
		return
	}
	id := c.Param("id")

	// Self-delete lockout protection: the only way out would be through the
	// DB, which is worse than just refusing here.
	if id == claims.UserID {
		c.JSON(http.StatusConflict, gin.H{"error": "cannot_delete_self"})
		return
	}

	// Last-admin lockout protection, same reasoning as demotion.
	target, err := h.cfg.Repo.FindByID(c.Request.Context(), id)
	if err != nil {
		h.translateErr(c, err)
		return
	}
	if target.IsAdmin {
		n, err := h.cfg.Repo.CountAdmins(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		if n <= 1 {
			c.JSON(http.StatusConflict, gin.H{"error": "cannot_delete_last_admin"})
			return
		}
		// Deleting an admin account requires a recent interactive sign-in.
		if !requireRecentAuth(c, h.cfg.KratosClient, stepUpWindow) {
			return
		}
	}

	// Full cascade extracted to userops.DeleteCascade (ADR-0164) so the
	// automation API and this handler share one destructive write path:
	// domains (+Stalwart purge, reconciler teardown) → MariaDB schemas +
	// users + mysqladmin shadow → docker apps (blocking on failure, Gitea
	// #532) → Kratos identity → Redis cache ACLs → users row → OS teardown.
	err = userops.DeleteCascade(c.Request.Context(), h.userOpsDeps(), h.userDeleteDeps(), target, claims.UserID)
	if err != nil {
		if errors.Is(err, userops.ErrResellerHasCustomers) {
			c.JSON(http.StatusConflict, gin.H{"error": "reseller_has_customers", "detail": err.Error()})
			return
		}
		var dte *userops.DockerTeardownError
		if errors.As(err, &dte) {
			c.JSON(http.StatusConflict, gin.H{
				"error":  "docker_teardown_failed",
				"detail": "refusing to delete user: Docker app teardown failed for " + strings.Join(dte.Slugs, ", ") + " — resolve on the host and retry",
			})
			return
		}
		// #1010 / db fix 541612543+4d455c150 (was inline; now shared via
		// DeleteCascade): a host-side MariaDB drop failed, so the account was KEPT
		// — the panel row is the only remaining handle on the orphaned schema or
		// login. Report which objects and keep the row addressable for a retry.
		var dbe *userops.DBCleanupError
		if errors.As(err, &dbe) {
			c.JSON(http.StatusInternalServerError, gin.H{
				"error":   "db_cleanup_failed",
				"objects": dbe.Objects,
				"detail": "the MariaDB database(s)/user(s) listed could not be dropped, so the account was kept; " +
					"deleting it now would leave them on the host with no panel row to reach them. Retry the delete once the agent is healthy.",
			})
			return
		}
		var cce *userops.CronCleanupError
		if errors.As(err, &cce) {
			c.JSON(http.StatusConflict, gin.H{"error": "cron_cleanup_failed", "job_ids": cce.JobIDs, "detail": "root cron jobs could not be removed, so the account was kept; retry once the agent is healthy"})
			return
		}
		h.translateErr(c, err)
		return
	}

	if target.Username != nil && *target.Username != "" && target.LinuxUID == nil {
		c.JSON(http.StatusOK, gin.H{
			"deleted":                  target.ID,
			"os_account_left_in_place": true,
			"warning":                  "server account left in place (not created by the panel)",
		})
		return
	}
	c.Status(http.StatusNoContent)
}

// userOpsDeps builds the shared userops dependency set from the handler
// config (one write path — ADR-0083/0164).
func (h *userHandler) userOpsDeps() userops.Deps {
	log := h.cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return userops.Deps{
		AccountContainments: h.cfg.AccountContainments,
		ApplyContainment:    h.cfg.ApplyContainment,
		AppSecSync:          h.cfg.AppSecSync,
		Users:               h.cfg.Repo,
		Packages:            h.cfg.Packages,
		Resellers:           h.cfg.Resellers,
		Domains:             h.cfg.Domains,
		DockerApps:          h.cfg.DockerApps,
		WebDomainAliases:    h.cfg.WebDomainAliases,
		DomainTeardowns:     h.cfg.DomainTeardowns,
		UserTeardowns:       h.cfg.UserTeardowns,
		PortAllocations:     h.cfg.PortAllocations,
		Agent:               h.cfg.Agent,
		KratosClient:        h.cfg.KratosClient,
		BcryptCost:          h.cfg.BcryptCost,
		Log:                 log,
	}
}

func (h *userHandler) userDeleteDeps() userops.DeleteDeps {
	return userops.DeleteDeps{
		Databases: h.cfg.Databases, DatabaseUsers: h.cfg.DatabaseUsers,
		FtpAccounts: h.cfg.FtpAccounts, PythonApps: h.cfg.PythonApps, CronJobs: h.cfg.CronJobs,
		BackupSchedules: h.cfg.BackupSchedules, Notify: h.cfg.Notify,
		RevokeCacheACLs: func(ctx context.Context, osUser string) error {
			return RevokeAllUserCacheACLs(ctx, h.cfg.Redis, osUser)
		},
	}
}

// errDetail strips a userops sentinel prefix ("<sentinel>: ") from a
// wrapped error so REST responses keep their pre-extraction detail text.
func errDetail(err, sentinel error) string {
	s := err.Error()
	prefix := sentinel.Error() + ": "
	if strings.HasPrefix(s, prefix) {
		return strings.TrimPrefix(s, prefix)
	}
	return s
}

func (h *userHandler) reprovision(c *gin.Context) {
	var req reprovisionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "detail": err.Error()})
		return
	}
	// Before the agent call: the OS account is created first, so a password
	// bcrypt then refuses would leave it set up with no panel hash.
	if err := userops.CheckPasswordLength(req.Password); err != nil {
		passwordRejected(c, err)
		return
	}

	ctx := c.Request.Context()
	id := c.Param("id")

	user, err := h.cfg.Repo.FindByID(ctx, id)
	if err != nil {
		h.translateErr(c, err)
		return
	}

	// Admins are panel-only; reprovisioning them would create a stray
	// OS account that shouldn't exist.
	if user.IsAdmin {
		c.JSON(http.StatusBadRequest, gin.H{"error": "admin_has_no_os_account"})
		return
	}

	// Username should always be set for non-admin users.
	if user.Username == nil || *user.Username == "" {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot_derive_username"})
		return
	}
	username := *user.Username

	// This endpoint is deliberately agent-first + synchronous. Manual
	// recovery needs to tell the admin whether the OS side actually
	// converged — firing a goroutine and returning 200 would hide the
	// real failure. If the agent call fails, the DB is untouched.
	if h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "agent_unavailable"})
		return
	}
	agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, agentErr := h.cfg.Agent.Call(agentCtx, "user.create", map[string]any{
		"username": username,
		"home_dir": "/home/" + username,
		"shell":    "/usr/local/bin/jabali-ssh-shell",
		"password": req.Password,
	})
	if agentErr != nil {
		if writeReprovisionAgentError(c, agentErr) {
			return
		}
		slog.Warn("reprovision agent call failed",
			"user_id", id, "username", username, "err", agentErr)
		// Logged above; not echoed (JAB-114) — agent errors carry root-daemon
		// stderr and host paths.
		c.JSON(http.StatusBadGateway, gin.H{"error": "agent_error"})
		return
	}

	// Agent succeeded — update DB hash so the panel password matches.
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), h.cfg.BcryptCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	user.PasswordHash = string(hash)
	// JAB-287: useradd allocated a fresh uid (the verb pins none), so persist it
	// or users.linux_uid drifts from the real OS uid — quota, nft skuid egress
	// dispatch, and SFTP all map the panel row through linux_uid. The password
	// sync (the load-bearing effect) is written first; each column has its own
	// single-column write so nothing else on the row is touched.
	if err := h.cfg.Repo.SetPasswordHash(ctx, id, user.PasswordHash); err != nil {
		h.translateErr(c, err)
		return
	}
	if uid := userops.ParseReprovisionedUID(raw); uid != nil {
		user.LinuxUID = uid
		if err := h.cfg.Repo.SetLinuxUID(ctx, id, uid); err != nil {
			h.translateErr(c, err)
			return
		}
	}
	// M33: re-evaluate maldet inotify watches (reprovision may have
	// recreated the home dir).
	go reloadMalwareMonitor(h.cfg.Agent)

	claims := ginctx.Claims(c)
	if claims != nil {
		slog.Info("audit",
			"event", "user_reprovisioned",
			"actor_id", claims.UserID,
			"target_id", id,
			"target_email", user.Email)
	}

	c.JSON(http.StatusOK, user)
}

func writeReprovisionAgentError(c *gin.Context, err error) bool {
	var ae *agent.AgentError
	if errors.As(err, &ae) && ae.Code == agent.CodeAlreadyExists {
		c.JSON(http.StatusConflict, gin.H{
			"error":  "os_account_exists",
			"detail": "a server account with this name already exists and was not created by the panel",
		})
		return true
	}
	return false
}

// ---------- helpers ----------

// translateErr maps repository sentinels to HTTP responses. Keep the branches
// narrow — any unknown error is internal.
func (h *userHandler) translateErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, repository.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
	case errors.Is(err, repository.ErrConflict):
		c.JSON(http.StatusConflict, gin.H{"error": "conflict"})
	default:
		slog.Warn("user handler internal error",
			"path", c.Request.URL.Path,
			"method", c.Request.Method,
			"err", err.Error())
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
	}
}

// parsePagination reads ?page=&page_size= with sane defaults. Negative or
// out-of-range values are clamped rather than rejected — the SPA can send
// whatever and still get data.
func parsePagination(c *gin.Context) (page, pageSize int) {
	page, _ = strconv.Atoi(c.Query("page"))
	if page < 1 {
		page = 1
	}
	pageSize, _ = strconv.Atoi(c.Query("page_size"))
	if pageSize < 1 {
		pageSize = defaultUsersPageSize
	}
	if pageSize > maxUsersPageSize {
		pageSize = maxUsersPageSize
	}
	return page, pageSize
}

var usernameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// validUsername returns true if s matches the POSIX username regex:
// ^[a-z_][a-z0-9_-]{0,31}$
func validUsername(s string) bool {
	return usernameRe.MatchString(s)
}

// linuxUserFromEmail derives a Linux username from an email. Takes the
// part before '@'. Callers are expected to validate downstream (the
// agent's user.create enforces the POSIX regex).
func linuxUserFromEmail(email string) string {
	if i := strings.IndexByte(email, '@'); i > 0 {
		return email[:i]
	}
	return ""
}

// reloadMalwareMonitor fires security.malware.monitor.reload after a
// user create/delete so LMD's inotify watches re-evaluate the
// /etc/passwd UID >= inotify_minuid set immediately. Best-effort:
// LMD's inotify_minutes=45 covers the case where this fails.
//
// Caller is expected to wrap in `go` so the user CRUD response does
// not block on systemctl. Cancel-safe via own short timeout.
func reloadMalwareMonitor(a agent.AgentInterface) {
	if a == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := a.Call(ctx, "security.malware.monitor.reload", map[string]any{}); err != nil {
		slog.Debug("malware monitor reload skipped", "err", err)
	}
}
