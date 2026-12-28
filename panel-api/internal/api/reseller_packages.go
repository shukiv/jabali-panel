package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/packageops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// ResellerPackageHandlerConfig wires a reseller's own packages
// (/reseller/packages). Each package is derived from an admin package on the
// reseller's allowed list and is never above it.
type ResellerPackageHandlerConfig struct {
	Users           repository.UserRepository       // required: loads the reseller
	Store           repository.ResellerPackageStore // required
	AuditEvents     repository.AuditEventRepository // optional
	Reconciler      PackageReconciler               // optional: SSH fan-out
	StrictRateLimit gin.HandlerFunc                 // optional
	Log             *slog.Logger
}

// resellerPackageLimit is how many packages a reseller may own (the
// repository enforces it); the list is one page of that size.
const resellerPackageLimit = 20

func RegisterResellerPackageRoutes(g *gin.RouterGroup, cfg ResellerPackageHandlerConfig) {
	if cfg.Users == nil || cfg.Store == nil {
		panic("api.RegisterResellerPackageRoutes: required dependencies are nil")
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	h := &resellerPackageHandler{cfg: cfg}
	r := g.Group("/reseller", middleware.RequireReseller())
	write := func(fn gin.HandlerFunc) []gin.HandlerFunc {
		if cfg.StrictRateLimit != nil {
			return []gin.HandlerFunc{cfg.StrictRateLimit, fn}
		}
		return []gin.HandlerFunc{fn}
	}
	r.GET("/packages", h.list)
	r.POST("/packages", write(h.create)...)
	r.GET("/packages/:id", h.get)
	r.PATCH("/packages/:id", write(h.update)...)
	r.DELETE("/packages/:id", write(h.delete)...)
}

type resellerPackageHandler struct{ cfg ResellerPackageHandlerConfig }

// resellerOwnPackage is the only shape the reseller package routes return.
// It carries the fields a reseller may set and nothing of the policy copied
// from the base (CPU, memory, PHP, egress, images, backups).
type resellerOwnPackage struct {
	ID                   string    `json:"id"`
	Name                 string    `json:"name"`
	BasePackageID        string    `json:"base_package_id"`
	BasePackageName      string    `json:"base_package_name"`
	DiskQuotaMB          uint32    `json:"disk_quota_mb"`
	BandwidthQuotaMB     uint32    `json:"bandwidth_quota_mb"`
	MaxDomains           uint32    `json:"max_domains"`
	MaxEmailAccounts     uint32    `json:"max_email_accounts"`
	MaxDatabases         uint32    `json:"max_databases"`
	MaxDatabaseUsers     uint32    `json:"max_database_users"`
	MaxFTPAccounts       uint32    `json:"max_ftp_accounts"`
	MaxBackgroundWorkers uint32    `json:"max_background_workers"`
	SSHEnabled           bool      `json:"ssh_enabled"`
	GitDeployEnabled     bool      `json:"git_deploy_enabled"`
	ComposerEnabled      bool      `json:"composer_enabled"`
	Customers            int64     `json:"customers"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

func ownPackageDTO(p *models.HostingPackage, baseName string, customers int64) resellerOwnPackage {
	base := ""
	if p.BasePackageID != nil {
		base = *p.BasePackageID
	}
	return resellerOwnPackage{
		ID: p.ID, Name: p.Name, BasePackageID: base, BasePackageName: baseName,
		DiskQuotaMB: p.DiskQuotaMB, BandwidthQuotaMB: p.BandwidthQuotaMB,
		MaxDomains: p.MaxDomains, MaxEmailAccounts: p.MaxEmailAccounts, MaxDatabases: p.MaxDatabases,
		MaxDatabaseUsers: p.MaxDatabaseUsers, MaxFTPAccounts: p.MaxFTPAccounts,
		MaxBackgroundWorkers: p.MaxBackgroundWorkers,
		SSHEnabled:           p.SSHEnabled, GitDeployEnabled: p.GitDeployEnabled, ComposerEnabled: p.ComposerEnabled,
		Customers: customers, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}

// resellerPackageFields is what a reseller may set. A field left out keeps
// the base's value on create and the current value on update. Any other JSON
// field is ignored: the rest of a package is copied from its base.
type resellerPackageFields struct {
	Name                 *string `json:"name"`
	DiskQuotaMB          *uint32 `json:"disk_quota_mb"`
	BandwidthQuotaMB     *uint32 `json:"bandwidth_quota_mb"`
	MaxDomains           *uint32 `json:"max_domains"`
	MaxEmailAccounts     *uint32 `json:"max_email_accounts"`
	MaxDatabases         *uint32 `json:"max_databases"`
	MaxDatabaseUsers     *uint32 `json:"max_database_users"`
	MaxFTPAccounts       *uint32 `json:"max_ftp_accounts"`
	MaxBackgroundWorkers *uint32 `json:"max_background_workers"`
	SSHEnabled           *bool   `json:"ssh_enabled"`
	GitDeployEnabled     *bool   `json:"git_deploy_enabled"`
	ComposerEnabled      *bool   `json:"composer_enabled"`
}

func (f resellerPackageFields) input() packageops.ResellerPackageInput {
	return packageops.ResellerPackageInput{
		Name: f.Name, DiskQuotaMB: f.DiskQuotaMB, BandwidthQuotaMB: f.BandwidthQuotaMB,
		MaxDomains: f.MaxDomains, MaxEmailAccounts: f.MaxEmailAccounts, MaxDatabases: f.MaxDatabases,
		MaxDatabaseUsers: f.MaxDatabaseUsers, MaxFTPAccounts: f.MaxFTPAccounts, MaxBackgroundWorkers: f.MaxBackgroundWorkers,
		SSHEnabled: f.SSHEnabled, GitDeployEnabled: f.GitDeployEnabled, ComposerEnabled: f.ComposerEnabled,
	}
}

type resellerCreatePackageRequest struct {
	BasePackageID string `json:"base_package_id"`
	resellerPackageFields
}

// resellerUpdatePackageRequest has no base_package_id: the base never changes.
type resellerUpdatePackageRequest struct {
	resellerPackageFields
}

// resellerPackageJSONField maps the packageops field names in its errors to
// the JSON names a client sent.
var resellerPackageJSONField = map[string]string{
	"DiskQuotaMB": "disk_quota_mb", "BandwidthQuotaMB": "bandwidth_quota_mb",
	"MaxDomains": "max_domains", "MaxEmailAccounts": "max_email_accounts",
	"MaxDatabases": "max_databases", "MaxDatabaseUsers": "max_database_users",
	"MaxFTPAccounts": "max_ftp_accounts", "MaxBackgroundWorkers": "max_background_workers", "SSHEnabled": "ssh_enabled",
	"GitDeployEnabled": "git_deploy_enabled", "ComposerEnabled": "composer_enabled",
}

func (h *resellerPackageHandler) reseller(c *gin.Context) (*models.User, bool) {
	return resolveReseller(c, h.cfg.Users)
}

// packageID answers 404 for an id that is not a ULID, before any lookup.
func (h *resellerPackageHandler) packageID(c *gin.Context) (string, bool) {
	id := c.Param("id")
	if !ids.IsValidULID(id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return "", false
	}
	return id, true
}

func (h *resellerPackageHandler) list(c *gin.Context) {
	r, ok := h.reseller(c)
	if !ok {
		return
	}
	own, err := h.cfg.Store.ListOwned(c.Request.Context(), r.ID)
	if err != nil {
		h.fail(c, err, false)
		return
	}
	out := make([]resellerOwnPackage, 0, len(own))
	for i := range own {
		out = append(out, ownPackageDTO(&own[i].Package, own[i].BaseName, own[i].Customers))
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "total": len(out), "page": 1, "page_size": resellerPackageLimit})
}

func (h *resellerPackageHandler) get(c *gin.Context) {
	r, ok := h.reseller(c)
	if !ok {
		return
	}
	id, ok := h.packageID(c)
	if !ok {
		return
	}
	h.respond(c, r, id, http.StatusOK)
}

func (h *resellerPackageHandler) respond(c *gin.Context, r *models.User, id string, status int) {
	p, err := h.cfg.Store.GetOwned(c.Request.Context(), r.ID, id)
	if err != nil {
		h.fail(c, err, false)
		return
	}
	c.JSON(status, ownPackageDTO(&p.Package, p.BaseName, p.Customers))
}

func (h *resellerPackageHandler) create(c *gin.Context) {
	r, ok := h.reseller(c)
	if !ok {
		return
	}
	var req resellerCreatePackageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	if !ids.IsValidULID(req.BasePackageID) {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "base_not_allowed"})
		return
	}
	baseName := ""
	p, err := h.cfg.Store.CreateResellerPackage(c.Request.Context(), r.ID, req.BasePackageID, func(base *models.HostingPackage, owner string) (*models.HostingPackage, error) {
		baseName = base.Name
		return packageops.Derive(base, owner, req.input())
	})
	if err != nil {
		h.fail(c, err, true)
		return
	}
	h.audit(c, r, p, "create", map[string]any{"base_package": baseName})
	c.JSON(http.StatusCreated, ownPackageDTO(p, baseName, 0))
}

func (h *resellerPackageHandler) update(c *gin.Context) {
	r, ok := h.reseller(c)
	if !ok {
		return
	}
	id, ok := h.packageID(c)
	if !ok {
		return
	}
	var req resellerUpdatePackageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	p, changed, err := h.cfg.Store.UpdateOwned(c.Request.Context(), r.ID, id, packageops.EditOwned(req.input()), packageops.ResellerUpdateColumns())
	if err != nil {
		h.fail(c, err, false)
		return
	}
	if len(changed) > 0 {
		h.audit(c, r, p, "update", map[string]any{"changed": changed})
		// Git deploy and Composer are read when used; only SSH access is
		// pushed to the accounts on the package.
		if slices.Contains(changed, "ssh_enabled") {
			fanOutSSHReconcileForPackage(h.cfg.Users, h.cfg.Reconciler, h.cfg.Log, p.ID)
		}
	}
	h.respond(c, r, id, http.StatusOK)
}

func (h *resellerPackageHandler) delete(c *gin.Context) {
	r, ok := h.reseller(c)
	if !ok {
		return
	}
	id, ok := h.packageID(c)
	if !ok {
		return
	}
	p, err := h.cfg.Store.DeleteOwned(c.Request.Context(), r.ID, id)
	if err != nil {
		h.fail(c, err, false)
		return
	}
	h.audit(c, r, p, "delete", nil)
	c.Status(http.StatusNoContent)
}

func (h *resellerPackageHandler) fail(c *gin.Context, err error, creating bool) {
	writeResellerPackageError(c, h.cfg.Log, err, creating)
}

// writeResellerPackageError is the one error mapping of the reseller package
// routes. No answer carries err's text: a repository message can name
// another reseller or its package. On create every way a base can be wrong
// (not an id, missing, another reseller's, not on the allowed list) gives the
// same base_not_allowed, so a reseller never learns whether an id exists or
// whose it is.
func writeResellerPackageError(c *gin.Context, log *slog.Logger, err error, creating bool) {
	var (
		inUse     *repository.PackageInUseError
		aboveBase packageops.ErrAboveBase
		notFinite packageops.ErrNotFinite
		unlimited packageops.ErrUnlimitedNotAllowed
	)
	field := func(name string) string {
		if j, ok := resellerPackageJSONField[name]; ok {
			return j
		}
		return name
	}
	switch {
	case errors.Is(err, repository.ErrResellerSuspended):
		c.JSON(http.StatusForbidden, gin.H{"error": "reseller_suspended"})
	case errors.Is(err, repository.ErrResellerNotEligible):
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
	case creating && (errors.Is(err, repository.ErrNotFound) || errors.Is(err, repository.ErrBaseNotAllowed) ||
		errors.Is(err, repository.ErrBaseNotAdminPackage) || errors.Is(err, packageops.ErrBaseNotAdminPackage)):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "base_not_allowed"})
	case errors.Is(err, repository.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
	case errors.Is(err, packageops.ErrInvalidPackageName):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_name"})
	case errors.As(err, &aboveBase):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "above_base", "field": field(aboveBase.Field)})
	case errors.As(err, &notFinite):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "not_finite", "field": field(notFinite.Field)})
	case errors.As(err, &unlimited):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "unlimited_not_allowed", "field": field(unlimited.Field)})
	// Before ErrConflict: PackageInUseError.Is(ErrConflict) is true.
	case errors.As(err, &inUse):
		c.JSON(http.StatusConflict, gin.H{"error": "package_in_use", "users": inUse.Users})
	case errors.Is(err, repository.ErrResellerPackageLimit):
		c.JSON(http.StatusConflict, gin.H{"error": "package_limit"})
	case errors.Is(err, repository.ErrConflict):
		c.JSON(http.StatusConflict, gin.H{"error": "name_taken"})
	case errors.Is(err, repository.ErrQuotaDisk):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "quota_disk"})
	case errors.Is(err, repository.ErrQuotaBandwidth):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "quota_bandwidth"})
	default:
		if log != nil {
			log.Error("reseller package request failed", "method", c.Request.Method, "path", c.FullPath(), "err", err)
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
	}
}

// audit records one event for a successful write. Meta holds names, never ids.
func (h *resellerPackageHandler) audit(c *gin.Context, reseller *models.User, p *models.HostingPackage, action string, extra map[string]any) {
	if h.cfg.AuditEvents == nil {
		return
	}
	actor := reseller.ID
	fields := map[string]any{"reseller_username": name(reseller), "package": p.Name}
	for k, v := range extra {
		fields[k] = v
	}
	meta, _ := json.Marshal(fields)
	ev := &models.AuditEvent{ID: ids.NewULID(), TS: time.Now().UTC(), ActorUserID: &actor, ActorKind: models.AuditActorReseller, SubjectUserID: &actor, Action: "reseller.package." + action, TargetType: "package", TargetID: p.ID, Result: models.AuditResultOK, Meta: meta}
	if ip := c.ClientIP(); ip != "" {
		ev.SourceIP = &ip
	}
	if id := ginctx.RequestID(c); id != "" {
		ev.RequestID = &id
	}
	_ = h.cfg.AuditEvents.Create(c.Request.Context(), ev)
}
