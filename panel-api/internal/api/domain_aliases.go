// Web domain aliases (GH #1625).
//
// Routes (mounted under /api/v1/domains/:id/aliases):
//
//	GET               list aliases for one domain
//	POST              add an alias hostname
//	DELETE /:alias_id remove one alias
//
// An alias is served from the SAME vhost + docroot as the owning web
// domain: the reconciler adds every alias to the main server block's
// server_name, and — only when the alias resolves DIRECTLY to this
// server — to the domain's TLS cert as a SAN (a CDN-fronted alias is
// left off the cert on purpose; see reconciler.sanHostnamesForDomain).
//
// Authorization mirrors the ACL routes: admins read+write any; users
// only their own domains. Cross-tenant access returns 404 (not 403) to
// avoid leaking domain existence.
package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// DomainAliasHandlerConfig wires the routes. Domains + Aliases repos are
// required; nil disables route registration. Certs + Settings are
// optional enrichment (per-alias cert coverage and the panel-FQDN
// denylist) — nil degrades safely.
type DomainAliasHandlerConfig struct {
	Domains  repository.DomainRepository
	Aliases  repository.WebDomainAliasRepository
	Certs    repository.SSLCertificateRepository
	Settings repository.ServerSettingsRepository
	// SharedCerts backs the guard on hostnames a shared certificate's lineage
	// uses. Nil means unwired.
	SharedCerts repository.SharedCertificateRepository
	// Reconciler hook so a CRUD mutation kicks an immediate domain
	// converge (re-render server_name + reissue the cert) instead of
	// waiting for the next tick.
	Reconcile func(domainID string)
	// Ownership (GH #1816 / ADR-0170) reads the proof-required switch for a
	// new alias. Nil means proof is required.
	Ownership repository.DomainOwnershipRepository
}

func RegisterDomainAliasRoutes(g *gin.RouterGroup, cfg DomainAliasHandlerConfig) {
	if cfg.Domains == nil || cfg.Aliases == nil {
		return
	}
	h := &domainAliasHandler{cfg: cfg}
	rg := g.Group("/domains/:id/aliases")
	rg.GET("", h.list)
	rg.POST("", h.create)
	rg.DELETE("/:alias_id", h.delete)
}

type domainAliasHandler struct{ cfg DomainAliasHandlerConfig }

type createAliasRequest struct {
	Hostname string `json:"hostname" binding:"required"`
}

// aliasRow is the wire shape: the stored alias plus its live certificate
// coverage so the UI can show "cert pending — point DNS here" without a
// second call. cert_status is "active" when the issued leaf cert already
// names the alias, else "pending" (with pending_reason). ownership is the
// alias's own proof state (GH #1816) with the TXT record to publish, so the
// Aliases tab can show it without a call per alias.
type aliasRow struct {
	models.WebDomainAlias
	CertStatus    string        `json:"cert_status"`
	PendingReason string        `json:"pending_reason,omitempty"`
	Ownership     ownershipView `json:"ownership"`
}

const (
	aliasCertActive  = "active"
	aliasCertPending = "pending"
)

func (h *domainAliasHandler) list(c *gin.Context) {
	dom, ok := h.resolveDomain(c)
	if !ok {
		return
	}
	rows, err := h.cfg.Aliases.ListByDomain(c.Request.Context(), dom.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	out := make([]aliasRow, 0, len(rows))
	covered := h.coveredSANs(c.Request.Context(), dom.ID)
	reason := h.pendingReason(c.Request.Context())
	for _, r := range rows {
		row := aliasRow{WebDomainAlias: r, CertStatus: aliasCertPending, PendingReason: reason, Ownership: aliasOwnershipView(&r)}
		if _, ok := covered[strings.ToLower(r.Hostname)]; ok {
			row.CertStatus = aliasCertActive
			row.PendingReason = ""
		}
		out = append(out, row)
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "total": len(out)})
}

func (h *domainAliasHandler) create(c *gin.Context) {
	dom, ok := h.resolveDomain(c)
	if !ok {
		return
	}
	var req createAliasRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "validation_failed", "detail": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	actorIsAdmin := authz.CanManageServer(authz.FromClaims(ginctx.Claims(c)))
	hostname, status, code, detail := h.validateAliasHostname(ctx, dom, req.Hostname, actorIsAdmin)
	if status != 0 {
		c.JSON(status, gin.H{"error": code, "detail": detail})
		return
	}
	row := &models.WebDomainAlias{
		ID:       ids.NewULID(),
		DomainID: dom.ID,
		Hostname: hostname,
	}
	// GH #1816 / ADR-0170: an alias is a new public name for the site, so it
	// gets the create-time decision against the domain's owner. A pending
	// alias is kept out of server_name and the certificate until its own
	// challenge record proves it.
	dec, derr := domainops.DecideOwnership(ctx, domainops.OwnershipDeps{
		Domains: h.cfg.Domains, Policy: ownershipPolicy(h.cfg.Ownership),
	}, hostname, dom.UserID, actorIsAdmin, nil)
	if derr == nil {
		derr = domainops.ApplyOwnershipDecision(&row.OwnershipState, dec, time.Now().UTC())
	}
	if derr != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if err := h.cfg.Aliases.Create(ctx, row); err != nil {
		// The UNIQUE index is the backstop for a race between the
		// pre-check and the insert; surface it as the same 409.
		if isDuplicateKeyErr(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "alias_exists", "detail": "that hostname is already an alias"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "create: " + err.Error()})
		return
	}
	if h.cfg.Reconcile != nil {
		h.cfg.Reconcile(dom.ID)
	}
	c.JSON(http.StatusCreated, aliasRow{
		WebDomainAlias: *row,
		CertStatus:     aliasCertPending,
		PendingReason:  h.pendingReason(ctx),
		Ownership:      aliasOwnershipView(row),
	})
}

func (h *domainAliasHandler) delete(c *gin.Context) {
	dom, ok := h.resolveDomain(c)
	if !ok {
		return
	}
	aliasID := c.Param("alias_id")
	row, err := h.cfg.Aliases.FindByID(c.Request.Context(), aliasID)
	if err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "alias_not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if row.DomainID != dom.ID {
		// Cross-domain alias — same 404 as cross-tenant domain access.
		c.JSON(http.StatusNotFound, gin.H{"error": "alias_not_found"})
		return
	}
	if err := h.cfg.Aliases.Delete(c.Request.Context(), aliasID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "delete: " + err.Error()})
		return
	}
	if h.cfg.Reconcile != nil {
		h.cfg.Reconcile(dom.ID)
	}
	c.JSON(http.StatusOK, gin.H{"id": aliasID, "deleted": true})
}

// resolveDomain looks up the domain by URL :id, enforces ownership, and
// writes the right HTTP error if it bails. Returns (nil, false) when the
// caller should stop.
func (h *domainAliasHandler) resolveDomain(c *gin.Context) (*models.Domain, bool) {
	claims := ginctx.Claims(c)
	if claims == nil {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthenticated"})
		return nil, false
	}
	dom, err := h.cfg.Domains.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
			return nil, false
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return nil, false
	}
	if !authz.CanActOnResource(authz.FromClaims(claims), dom.UserID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
		return nil, false
	}
	return dom, true
}

// AliasCollision reports whether a domain named `name` would claim an nginx
// server_name already held by another domain's web-domain alias (GH #1625).
// The guard and its fail-closed rule are the domain lifecycle module's
// (domainops.AliasCollision, JAB-279); this forwarder keeps the api call sites
// unchanged. A nil repo converts to a nil finder, which the module treats as
// unwired.
func AliasCollision(ctx context.Context, aliases repository.WebDomainAliasRepository, name string) (string, bool, error) {
	return domainops.AliasCollision(ctx, aliases, name)
}

// CrossTenantSuffixCollision reports whether a tenant claiming `name` would
// nest under, or wrap around, a domain another tenant owns (GH #1789, with the
// GH #1812 delegation opt-in). The guard and its fail-closed rule are the
// domain lifecycle module's (domainops.CrossTenantSuffixCollision, JAB-279);
// this forwarder keeps the api call sites unchanged.
func CrossTenantSuffixCollision(ctx context.Context, domains repository.DomainRepository, name, ownerID string) (string, bool, error) {
	return domainops.CrossTenantSuffixCollision(ctx, domains, name, ownerID)
}

// MailHostnameCollision reports whether a domain named name would be, or be
// a parent zone of, the panel's applied custom mail hostname (JAB-390). It
// forwards to domainops.MailHostnameCollision; a nil settings repo is
// unwired, and a read error is returned so the door fails closed.
func MailHostnameCollision(ctx context.Context, settings repository.ServerSettingsRepository, name string) (bool, error) {
	if settings == nil {
		return false, nil
	}
	return domainops.MailHostnameCollision(ctx, settings, name)
}

// validateAliasHostname normalizes + validates an alias hostname and
// enforces the collision rules. Returns (normalized, 0, "", "") on
// success, or (_, status, code, detail) to reject. Cheap syntactic
// checks run before any DB lookup.
func (h *domainAliasHandler) validateAliasHostname(ctx context.Context, dom *models.Domain, raw string, actorIsAdmin bool) (string, int, string, string) {
	d := aliasHostnameDeps{Domains: h.cfg.Domains, Aliases: h.cfg.Aliases, ActorIsAdmin: actorIsAdmin}
	if h.cfg.Settings != nil {
		d.Settings = h.cfg.Settings
	}
	if h.cfg.SharedCerts != nil {
		d.SharedCerts = h.cfg.SharedCerts
	}
	return checkAliasHostname(ctx, d, dom, raw)
}

// aliasHostnameDeps is what checkAliasHostname reads. Settings may be nil:
// the panel-name guard is then skipped (the alias page's optional wiring).
type aliasHostnameDeps struct {
	Domains      domainops.SuffixDomainFinder
	Aliases      domainops.AliasHostnameFinder
	Settings     domainops.MailSettingsReader
	ActorIsAdmin bool
	// SharedCerts may be nil: the shared-certificate guard is then skipped.
	SharedCerts domainops.SharedCertLineageLister
}

// checkAliasHostname is the alias page's hostname rule (GH #1625), shared
// with the account restore (RestoreAliasCheck, GH #1993).
func checkAliasHostname(ctx context.Context, h aliasHostnameDeps, dom *models.Domain, raw string) (string, int, string, string) {
	host := normalizeDomainName(raw)
	if err := validateDomainName(host); err != nil {
		return "", http.StatusBadRequest, "invalid_hostname", err.Error()
	}
	if host == dom.Name {
		return "", http.StatusBadRequest, "alias_is_primary", "that is already the domain's primary name"
	}
	if host == "www."+dom.Name {
		return "", http.StatusBadRequest, "alias_is_www", "enable www via the domain's www option, not as an alias"
	}
	// A web-disabled domain (DNS-only zone / mail-only domain) has no vhost, so
	// the reconciler never renders the alias into a server_name — the row would
	// be inert yet still squat a globally-unique hostname (the cheapest domain
	// type to create). Reject so an alias can only attach to a domain that
	// actually serves it (GH #1625).
	if dom.WebDisabled {
		return "", http.StatusBadRequest, "domain_has_no_web", "aliases require a web-hosted domain; this domain has web hosting disabled"
	}
	// The panel's own names — an alias here would shadow the panel's vhosts:
	// the panel FQDN and the derived mail.<hostname> (reserved even with no
	// panel-primary domain row, so the helper check below cannot catch it),
	// and the applied custom mail hostname (JAB-390). Fails closed: a hostname
	// that could not be cleared is refused.
	if h.Settings != nil {
		s, err := h.Settings.Get(ctx)
		if err != nil && !errors.Is(err, repository.ErrNotFound) {
			return "", http.StatusInternalServerError, "db_mail_hostname_lookup", "could not verify the hostname against the panel hostname and mail hostname"
		}
		if s != nil {
			if domainops.PanelReservedName(host, s.Hostname) {
				return "", http.StatusConflict, "alias_reserved_panel", "that hostname is reserved by the panel"
			}
			if applied, ok := models.AppliedMailHostname(s.MailHostname); ok && host == applied {
				return "", http.StatusConflict, "alias_reserved_panel", "that hostname is reserved by the panel"
			}
		}
	}
	// The lineage name of a shared certificate (wildcard.<d> for *.<d>). Fails
	// closed like the check above.
	if clash, err := domainops.SharedCertLineageCollision(ctx, h.SharedCerts, host); err != nil {
		return "", http.StatusInternalServerError, "db_shared_cert_lookup", "could not verify the hostname against the server certificates"
	} else if clash {
		return "", http.StatusConflict, "alias_reserved_certificate", "this name is reserved by a server certificate"
	}
	// Bare apex of any domain on the server (own primary already caught).
	if existing, err := h.Domains.FindByName(ctx, host); err == nil && existing != nil {
		return "", http.StatusConflict, "alias_taken_by_domain", "that hostname is already a domain on this server"
	}
	// Helper server_name of any domain — the cross-tenant hijack vector.
	for _, p := range domainops.AliasHelperPrefixes() {
		if !strings.HasPrefix(host, p) {
			continue
		}
		base := strings.TrimPrefix(host, p)
		if base == "" {
			continue
		}
		if existing, err := h.Domains.FindByName(ctx, base); err == nil && existing != nil {
			return "", http.StatusConflict, "alias_conflicts_helper", "that hostname is a reserved mail/web name for the domain " + base
		}
	}
	// GH #1789: a tenant's alias must not nest under, or wrap, another tenant's domain.
	if !h.ActorIsAdmin {
		if _, clash, err := domainops.CrossTenantSuffixCollision(ctx, h.Domains, host, dom.UserID); err != nil {
			return "", http.StatusInternalServerError, "alias_suffix_lookup", "could not check the hostname against other accounts' domains"
		} else if clash {
			return "", http.StatusConflict, "alias_conflicts_tenant", "that hostname is under, or contains, another account's domain"
		}
	}
	// Global alias uniqueness (the DB UNIQUE index is the backstop).
	if existing, err := h.Aliases.FindByHostname(ctx, host); err == nil && existing != nil {
		return "", http.StatusConflict, "alias_exists", "that hostname is already an alias"
	}
	return host, 0, "", ""
}

// coveredSANs returns the lowercased SAN set the domain's ISSUED leaf
// cert actually names, so the list handler can mark each alias
// active/pending truthfully (no DNS lookup). Empty when there is no cert
// repo, no cert row, or the leaf can't be read — every alias then reads
// as pending, which is the safe under-report.
func (h *domainAliasHandler) coveredSANs(ctx context.Context, domainID string) map[string]struct{} {
	if h.cfg.Certs == nil {
		return nil
	}
	cert, err := h.cfg.Certs.FindByDomainID(ctx, domainID)
	if err != nil || cert == nil {
		return nil
	}
	actual := actualWebCertSANs(cert.Status, cert.CertPath)
	if len(actual) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(actual))
	for _, s := range actual {
		set[strings.ToLower(s)] = struct{}{}
	}
	return set
}

// pendingReason is the tenant-facing explanation of the deliberate
// CDN-fronted-alias gap (GH #1625): only aliases that resolve directly
// to this server are added to the cert.
func (h *domainAliasHandler) pendingReason(ctx context.Context) string {
	ip := ""
	if h.cfg.Settings != nil {
		if s, err := h.cfg.Settings.Get(ctx); err == nil && s != nil {
			ip = strings.TrimSpace(s.PublicIPv4)
		}
	}
	if ip != "" {
		return "point an A/AAAA record for this hostname directly at " + ip +
			" to include it on the certificate; CDN-fronted aliases are not added automatically"
	}
	return "point an A/AAAA record for this hostname directly at this server " +
		"to include it on the certificate; CDN-fronted aliases are not added automatically"
}
