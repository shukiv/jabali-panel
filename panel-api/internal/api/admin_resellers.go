package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

type AdminResellerHandlerConfig struct {
	Users        repository.UserRepository
	Resellers    repository.ResellerRepository
	Reads        repository.ResellerReadRepository
	Packages     repository.PackageRepository
	AuditEvents  repository.AuditEventRepository
	KratosClient *kratosclient.Client
	// ResellerPackages is optional: the reseller's own packages, read-only,
	// in GET /admin/users/:id/reseller. Nil gives an empty list.
	ResellerPackages repository.ResellerPackageStore
	// Notify delivers the owner-change notice to a customer. Optional.
	Notify userops.OwnerChangeNotifier
}

func RegisterAdminResellerRoutes(g *gin.RouterGroup, cfg AdminResellerHandlerConfig) {
	if cfg.Users == nil || cfg.Resellers == nil || cfg.Reads == nil || cfg.Packages == nil {
		panic("api.RegisterAdminResellerRoutes: required repository is nil")
	}
	h := &adminResellerHandler{cfg: cfg}
	admin := g.Group("/admin", middleware.RequireAdmin())
	admin.GET("/users/:id/reseller", h.get)
	admin.POST("/users/:id/reseller", h.make)
	admin.DELETE("/users/:id/reseller", h.unmake)
	admin.PUT("/users/:id/reseller/quota", h.quota)
	admin.PUT("/users/:id/reseller/packages", h.packages)
	admin.POST("/users/:id/reseller/customers", h.attach)
	admin.DELETE("/users/:id/reseller/customers/:customer_id", h.detach)
}

type adminResellerHandler struct{ cfg AdminResellerHandlerConfig }
type resellerQuotaBody struct {
	MaxAccounts    int64 `json:"max_accounts"`
	MaxDiskMB      int64 `json:"max_disk_mb"`
	MaxBandwidthMB int64 `json:"max_bandwidth_mb"`
}
type resellerPackagesBody struct {
	PackageIDs []string `json:"package_ids"`
}
type resellerAttachBody struct {
	UserID string `json:"user_id"`
}
type resellerState struct {
	IsReseller      bool                      `json:"is_reseller"`
	Parent          *resellerParent           `json:"parent"`
	Quota           resellerQuotaResponse     `json:"quota"`
	Allocated       models.ResellerAllocation `json:"allocated"`
	AllowedPackages []resellerPackage         `json:"allowed_packages"`
	OwnPackages     []resellerOwnPackage      `json:"own_packages"`
	Customers       []models.ResellerCustomer `json:"customers"`
}
type resellerQuotaResponse struct {
	MaxAccounts    int64  `json:"max_accounts"`
	MaxDiskMB      uint64 `json:"max_disk_mb"`
	MaxBandwidthMB uint64 `json:"max_bandwidth_mb"`
}
type resellerParent struct {
	ID       string  `json:"id"`
	Username *string `json:"username"`
}

// resellerPackage is an admin package on a reseller's allowed list, with the
// fields a reseller package may lower: its own package form reads its
// ceilings from here.
type resellerPackage struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	DiskQuotaMB          uint32 `json:"disk_quota_mb"`
	BandwidthQuotaMB     uint32 `json:"bandwidth_quota_mb"`
	MaxDomains           uint32 `json:"max_domains"`
	MaxEmailAccounts     uint32 `json:"max_email_accounts"`
	MaxDatabases         uint32 `json:"max_databases"`
	MaxDatabaseUsers     uint32 `json:"max_database_users"`
	MaxFTPAccounts       uint32 `json:"max_ftp_accounts"`
	MaxBackgroundWorkers uint32 `json:"max_background_workers"`
	SSHEnabled           bool   `json:"ssh_enabled"`
	GitDeployEnabled     bool   `json:"git_deploy_enabled"`
	ComposerEnabled      bool   `json:"composer_enabled"`
}

func allowedPackageDTO(p *models.HostingPackage) resellerPackage {
	return resellerPackage{
		ID: p.ID, Name: p.Name, DiskQuotaMB: p.DiskQuotaMB, BandwidthQuotaMB: p.BandwidthQuotaMB,
		MaxDomains: p.MaxDomains, MaxEmailAccounts: p.MaxEmailAccounts, MaxDatabases: p.MaxDatabases,
		MaxDatabaseUsers: p.MaxDatabaseUsers, MaxFTPAccounts: p.MaxFTPAccounts, MaxBackgroundWorkers: p.MaxBackgroundWorkers,
		SSHEnabled: p.SSHEnabled, GitDeployEnabled: p.GitDeployEnabled, ComposerEnabled: p.ComposerEnabled,
	}
}

var resellerULID = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)

func validResellerID(id string) bool { return resellerULID.MatchString(id) }
func (h *adminResellerHandler) allowed(c *gin.Context) bool {
	claims := ginctx.Claims(c)
	if claims == nil || !authz.CanManageServer(authz.FromClaims(claims)) {
		c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return false
	}
	return true
}
func (h *adminResellerHandler) target(c *gin.Context) (*models.User, bool) {
	if !h.allowed(c) {
		return nil, false
	}
	id := c.Param("id")
	if !validResellerID(id) {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_user_id"})
		return nil, false
	}
	u, err := h.cfg.Users.FindByID(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "user_not_found"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		}
		return nil, false
	}
	return u, true
}
func (h *adminResellerHandler) state(ctx context.Context, u *models.User) (resellerState, error) {
	s := resellerState{IsReseller: u.IsReseller, Parent: nil, AllowedPackages: []resellerPackage{}, OwnPackages: []resellerOwnPackage{}, Customers: []models.ResellerCustomer{}}
	if u.ParentUserID != nil {
		p, err := h.cfg.Users.FindByID(ctx, *u.ParentUserID)
		if err != nil {
			return s, err
		}
		s.Parent = &resellerParent{ID: p.ID, Username: p.Username}
	}
	if !u.IsReseller {
		return s, nil
	}
	q, err := h.cfg.Resellers.GetQuota(ctx, u.ID)
	if err != nil {
		return s, err
	}
	s.Quota = resellerQuotaResponse{MaxAccounts: int64(q.MaxAccounts), MaxDiskMB: q.MaxDiskMB, MaxBandwidthMB: q.MaxBandwidthMB}
	s.Allocated, err = h.cfg.Reads.Allocated(ctx, u.ID)
	if err != nil {
		return s, err
	}
	ids, err := h.cfg.Resellers.AllowedPackages(ctx, u.ID)
	if err != nil {
		return s, err
	}
	for _, id := range ids {
		p, e := h.cfg.Packages.FindByID(ctx, id)
		if e != nil {
			return s, e
		}
		s.AllowedPackages = append(s.AllowedPackages, allowedPackageDTO(p))
	}
	if h.cfg.ResellerPackages != nil {
		own, err := h.cfg.ResellerPackages.ListOwned(ctx, u.ID)
		if err != nil {
			return s, err
		}
		for i := range own {
			s.OwnPackages = append(s.OwnPackages, ownPackageDTO(&own[i].Package, own[i].BaseName, own[i].Customers))
		}
	}
	s.Customers, err = h.cfg.Reads.ListCustomers(ctx, u.ID)
	return s, err
}
func (h *adminResellerHandler) get(c *gin.Context) {
	u, ok := h.target(c)
	if !ok {
		return
	}
	s, e := h.state(c.Request.Context(), u)
	if e != nil {
		c.JSON(500, gin.H{"error": "internal"})
		return
	}
	c.JSON(200, s)
}
func (h *adminResellerHandler) make(c *gin.Context) {
	if !requireRecentAuth(c, h.cfg.KratosClient, stepUpWindow) {
		return
	}
	u, ok := h.target(c)
	if !ok {
		return
	}
	err := userops.MakeReseller(c.Request.Context(), userops.Deps{Resellers: h.cfg.Resellers}, u)
	if err != nil {
		h.failForUser(c, err, u)
		h.audit(c, u, "make", models.AuditResultError, "Make reseller for "+name(u))
		return
	}
	h.audit(c, u, "make", models.AuditResultOK, "Make reseller for "+name(u))
	h.get(c)
}
func (h *adminResellerHandler) unmake(c *gin.Context) {
	u, ok := h.target(c)
	if !ok {
		return
	}
	err := userops.UnmakeReseller(c.Request.Context(), userops.Deps{Resellers: h.cfg.Resellers}, u)
	if err != nil {
		h.failForUser(c, err, u)
		h.audit(c, u, "unmake", models.AuditResultError, "Remove reseller role for "+name(u))
		return
	}
	h.audit(c, u, "unmake", models.AuditResultOK, "Remove reseller role for "+name(u))
	h.get(c)
}
func (h *adminResellerHandler) quota(c *gin.Context) {
	u, ok := h.target(c)
	if !ok {
		return
	}
	var b resellerQuotaBody
	if c.ShouldBindJSON(&b) != nil {
		c.JSON(400, gin.H{"error": "invalid_body"})
		return
	}
	if b.MaxAccounts < 0 || b.MaxAccounts > 10000000 || b.MaxDiskMB < 0 || b.MaxDiskMB > 1000000000 || b.MaxBandwidthMB < 0 || b.MaxBandwidthMB > 1000000000 {
		c.JSON(422, gin.H{"error": "invalid_quota"})
		return
	}
	q := models.ResellerQuota{ResellerID: u.ID, MaxAccounts: uint32(b.MaxAccounts), MaxDiskMB: uint64(b.MaxDiskMB), MaxBandwidthMB: uint64(b.MaxBandwidthMB)}
	err := userops.SetResellerQuota(c.Request.Context(), userops.Deps{Resellers: h.cfg.Resellers}, u, q)
	if err != nil {
		h.failForUser(c, err, u)
		h.audit(c, u, "quota", models.AuditResultError, "Set reseller quota for "+name(u))
		return
	}
	h.audit(c, u, "quota", models.AuditResultOK, "Set reseller quota for "+name(u)+": accounts="+resellerInt(b.MaxAccounts)+", disk_mb="+resellerInt(b.MaxDiskMB)+", bandwidth_mb="+resellerInt(b.MaxBandwidthMB))
	h.get(c)
}
func (h *adminResellerHandler) packages(c *gin.Context) {
	u, ok := h.target(c)
	if !ok {
		return
	}
	var b resellerPackagesBody
	if c.ShouldBindJSON(&b) != nil {
		c.JSON(400, gin.H{"error": "invalid_body"})
		return
	}
	if len(b.PackageIDs) > 100 {
		c.JSON(422, gin.H{"error": "invalid_package_ids"})
		return
	}
	seen := map[string]bool{}
	names := ""
	for _, id := range b.PackageIDs {
		if !validResellerID(id) || seen[id] {
			c.JSON(422, gin.H{"error": "invalid_package_ids"})
			return
		}
		seen[id] = true
		p, e := h.cfg.Packages.FindByID(c.Request.Context(), id)
		if e != nil {
			h.failForUser(c, e, u)
			return
		}
		if names != "" {
			names += ", "
		}
		names += p.Name
	}
	err := userops.SetResellerPackages(c.Request.Context(), userops.Deps{Resellers: h.cfg.Resellers, Packages: h.cfg.Packages}, u, b.PackageIDs)
	if err != nil {
		h.failForUser(c, err, u)
		h.audit(c, u, "packages", models.AuditResultError, "Set allowed packages for "+name(u)+": "+names)
		return
	}
	h.audit(c, u, "packages", models.AuditResultOK, "Set allowed packages for "+name(u)+": "+names)
	h.get(c)
}
func (h *adminResellerHandler) attach(c *gin.Context) {
	if !requireRecentAuth(c, h.cfg.KratosClient, stepUpWindow) {
		return
	}
	u, ok := h.target(c)
	if !ok {
		return
	}
	var b resellerAttachBody
	if c.ShouldBindJSON(&b) != nil {
		c.JSON(400, gin.H{"error": "invalid_body"})
		return
	}
	if !validResellerID(b.UserID) {
		c.JSON(422, gin.H{"error": "invalid_user_id"})
		return
	}
	customer, e := h.cfg.Users.FindByID(c.Request.Context(), b.UserID)
	if e != nil {
		if errors.Is(e, repository.ErrNotFound) {
			c.JSON(404, gin.H{"error": "user_not_found"})
		} else {
			c.JSON(500, gin.H{"error": "internal"})
		}
		return
	}
	e = userops.AttachCustomer(c.Request.Context(), userops.Deps{Resellers: h.cfg.Resellers, Notify: h.cfg.Notify, Log: slog.Default()}, u, customer)
	if e != nil {
		h.failForUser(c, e, u)
		h.audit(c, u, "attach", models.AuditResultError, "Attach "+name(customer)+" to "+name(u))
		return
	}
	h.audit(c, u, "attach", models.AuditResultOK, "Attach "+name(customer)+" to "+name(u))
	h.get(c)
}
func (h *adminResellerHandler) detach(c *gin.Context) {
	u, ok := h.target(c)
	if !ok {
		return
	}
	id := c.Param("customer_id")
	if !validResellerID(id) {
		c.JSON(422, gin.H{"error": "invalid_user_id"})
		return
	}
	customer, e := h.cfg.Users.FindByID(c.Request.Context(), id)
	if e != nil {
		if errors.Is(e, repository.ErrNotFound) {
			c.JSON(404, gin.H{"error": "user_not_found"})
		} else {
			c.JSON(500, gin.H{"error": "internal"})
		}
		return
	}
	if customer.ParentUserID == nil || *customer.ParentUserID != u.ID {
		c.JSON(404, gin.H{"error": "customer_not_found"})
		return
	}
	e = userops.DetachCustomer(c.Request.Context(), userops.Deps{Resellers: h.cfg.Resellers, Packages: h.cfg.Packages, Notify: h.cfg.Notify, Log: slog.Default()}, customer)
	if e != nil {
		h.failForUser(c, e, u)
		h.audit(c, u, "detach", models.AuditResultError, "Detach "+name(customer)+" from "+name(u))
		return
	}
	h.audit(c, u, "detach", models.AuditResultOK, "Detach "+name(customer)+" from "+name(u))
	h.get(c)
}

func (h *adminResellerHandler) fail(c *gin.Context, err error) {
	code, status := "internal", http.StatusInternalServerError
	switch {
	case errors.Is(err, userops.ErrResellerIsAdmin):
		code, status = "reseller_is_admin", 422
	case errors.Is(err, userops.ErrResellerIsCustomer):
		code, status = "reseller_is_customer", 422
	case errors.Is(err, userops.ErrResellerNoUsername):
		code, status = "reseller_no_username", 422
	case errors.Is(err, userops.ErrNotReseller):
		code, status = "not_reseller", 422
	case errors.Is(err, userops.ErrResellerHasCustomers):
		code, status = "reseller_has_customers", 409
	case errors.Is(err, userops.ErrResellerPackageUnlimited):
		code, status = "reseller_package_unlimited", 422
	case errors.Is(err, userops.ErrPackageNotAllowed):
		code, status = "package_not_allowed", 422
	case errors.Is(err, userops.ErrCustomerNeedsPackage):
		code, status = "customer_needs_package", 422
	case errors.Is(err, userops.ErrResellerQuotaExceeded):
		code, status = "reseller_quota_exceeded", 422
	case errors.Is(err, repository.ErrCustomerAdmin):
		code, status = "customer_is_admin", 422
	case errors.Is(err, repository.ErrCustomerReseller):
		code, status = "customer_is_reseller", 422
	case errors.Is(err, repository.ErrCustomerSelf):
		code, status = "customer_is_self", 422
	case errors.Is(err, repository.ErrCustomerOtherParent):
		code, status = "customer_has_other_reseller", 422
	case errors.Is(err, repository.ErrResellerNotEligible):
		code, status = "not_reseller", 422
	case errors.Is(err, userops.ErrResellerOwnedPackage):
		code, status = "reseller_owned_package", 422
	case errors.Is(err, userops.ErrCustomerOnResellerPackage):
		code, status = "customer_on_reseller_package", 409
	case errors.Is(err, userops.ErrResellerPackageInUse):
		code, status = "package_in_use", 409
	case errors.Is(err, userops.ErrPackageOwnerMismatch):
		code, status = "package_owner_mismatch", 409
	case errors.As(err, new(*repository.ErrBaseHasDerived)):
		code, status = "base_has_derived_packages", 409
	case errors.Is(err, repository.ErrNotFound):
		code, status = "not_found", 404
	}
	body := gin.H{"error": code}
	if status != 500 {
		body["detail"] = err.Error()
	}
	c.JSON(status, body)
}
func (h *adminResellerHandler) failForUser(c *gin.Context, err error, u *models.User) {
	h.fail(c, fmt.Errorf("%s: %w", name(u), err))
}
func (h *adminResellerHandler) audit(c *gin.Context, u *models.User, verb, result, message string) {
	if h.cfg.AuditEvents == nil {
		return
	}
	subject := u.ID
	meta, _ := json.Marshal(map[string]string{"message": message})
	ev := &models.AuditEvent{ID: ids.NewULID(), TS: time.Now().UTC(), ActorKind: models.AuditActorAdmin, SubjectUserID: &subject, Action: "admin.reseller." + verb, TargetType: "user", TargetID: u.ID, Result: result, Meta: meta}
	if cl := ginctx.Claims(c); cl != nil && cl.UserID != "" {
		actor := cl.UserID
		ev.ActorUserID = &actor
	}
	if ip := c.ClientIP(); ip != "" {
		ev.SourceIP = &ip
	}
	if rid := ginctx.RequestID(c); rid != "" {
		ev.RequestID = &rid
	}
	_ = h.cfg.AuditEvents.Create(c.Request.Context(), ev)
}
func name(u *models.User) string {
	if u != nil && u.Username != nil {
		return *u.Username
	}
	return "account without username"
}
func resellerInt(n int64) string { return strconv.FormatInt(n, 10) }
