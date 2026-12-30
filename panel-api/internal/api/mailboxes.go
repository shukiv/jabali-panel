package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/mailboxops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/mailcreds"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

// MailboxHandlerConfig plugs the mailbox HTTP handlers into the router.
type MailboxHandlerConfig struct {
	Mailboxes repository.MailboxRepository
	Domains   repository.DomainRepository
	Agent     agent.AgentInterface
	// SSOKey + SSOTokens enable the webmail SSO flow (M6 Step 8 Phase B).
	// When either is nil, create/rotate still succeed but password_enc
	// stays NULL and POST /mailboxes/:id/sso returns 503 — matches the
	// panel-running-without-sso.key pre-M20 topology.
	SSOKey    *ssokey.Key
	SSOTokens repository.MailboxSSOTokenRepository
	// SSOTokenTTL controls how long a minted SSO token is valid before
	// the landing endpoint refuses it. Defaults to 5 minutes (matches
	// PhpMyAdmin SSO) when zero-valued.
	SSOTokenTTL time.Duration
	// Addresses clears a new mailbox's address from Stalwart's registry
	// before the row is written (mailaddrowner.Releaser). Nil refuses every
	// create: a stale registry alias would sign the new mailbox in to
	// another account.
	Addresses MailAddressReleaser
	// MailCredentials removes the mail server's app passwords and API keys a
	// mailbox may no longer use (mailcreds.Sweeper) when one is disabled.
	// Optional: nil leaves it to the reconciler's next tick.
	MailCredentials userops.MailCredentialSweeper
	// SSORateLimit bounds minting webmail sign-in links, per user. Wire from
	// rl.SSOPerActor(); nil disables it.
	SSORateLimit gin.HandlerFunc
	// StrictRateLimit bounds password changes, per user. Wire from
	// rl.StrictPerActor(); nil disables it.
	StrictRateLimit gin.HandlerFunc
	// Users and Packages give a create the domain owner's package limit on
	// email accounts (mailboxops.Deps). Without Users the limit is not
	// applied; app.go wires both.
	Users    repository.UserRepository
	Packages repository.PackageRepository
}

// MailAddressReleaser takes an address off the Stalwart accounts that still
// hold it as an alias (mailaddrowner.Releaser).
type MailAddressReleaser interface {
	// ReleaseAddress takes address off every account.
	ReleaseAddress(ctx context.Context, address string) error
	// ReleaseTo takes address off every account except owner's.
	ReleaseTo(ctx context.Context, address, owner string) error
}

const (
	defaultMailboxesPageSize = 20
	maxMailboxesPageSize     = 200

	// Mailbox quota floor/default + bcrypt cost are owned by the shared Mailbox
	// Lifecycle package (JAB-291) and aliased here so these handlers and the CLI
	// reference one source and can't drift.
	defaultMailboxQuotaBytes = mailboxops.DefaultQuotaBytes
	minMailboxQuotaBytes     = mailboxops.MinQuotaBytes
	mailboxBcryptCost        = mailboxops.BcryptCost

	// Agent call budget. Matches other handlers that SSH or shell out.
	mailboxAgentTimeout = 30 * time.Second
)

// RegisterMailboxRoutes mounts the mailbox endpoints under g:
//
//   - GET  /domains/:id/mailboxes               list mailboxes in a domain
//   - POST /domains/:id/mailboxes               create a mailbox
//   - GET  /mailboxes/:mbid                     fetch a single mailbox
//   - PATCH /mailboxes/:mbid                    update quota
//   - POST /mailboxes/:mbid/rotate-password     rotate (or set) password
//   - DELETE /mailboxes/:mbid                   destroy mailbox
//
// The domain-scoped create/list live under /domains/:id/mailboxes so
// ownership is enforced once (via the domain row). The per-mailbox
// endpoints look up the mailbox, resolve its domain, and re-check the
// same ownership — this matches how database_users / database-user-grants
// are split between /database-users and /database-user-grants.
//
// ADR-0042 + ADR-0045: the panel-API is the only writer. We INSERT the
// row first (Stalwart's SqlDirectory reads on every auth, no cache to
// invalidate), then fire the agent cmd as a typed no-op acknowledgement
// so the shape stays consistent with M7's per-resource pattern.
func RegisterMailboxRoutes(g *gin.RouterGroup, cfg MailboxHandlerConfig) {
	h := &mailboxHandler{cfg: cfg}

	g.GET("/domains/:id/mailboxes", h.list)
	g.POST("/domains/:id/mailboxes", h.create)

	g.GET("/admin/mailboxes", middleware.RequireAdmin(), h.listAllAdmin)

	// JAB-370 Workspace projection: the caller's own mailboxes across all their
	// domains in one owner-scoped, server-paginated query — replacing the
	// per-domain page_size=200 fan-out the tenant Mailboxes tab used to do.
	g.GET("/me/mailboxes", h.listWorkspace)

	mbox := g.Group("/mailboxes")
	mbox.GET("/:mbid", h.get)
	mbox.PATCH("/:mbid", h.update)
	mbox.POST("/:mbid/rotate-password", limitedRoute(cfg.StrictRateLimit, h.rotatePassword)...)
	mbox.POST("/:mbid/sso", limitedRoute(cfg.SSORateLimit, h.mintSSO)...)
	mbox.DELETE("/:mbid", h.delete)
}

type mailboxHandler struct{ cfg MailboxHandlerConfig }

// ---- Request / response types ----

type createMailboxRequest struct {
	// LocalPart — the "alice" in alice@example.com. Canonicalised
	// (lowercased, +tag stripped, ASCII-only) by internal/mailaddr
	// before we INSERT.
	LocalPart string `json:"local_part" binding:"required"`

	// Password — plaintext. We bcrypt it before storing. If empty,
	// we generate one and return it reveal-once in the response.
	Password string `json:"password"`

	// QuotaBytes — optional. Zero means "use default" (1 GiB).
	QuotaBytes uint64 `json:"quota_bytes"`

	// DisplayName — optional human-readable name (GH #197). Wired to the
	// Stalwart principal description → Bulwark webmail identity name.
	DisplayName string `json:"display_name"`

	// SendOnly (GH #371) — when true the mailbox can authenticate for SMTP
	// submission but never receives or stores mail. Handy for per-service
	// notification credentials.
	SendOnly bool `json:"send_only"`
}

type createMailboxResponse struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	QuotaBytes  uint64 `json:"quota_bytes"`
	DisplayName string `json:"display_name"`
	SendOnly    bool   `json:"send_only"`
	// Password is returned exactly once when the caller did NOT send a
	// password — the agent-computed random one. Empty when the caller
	// supplied their own.
	Password string `json:"password,omitempty"`
}

// mailboxPasswordRule is the weak_password detail for create and rotate.
const mailboxPasswordRule = "a mailbox password needs at least 8 characters and at most 72 bytes, with no control characters; leave it empty to generate one"

type rotateMailboxPasswordRequest struct {
	// NewPassword — optional. If empty, server generates one and
	// returns it reveal-once.
	NewPassword string `json:"new_password"`
}

type rotateMailboxPasswordResponse struct {
	Password string `json:"password,omitempty"`
}

// updateMailboxRequest is a partial update — any nil field is left
// unchanged. Used by the user edit + the admin Mail tab (GH #197).
type updateMailboxRequest struct {
	QuotaBytes  *uint64 `json:"quota_bytes"`
	DisplayName *string `json:"display_name"`
	IsDisabled  *bool   `json:"is_disabled"`
	SendOnly    *bool   `json:"send_only"`
}

type mailboxResponse struct {
	ID             string     `json:"id"`
	DomainID       string     `json:"domain_id"`
	Email          string     `json:"email"`
	DisplayName    string     `json:"display_name"`
	QuotaBytes     uint64     `json:"quota_bytes"`
	IsDisabled     bool       `json:"is_disabled"`
	SendOnly       bool       `json:"send_only"`
	LastUsageBytes uint64     `json:"last_usage_bytes"`
	LastUsageAt    *time.Time `json:"last_usage_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// ---- Handlers ----

func (h *mailboxHandler) list(c *gin.Context) {
	ctx := c.Request.Context()

	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	dom, err := h.cfg.Domains.FindByID(ctx, c.Param("id"))
	if err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if !authz.CanActOnResource(authz.FromClaims(claims), dom.UserID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
		return
	}

	page, pageSize, opts := parseListOptions(c, defaultMailboxesPageSize, maxMailboxesPageSize)
	opts.ExcludeSystem = true // GH #1056: the JAB-230 relay is infra, not a listed mailbox

	rows, total, err := h.cfg.Mailboxes.ListByDomainID(ctx, dom.ID, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if rows == nil {
		rows = []models.Mailbox{}
	}

	out := make([]mailboxResponse, len(rows))
	for i, mb := range rows {
		out[i] = toMailboxResponse(mb)
	}

	c.JSON(http.StatusOK, gin.H{
		"data":      out,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

func (h *mailboxHandler) create(c *gin.Context) {
	ctx := c.Request.Context()

	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	dom, err := h.cfg.Domains.FindByID(ctx, c.Param("id"))
	if err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if !authz.CanActOnResource(authz.FromClaims(claims), dom.UserID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
		return
	}

	var req createMailboxRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "detail": err.Error()})
		return
	}

	// Shared Mailbox Lifecycle create (JAB-291): the EmailEnabled gate, address
	// canonicalization, quota default/floor, password gen/hash/seal, duplicate
	// rule, and display_name/send_only all live in the op. Authorization stayed
	// here (the ownership check above).
	deps := mailboxops.Deps{Mailboxes: h.cfg.Mailboxes, SSOKey: h.cfg.SSOKey, Users: h.cfg.Users, Packages: h.cfg.Packages}
	if h.cfg.Addresses != nil {
		deps.Addresses = h.cfg.Addresses
	}
	mb, generatedPassword, err := mailboxops.Create(ctx, deps, mailboxops.CreateInput{
		Domain:      dom,
		LocalPart:   req.LocalPart,
		Password:    req.Password,
		QuotaBytes:  req.QuotaBytes,
		DisplayName: req.DisplayName,
		SendOnly:    req.SendOnly,
	}, h.notifyAgent)
	if err != nil {
		switch {
		case errors.Is(err, mailboxops.ErrOwnershipPending):
			c.JSON(http.StatusConflict, gin.H{"error": "domain_ownership_pending", "detail": "prove ownership of the domain before creating mailboxes"})
		case errors.Is(err, mailboxops.ErrEmailNotEnabled):
			c.JSON(http.StatusConflict, gin.H{"error": "email_not_enabled", "detail": "this domain's mail is hosted elsewhere: enable email on the domain, or create a send-only account"})
		case errors.Is(err, mailboxops.ErrInvalidLocalPart):
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_local_part", "detail": err.Error()})
		case errors.Is(err, mailboxops.ErrMailboxExists):
			c.JSON(http.StatusConflict, gin.H{"error": "mailbox_exists"})
		case errors.Is(err, mailboxops.ErrAddressInUse):
			c.JSON(http.StatusConflict, gin.H{"error": "address_in_use", "detail": "an alias, group or shared resource already uses this address"})
		case errors.Is(err, mailboxops.ErrMailServer):
			slog.Warn("mailbox create: mail server release failed", "err", err)
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "mail_server_unavailable", "detail": "the mail server could not be reached; try again"})
		case errors.Is(err, mailboxops.ErrQuotaExceeded):
			c.JSON(http.StatusConflict, gin.H{"error": "quota_exceeded", "resource": "email_accounts", "detail": "the hosting package allows no more email accounts"})
		case errors.Is(err, mailboxops.ErrQuotaUnavailable):
			slog.Warn("mailbox create: package limits unavailable", "err", err)
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "quota_unavailable", "detail": "the hosting package's limits cannot be loaded right now"})
		case errors.Is(err, mailboxops.ErrQuotaTooSmall):
			c.JSON(http.StatusBadRequest, gin.H{"error": "quota_too_small", "detail": "quota_bytes must be at least 16 MiB"})
		case errors.Is(err, mailboxops.ErrWeakPassword):
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "weak_password", "detail": mailboxPasswordRule})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		}
		return
	}

	c.JSON(http.StatusCreated, createMailboxResponse{
		ID:          mb.ID,
		Email:       mb.EmailCached,
		QuotaBytes:  mb.QuotaBytes,
		DisplayName: mb.DisplayName,
		SendOnly:    mb.SendOnly,
		Password:    generatedPassword,
	})
}

func (h *mailboxHandler) get(c *gin.Context) {
	ctx := c.Request.Context()

	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	mb, dom, err := h.loadMailboxWithAuth(ctx, c.Param("mbid"), claims)
	if err != nil {
		h.writeLoadErr(c, err)
		return
	}
	_ = dom

	c.JSON(http.StatusOK, toMailboxResponse(*mb))
}

func (h *mailboxHandler) update(c *gin.Context) {
	ctx := c.Request.Context()

	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	var req updateMailboxRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "detail": err.Error()})
		return
	}

	mb, dom, err := h.loadMailboxWithAuth(ctx, c.Param("mbid"), claims)
	if err != nil {
		h.writeLoadErr(c, err)
		return
	}

	// A send-only account on a domain whose mail is hosted elsewhere stays
	// send-only: one that receives would make this server hold mail for a
	// domain whose MX points elsewhere. Checked before any field is written.
	if req.SendOnly != nil && !*req.SendOnly && mb.SendOnly && models.MailHostedElsewhere(dom.EmailEnabled, dom.MailProvider) {
		c.JSON(http.StatusConflict, gin.H{"error": "mail_hosted_elsewhere", "detail": "this domain's mail is hosted elsewhere, so its accounts can only send"})
		return
	}

	// Quota.
	if req.QuotaBytes != nil {
		if *req.QuotaBytes < minMailboxQuotaBytes {
			c.JSON(http.StatusBadRequest, gin.H{
				"error":  "quota_too_small",
				"detail": "quota_bytes must be at least 16 MiB",
			})
			return
		}
		if err := h.cfg.Mailboxes.UpdateQuota(ctx, mb.ID, *req.QuotaBytes); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		mb.QuotaBytes = *req.QuotaBytes
		h.notifyAgent(ctx, "mailbox.set_quota", map[string]any{
			"id":          mb.ID,
			"email":       mb.LocalPart + "@" + dom.Name,
			"quota_bytes": *req.QuotaBytes,
		})
	}

	// Display name (GH #197). Stalwart's SqlDirectory reads display_name
	// as the principal description on the next auth, so new logins reflect
	// it; an already-created webmail identity may not retro-update until
	// re-login (best-effort, ADR note).
	if req.DisplayName != nil {
		name := strings.TrimSpace(*req.DisplayName)
		if len(name) > 255 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "display_name_too_long", "detail": "max 255 chars"})
			return
		}
		if err := h.cfg.Mailboxes.UpdateDisplayName(ctx, mb.ID, name); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		mb.DisplayName = name
		// Push the new description to the Stalwart account (GH #197) so
		// Bulwark webmail's From name updates. Best-effort: the DB is
		// authoritative; the agent sets the JMAP Account description.
		h.notifyAgent(ctx, "mailbox.set_display_name", map[string]any{
			"email":        mb.LocalPart + "@" + dom.Name,
			"display_name": name,
		})
	}

	// Enable / disable. queryLogin filters is_disabled = 0, so the change
	// takes effect on the next IMAP/SMTP authentication (live directory).
	// Stalwart answers JMAP (webmail) from its HTTP login cache, so a disable
	// also flushes that cache, or the mailbox kept its JMAP access.
	if req.IsDisabled != nil {
		if err := h.cfg.Mailboxes.SetDisabled(ctx, mb.ID, *req.IsDisabled); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		mb.IsDisabled = *req.IsDisabled
		if *req.IsDisabled {
			// The mail server checks the app passwords and API keys a mailbox
			// made itself, so they kept working after a disable. Best-effort:
			// the reconciler's mail.credentials pass is the backstop.
			if h.cfg.MailCredentials != nil {
				sctx, cancel := context.WithTimeout(ctx, mailboxAgentTimeout)
				removed, err := h.cfg.MailCredentials.SweepMailCredentials(sctx)
				cancel()
				logMailCredentialRemovals(removed, "mailbox disable")
				if err != nil {
					slog.Warn("mailbox disable: mail credentials sweep failed", "err", err)
				}
			}
			h.notifyAgent(ctx, "mail.auth_cache.flush", map[string]any{})
		}
	}

	if req.SendOnly != nil {
		if err := h.cfg.Mailboxes.SetSendOnly(ctx, mb.ID, *req.SendOnly); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
			return
		}
		mb.SendOnly = *req.SendOnly
	}

	mb.UpdatedAt = time.Now().UTC()
	c.JSON(http.StatusOK, toMailboxResponse(*mb))
}

func (h *mailboxHandler) rotatePassword(c *gin.Context) {
	ctx := c.Request.Context()

	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	var req rotateMailboxPasswordRequest
	// Body is optional here — empty body means "generate a new one". Any
	// other bind failure is the caller's mistake and changes nothing; the
	// error text is not echoed (it can quote the body).
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}

	mb, dom, err := h.loadMailboxWithAuth(ctx, c.Param("mbid"), claims)
	if err != nil {
		h.writeLoadErr(c, err)
		return
	}

	// Shared Mailbox Lifecycle rotate (JAB-291): hash + sealed envelope are
	// updated atomically — with a live SSO key the envelope is re-sealed, without
	// one it is cleared (never left stale, which previously made the SSO mint
	// decrypt to the old password Stalwart no longer accepts).
	generated, err := mailboxops.RotatePassword(ctx, mailboxops.Deps{
		Mailboxes: h.cfg.Mailboxes,
		SSOKey:    h.cfg.SSOKey,
	}, mb.LocalPart+"@"+dom.Name, req.NewPassword, h.notifyAgent)
	if err != nil {
		if errors.Is(err, mailboxops.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "mailbox_not_found"})
			return
		}
		if errors.Is(err, mailboxops.ErrWeakPassword) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "weak_password", "detail": mailboxPasswordRule})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}

	// The mail server checks the app passwords a mailbox made itself, so they
	// kept working after a password change. Remove the ones made before it
	// (and in the minute after it, while the login cache may still take the
	// old password), then flush the login cache that would still answer
	// them. Best-effort: the reconciler's mail.credentials pass is the
	// backstop, and runs again once that minute has passed.
	if h.cfg.MailCredentials != nil {
		sctx, cancel := context.WithTimeout(ctx, mailboxAgentTimeout)
		removed, err := h.cfg.MailCredentials.SweepMailCredentials(sctx)
		cancel()
		logMailCredentialRemovals(removed, "mailbox password change")
		if err != nil {
			slog.Warn("mailbox password change: mail credentials sweep failed", "err", err)
		}
		if len(removed) > 0 {
			h.notifyAgent(ctx, "mail.auth_cache.flush", map[string]any{})
		}
	}

	c.JSON(http.StatusOK, rotateMailboxPasswordResponse{Password: generated})
}

func (h *mailboxHandler) delete(c *gin.Context) {
	ctx := c.Request.Context()

	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	mb, dom, err := h.loadMailboxWithAuth(ctx, c.Param("mbid"), claims)
	if err != nil {
		h.writeLoadErr(c, err)
		return
	}

	// Shared Mailbox Lifecycle delete (JAB-291): destroy the Stalwart account
	// first (hard dependency), then the row — a failed destroy aborts before the
	// row delete so the DB never tombstones a mailbox whose Stalwart side is live.
	if err := mailboxops.Delete(ctx, h.cfg.Mailboxes, h.cfg.Agent.Call, mb.LocalPart+"@"+dom.Name); err != nil {
		switch {
		case errors.Is(err, mailboxops.ErrNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "mailbox_not_found"})
		case errors.Is(err, mailboxops.ErrAgentUnavailable):
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "agent_unavailable"})
		default:
			respondAgentErr(c, "agent_failed", err)
		}
		return
	}

	c.Status(http.StatusNoContent)
}

// mintSSOResponse carries the short-lived URL the UI redirects the
// user's browser to. `mail_host` is the mail.<domain> origin — exposed
// so the UI can render the full URL itself when preferred (matches
// the phpMyAdmin SSO response shape).
type mintSSOResponse struct {
	URL       string `json:"url"`
	MailHost  string `json:"mail_host"`
	ExpiresIn int    `json:"expires_in"`
}

// mintSSO handles POST /mailboxes/:mbid/sso. Returns a one-shot URL
// the panel UI opens in a new tab; the browser follows it, the
// landing endpoint at /sso/webmail on mail.<domain> consumes the
// token and forwards the user into Bulwark with a session cookie set.
//
// Auth model: admin or the mailbox's owning user (same scope as
// rotatePassword / updateQuota). Tokens are mailbox-scoped, so the
// "user who clicks" must be able to see the mailbox to begin with.
func (h *mailboxHandler) mintSSO(c *gin.Context) {
	ctx := c.Request.Context()
	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if h.cfg.SSOKey == nil || h.cfg.SSOTokens == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "sso_not_configured"})
		return
	}

	mb, dom, err := h.loadMailboxWithAuth(ctx, c.Param("mbid"), claims)
	if err != nil {
		h.writeLoadErr(c, err)
		return
	}
	// M6.6: password_enc is no longer required for SSO. The impersonate
	// flow uses Stalwart's master-user Basic header, not the mailbox's
	// plaintext password. The encrypted column stays on the model for
	// future IMAP-cred display features but isn't a SSO precondition.

	// 32 random bytes → base64url token (plaintext) + SHA-256 hash.
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	plaintextToken := base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256(raw)

	ttl := h.cfg.SSOTokenTTL
	if ttl == 0 {
		ttl = 5 * time.Minute
	}
	now := time.Now().UTC()
	tok := &models.MailboxSSOToken{
		ID:        ids.NewULID(),
		MailboxID: mb.ID,
		UserID:    claims.UserID,
		TokenHash: hex.EncodeToString(hash[:]),
		ExpiresAt: now.Add(ttl),
		CreatedAt: now,
	}
	if err := h.cfg.SSOTokens.Create(ctx, tok); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}

	mailHost := "mail." + dom.Name
	url := "https://" + mailHost + "/sso/webmail?token=" + plaintextToken
	c.JSON(http.StatusOK, mintSSOResponse{
		URL:       url,
		MailHost:  mailHost,
		ExpiresIn: int(ttl.Seconds()),
	})
}

// ---- helpers ----

// loadMailboxWithAuth fetches a mailbox by ID, loads its owning domain,
// and verifies that `claims` can see it (admin, or the domain's owner).
// Returns one of these error sentinels for the caller to translate:
//   - repository.ErrNotFound → 404
//   - errMailboxForbidden → 404 (same answer as a missing mailbox)
//   - any other err → 500
func (h *mailboxHandler) loadMailboxWithAuth(ctx context.Context, id string, claims *auth.AccessClaims) (*models.Mailbox, *models.Domain, error) {
	mb, err := h.cfg.Mailboxes.FindByID(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	dom, err := h.cfg.Domains.FindByID(ctx, mb.DomainID)
	if err != nil {
		return nil, nil, err
	}
	if !authz.CanActOnResource(authz.FromClaims(claims), dom.UserID) {
		return nil, nil, errMailboxForbidden
	}
	return mb, dom, nil
}

var errMailboxForbidden = &mailboxErr{kind: "forbidden"}

type mailboxErr struct{ kind string }

func (e *mailboxErr) Error() string { return "mailbox: " + e.kind }

func (h *mailboxHandler) writeLoadErr(c *gin.Context, err error) {
	if isNotFound(err) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return
	}
	if err == errMailboxForbidden {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
}

// notifyAgent runs an agent call without failing the HTTP response on
// error — per ADR-0013 inline-best-effort. If the agent is nil (tests)
// this is a no-op. Errors are swallowed; the panel's reconciler is
// responsible for re-asserting state agents dropped.
// logMailCredentialRemovals records each app password or API key a door's
// sweep took off a mail account, the same line the reconciler logs.
func logMailCredentialRemovals(removed []mailcreds.Removal, door string) {
	for _, rm := range removed {
		slog.Info("mail-credentials: removed a credential from a mail account",
			"account", rm.Account, "type", rm.Type, "reason", rm.Reason, "door", door)
	}
}

func (h *mailboxHandler) notifyAgent(ctx context.Context, command string, params any) {
	if h.cfg.Agent == nil {
		return
	}
	agentCtx, cancel := context.WithTimeout(ctx, mailboxAgentTimeout)
	defer cancel()
	_, _ = h.cfg.Agent.Call(agentCtx, command, params)
}

// adminMailboxResponse is a server-wide mailbox row for the admin Mail tab:
// the per-mailbox fields plus its domain + owner.
type adminMailboxResponse struct {
	mailboxResponse
	DomainName   string `json:"domain_name"`
	OwnerUserID  string `json:"owner_user_id"`
	UserUsername string `json:"user_username"`
}

// listAllAdmin returns the server-wide mailbox directory (admin-only) for the
// server-wide Mail tab. GET /api/v1/admin/mailboxes.
//
// The directory is server-paginated (JAB-370): at thousands of mailboxes the
// old unbounded read + client-side paging pulled every row (and, before
// #1301, every password hash) into the browser. It paginates only when the
// client sends ?page / ?page_size, so the owner-scoped admin user-overview
// read — which sends neither and consumes the whole array — keeps its
// historical unbounded behaviour. System principals are excluded in SQL, so
// the total and the page never disagree (GH #1056).
func (h *mailboxHandler) listAllAdmin(c *gin.Context) {
	ctx := c.Request.Context()

	// Admin owner-scope via ?user_id (#483).
	var ownerUserID string
	if uid := c.Query("user_id"); uid != "" {
		if !ids.IsValidULID(uid) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user_id"})
			return
		}
		ownerUserID = uid
	}

	// Paginate only when the client asks; otherwise Limit=0 → unbounded, the
	// behaviour non-paginating callers (the admin user-overview) depend on.
	paginated := c.Query("page") != "" || c.Query("page_size") != ""
	page, pageSize, opts := parseListOptions(c, defaultMailboxesPageSize, maxMailboxesPageSize)
	if !paginated {
		opts.Offset, opts.Limit = 0, 0
	}

	rows, total, err := h.cfg.Mailboxes.ListDirectoryPage(ctx, opts, ownerUserID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	out := make([]adminMailboxResponse, 0, len(rows))
	for _, r := range rows {
		// System rows are already excluded in SQL; the guard stays as a
		// defence-in-depth belt in case the projection ever changes.
		if r.Mailbox.System {
			continue
		}
		out = append(out, adminMailboxResponse{
			mailboxResponse: toMailboxResponse(r.Mailbox),
			DomainName:      r.DomainName,
			OwnerUserID:     r.OwnerUserID,
			UserUsername:    r.UserUsername,
		})
	}
	resp := gin.H{"data": out, "total": total}
	if paginated {
		resp["page"] = page
		resp["page_size"] = pageSize
	}
	c.JSON(http.StatusOK, resp)
}

// workspaceMailboxResponse is a directory row for the tenant Workspace. It is
// the admin row minus the owner columns — every row belongs to the caller, so
// owner_user_id / user_username would be redundant (and the caller's own id has
// no place being echoed back on a self-scoped list).
type workspaceMailboxResponse struct {
	mailboxResponse
	DomainName string `json:"domain_name"`
}

// listWorkspace serves GET /api/v1/me/mailboxes — the caller's own mailboxes
// across every domain they own, server-paginated (JAB-370 Workspace
// projection). It replaces the tenant Mailboxes tab's per-domain
// page_size=200 fan-out (one request per domain, silently truncating any domain
// past 200) with one owner-scoped constant query.
//
// Isolation-critical: the owner scope is taken from the Kratos session, never
// from a request parameter. Unlike listAllAdmin there is NO ?user_id — a tenant
// cannot widen the query to another user's mailboxes. Always paginated (the tab
// is the only consumer), so page/page_size always ride the envelope.
func (h *mailboxHandler) listWorkspace(c *gin.Context) {
	ctx := c.Request.Context()

	claims := ginctx.Claims(c)
	if claims == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}

	page, pageSize, opts := parseListOptions(c, defaultMailboxesPageSize, maxMailboxesPageSize)

	rows, total, err := h.cfg.Mailboxes.ListDirectoryPage(ctx, opts, claims.UserID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	out := make([]workspaceMailboxResponse, 0, len(rows))
	for _, r := range rows {
		// System rows are already excluded in SQL; the guard stays as a
		// defence-in-depth belt in case the projection ever changes.
		if r.Mailbox.System {
			continue
		}
		out = append(out, workspaceMailboxResponse{
			mailboxResponse: toMailboxResponse(r.Mailbox),
			DomainName:      r.DomainName,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"data":      out,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
	})
}

func toMailboxResponse(mb models.Mailbox) mailboxResponse {
	return mailboxResponse{
		ID:             mb.ID,
		DomainID:       mb.DomainID,
		Email:          mb.EmailCached,
		DisplayName:    mb.DisplayName,
		QuotaBytes:     mb.QuotaBytes,
		IsDisabled:     mb.IsDisabled,
		SendOnly:       mb.SendOnly,
		LastUsageBytes: mb.LastUsageBytes,
		LastUsageAt:    mb.LastUsageAt,
		CreatedAt:      mb.CreatedAt,
		UpdatedAt:      mb.UpdatedAt,
	}
}
