package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/emailaddr"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/authz"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

type ResellerCustomerHandlerConfig struct {
	Users  UserHandlerConfig
	Reads  repository.ResellerReadRepository
	Usage  *UserLimitsHandlerConfig
	Grants repository.ImpersonationGrantRepository
}

func RegisterResellerCustomerRoutes(g *gin.RouterGroup, cfg ResellerCustomerHandlerConfig) {
	if cfg.Users.Repo == nil || cfg.Users.Resellers == nil || cfg.Users.Packages == nil || cfg.Reads == nil {
		panic("api.RegisterResellerCustomerRoutes: required dependencies are nil")
	}
	if cfg.Users.BcryptCost == 0 {
		cfg.Users.BcryptCost = bcrypt.DefaultCost
	}
	h := &resellerCustomerHandler{cfg: cfg, users: &userHandler{cfg: cfg.Users}}
	// Admins acting as a reseller are refused in v1; their impersonated claims
	// do not carry IsReseller and this group always uses RequireReseller.
	r := g.Group("/reseller", middleware.RequireReseller())
	if cfg.Grants != nil {
		if cfg.Users.StrictRateLimit != nil {
			r.POST("/customers/:id/login-as", cfg.Users.StrictRateLimit, h.loginAs)
		} else {
			r.POST("/customers/:id/login-as", h.loginAs)
		}
		r.DELETE("/impersonation/:id", h.endImpersonation)
	}
	r.GET("/overview", h.overview)
	r.GET("/customers", h.list)
	if cfg.Users.StrictRateLimit != nil {
		r.POST("/customers", cfg.Users.StrictRateLimit, h.create)
	} else {
		r.POST("/customers", h.create)
	}
	r.GET("/customers/:id", h.detail)
	r.PATCH("/customers/:id", h.update)
	r.PUT("/customers/:id/package", h.packageUpdate)
	if cfg.Users.StrictRateLimit != nil {
		r.POST("/customers/:id/password/reset", cfg.Users.StrictRateLimit, h.passwordReset)
		r.POST("/customers/:id/2fa/reset", cfg.Users.StrictRateLimit, h.twoFactorReset)
	} else {
		r.POST("/customers/:id/password/reset", h.passwordReset)
		r.POST("/customers/:id/2fa/reset", h.twoFactorReset)
	}
	r.POST("/customers/:id/suspend", h.suspend)
	r.POST("/customers/:id/unsuspend", h.unsuspend)
	r.DELETE("/customers/:id", h.delete)
}

type resellerCustomerHandler struct {
	cfg   ResellerCustomerHandlerConfig
	users *userHandler
}

type resellerCustomerRow struct {
	ID                    string    `json:"id"`
	Username              *string   `json:"username"`
	Email                 string    `json:"email"`
	NameFirst             string    `json:"name_first"`
	NameLast              string    `json:"name_last"`
	PackageID             *string   `json:"package_id"`
	PackageName           string    `json:"package_name"`
	Suspended             bool      `json:"suspended"`
	SuspendedByReseller   bool      `json:"suspended_by_reseller"`
	SuspendedWithReseller bool      `json:"suspended_with_reseller"`
	CreatedAt             time.Time `json:"created_at"`
}

func customerRow(u *models.User, packageName string) resellerCustomerRow {
	return resellerCustomerRow{ID: u.ID, Username: u.Username, Email: u.Email, NameFirst: u.NameFirst, NameLast: u.NameLast, PackageID: u.PackageID, PackageName: packageName, Suspended: u.Suspended, SuspendedByReseller: u.SuspendedByReseller, SuspendedWithReseller: u.SuspendedWithReseller, CreatedAt: u.CreatedAt}
}

func (h *resellerCustomerHandler) reseller(c *gin.Context) (*models.User, bool) {
	return resolveReseller(c, h.cfg.Users.Repo)
}

// resolveReseller loads the calling reseller for every /reseller route. It
// answers 403 forbidden for a caller that is not an active reseller and 403
// reseller_suspended for a suspended one.
func resolveReseller(c *gin.Context, users repository.UserRepository) (*models.User, bool) {
	claims := ginctx.Claims(c)
	if claims == nil || !authz.CanManageCustomers(authz.FromClaims(claims)) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return nil, false
	}
	u, err := users.FindByID(c.Request.Context(), claims.UserID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		resellerInternal(c)
		return nil, false
	}
	if err != nil || u == nil || !u.IsReseller || u.IsAdmin {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return nil, false
	}
	if u.Suspended {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "reseller_suspended"})
		return nil, false
	}
	return u, true
}

func (h *resellerCustomerHandler) customer(c *gin.Context) (*models.User, *models.User, bool) {
	r, ok := h.reseller(c)
	if !ok {
		return nil, nil, false
	}
	id := c.Param("id")
	if !ids.IsValidULID(id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return nil, nil, false
	}
	owned, err := h.cfg.Users.Resellers.IsCustomerOf(c.Request.Context(), r.ID, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return nil, nil, false
	}
	if !owned {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return nil, nil, false
	}
	u, err := h.cfg.Users.Repo.FindByID(c.Request.Context(), id)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		resellerInternal(c)
		return nil, nil, false
	}
	if err != nil || u == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return nil, nil, false
	}
	return r, u, true
}

func (h *resellerCustomerHandler) overview(c *gin.Context) {
	r, ok := h.reseller(c)
	if !ok {
		return
	}
	q, err := h.cfg.Users.Resellers.GetQuota(c.Request.Context(), r.ID)
	if err != nil {
		resellerInternal(c)
		return
	}
	a, err := h.cfg.Reads.Allocated(c.Request.Context(), r.ID)
	if err != nil {
		resellerInternal(c)
		return
	}
	ids, err := h.cfg.Users.Resellers.AllowedPackages(c.Request.Context(), r.ID)
	if err != nil {
		resellerInternal(c)
		return
	}
	allowed := make([]resellerPackage, 0, len(ids))
	for _, id := range ids {
		p, e := h.cfg.Users.Packages.FindByID(c.Request.Context(), id)
		if e != nil {
			resellerInternal(c)
			return
		}
		allowed = append(allowed, allowedPackageDTO(p))
	}
	c.JSON(http.StatusOK, gin.H{"quota": resellerQuotaResponse{MaxAccounts: int64(q.MaxAccounts), MaxDiskMB: q.MaxDiskMB, MaxBandwidthMB: q.MaxBandwidthMB}, "allocated": a, "allowed_packages": allowed})
}

func (h *resellerCustomerHandler) list(c *gin.Context) {
	r, ok := h.reseller(c)
	if !ok {
		return
	}
	page, size := 1, 20
	var err error
	if c.Query("page") != "" {
		page, err = strconv.Atoi(c.Query("page"))
		if err != nil || page < 1 {
			c.JSON(400, gin.H{"error": "invalid_page"})
			return
		}
	}
	if c.Query("page_size") != "" {
		size, err = strconv.Atoi(c.Query("page_size"))
		if err != nil || size < 1 || size > 200 {
			c.JSON(400, gin.H{"error": "invalid_page_size"})
			return
		}
	}
	rows, total, err := h.cfg.Reads.ListCustomersPage(c.Request.Context(), r.ID, c.Query("search"), (page-1)*size, size)
	if err != nil {
		resellerInternal(c)
		return
	}
	out := make([]resellerCustomerRow, 0, len(rows))
	for i := range rows {
		name := ""
		if rows[i].PackageID != nil {
			if p, e := h.cfg.Users.Packages.FindByID(c.Request.Context(), *rows[i].PackageID); e == nil {
				name = p.Name
			}
		}
		out = append(out, customerRow(&rows[i], name))
	}
	c.JSON(200, gin.H{"data": out, "total": total, "page": page, "page_size": size})
}

type resellerCreateCustomerRequest struct {
	Email     string  `json:"email"`
	Username  *string `json:"username"`
	Password  string  `json:"password"`
	NameFirst string  `json:"name_first"`
	NameLast  string  `json:"name_last"`
	PackageID string  `json:"package_id"`
}

func (h *resellerCustomerHandler) create(c *gin.Context) {
	r, ok := h.reseller(c)
	if !ok {
		return
	}
	var req resellerCreateCustomerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid_request"})
		return
	}
	if utf8.RuneCountInString(req.Password) < 10 {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_password"})
		return
	}
	if utf8.RuneCountInString(req.NameFirst) > 100 || utf8.RuneCountInString(req.NameLast) > 100 {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_name"})
		return
	}
	if req.Email == "" || !ids.IsValidULID(req.PackageID) {
		c.JSON(422, gin.H{"error": "invalid_customer"})
		return
	}
	if _, err := mail.ParseAddress(req.Email); err != nil || !emailaddr.FullyQualified(req.Email) {
		c.JSON(422, gin.H{"error": "invalid_email"})
		return
	}
	// The email column is not unique; a reseller may not create an account
	// under an address another account already holds.
	if holders, ferr := h.cfg.Users.Repo.FindAllByEmail(c.Request.Context(), req.Email, 1); ferr != nil {
		resellerInternal(c)
		return
	} else if len(holders) > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "email_taken"})
		return
	}
	result, err := userops.Create(c.Request.Context(), h.users.userOpsDeps(), userops.CreateInput{Email: req.Email, Username: req.Username, Password: req.Password, NameFirst: req.NameFirst, NameLast: req.NameLast, PackageID: &req.PackageID, ResellerID: r.ID})
	if err != nil {
		writeResellerUserError(c, err)
		return
	}
	pkgName := ""
	if p, e := h.cfg.Users.Packages.FindByID(c.Request.Context(), req.PackageID); e == nil {
		pkgName = p.Name
	}
	h.audit(c, r, result.User, "create")
	c.JSON(http.StatusCreated, customerRow(result.User, pkgName))
}

type resellerUpdateCustomerRequest struct {
	NameFirst *string `json:"name_first"`
	NameLast  *string `json:"name_last"`
}

func (h *resellerCustomerHandler) update(c *gin.Context) {
	r, u, ok := h.customer(c)
	if !ok || refuseAdminSuspended(c, u) {
		return
	}
	var req resellerUpdateCustomerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid_request"})
		return
	}
	if req.NameFirst != nil && utf8.RuneCountInString(*req.NameFirst) > 100 || req.NameLast != nil && utf8.RuneCountInString(*req.NameLast) > 100 {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_name"})
		return
	}
	if req.NameFirst != nil {
		u.NameFirst = *req.NameFirst
	}
	if req.NameLast != nil {
		u.NameLast = *req.NameLast
	}
	if err := h.cfg.Users.Repo.Update(c.Request.Context(), u); err != nil {
		resellerInternal(c)
		return
	}
	h.audit(c, r, u, "update")
	h.respondCustomer(c, u)
}

type resellerPackageRequest struct {
	PackageID string `json:"package_id"`
}

func (h *resellerCustomerHandler) packageUpdate(c *gin.Context) {
	r, u, ok := h.customer(c)
	if !ok || refuseAdminSuspended(c, u) {
		return
	}
	var req resellerPackageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid_request"})
		return
	}
	if !ids.IsValidULID(req.PackageID) {
		c.JSON(422, gin.H{"error": "invalid_package_id"})
		return
	}
	if err := userops.SetPackage(c.Request.Context(), h.users.userOpsDeps(), u, &req.PackageID, h.cfg.Users.Reconciler); err != nil {
		writeResellerUserError(c, err)
		return
	}
	h.audit(c, r, u, "package")
	h.respondCustomer(c, u)
}

// refuseAdminSuspended answers 409 and returns true when the server
// administrator suspended the customer: a reseller cannot change, reset or
// re-plan such an account.
func refuseAdminSuspended(c *gin.Context, u *models.User) bool {
	if u.Suspended && !u.SuspendedByReseller {
		c.JSON(409, gin.H{"error": "suspended_by_admin", "detail": "This account was suspended by the server administrator."})
		return true
	}
	return false
}

func (h *resellerCustomerHandler) passwordReset(c *gin.Context) {
	r, u, ok := h.customer(c)
	if !ok || refuseAdminSuspended(c, u) {
		return
	}
	h.users.resetPassword(c)
	if c.Writer.Status() < 400 {
		h.audit(c, r, u, "password_reset")
	}
}
func (h *resellerCustomerHandler) twoFactorReset(c *gin.Context) {
	r, u, ok := h.customer(c)
	if !ok || refuseAdminSuspended(c, u) {
		return
	}
	h.users.reset2FA(c)
	if c.Writer.Status() < 400 {
		h.audit(c, r, u, "2fa_reset")
	}
}

type resellerSuspendRequest struct {
	Reason string `json:"reason"`
}

func (h *resellerCustomerHandler) suspend(c *gin.Context) {
	r, u, ok := h.customer(c)
	if !ok {
		return
	}
	var req resellerSuspendRequest
	if c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": "invalid_request"})
			return
		}
	}
	if utf8.RuneCountInString(req.Reason) > 255 {
		c.JSON(422, gin.H{"error": "invalid_reason"})
		return
	}
	wasSuspended := u.Suspended
	res, err := userops.Suspend(c.Request.Context(), h.users.suspendDeps(), u, req.Reason)
	if err != nil {
		resellerInternal(c)
		return
	}
	if !wasSuspended && !res.AlreadySuspended {
		if err := h.cfg.Users.Resellers.SetCustomerSuspendedByReseller(c.Request.Context(), u.ID, true); err != nil {
			resellerInternal(c)
			return
		}
		u.SuspendedByReseller = true
	}
	h.audit(c, r, u, "suspend")
	c.JSON(200, gin.H{"ok": true, "already_suspended": res.AlreadySuspended})
}
func (h *resellerCustomerHandler) unsuspend(c *gin.Context) {
	r, u, ok := h.customer(c)
	if !ok {
		return
	}
	if !u.SuspendedByReseller {
		c.JSON(409, gin.H{"error": "suspended_by_admin", "detail": "This account was suspended by the server administrator."})
		return
	}
	if _, err := userops.Unsuspend(c.Request.Context(), h.users.suspendDeps(), u); err != nil {
		resellerInternal(c)
		return
	}
	h.audit(c, r, u, "unsuspend")
	c.JSON(200, gin.H{"ok": true})
}
func (h *resellerCustomerHandler) delete(c *gin.Context) {
	r, ok := h.reseller(c)
	if !ok {
		return
	}
	if !requireRecentAuth(c, h.cfg.Users.KratosClient, stepUpWindow) {
		return
	}
	_, u, ok := h.customer(c)
	if !ok {
		return
	}
	if u.Suspended && !u.SuspendedByReseller {
		c.JSON(409, gin.H{"error": "suspended_by_admin", "detail": "This account was suspended by the server administrator."})
		return
	}
	h.users.delete(c)
	if c.Writer.Status() < 400 {
		h.audit(c, r, u, "delete")
	}
}

func (h *resellerCustomerHandler) detail(c *gin.Context) {
	_, u, ok := h.customer(c)
	if !ok {
		return
	}
	name := ""
	if u.PackageID != nil {
		if p, e := h.cfg.Users.Packages.FindByID(c.Request.Context(), *u.PackageID); e == nil {
			name = p.Name
		}
	}
	row := customerRow(u, name)
	if h.cfg.Usage == nil {
		c.JSON(200, row)
		return
	}
	usage, status, code, detail := (&userLimitsHandler{cfg: *h.cfg.Usage}).usageForUser(c.Request.Context(), u.ID)
	if status == http.StatusConflict && code == "no_linux_account" {
		c.JSON(200, row)
		return
	}
	if status != http.StatusOK {
		body := gin.H{"error": code}
		if detail != "" {
			body["detail"] = detail
		}
		c.JSON(status, body)
		return
	}
	rowJSON, _ := json.Marshal(row)
	var result map[string]json.RawMessage
	_ = json.Unmarshal(rowJSON, &result)
	usageJSON, _ := json.Marshal(usage)
	result["usage"] = usageJSON
	c.JSON(200, result)
}
func (h *resellerCustomerHandler) respondCustomer(c *gin.Context, u *models.User) {
	name := ""
	if u.PackageID != nil {
		if p, e := h.cfg.Users.Packages.FindByID(c.Request.Context(), *u.PackageID); e == nil {
			name = p.Name
		}
	}
	c.JSON(200, customerRow(u, name))
}

func (h *resellerCustomerHandler) loginAs(c *gin.Context) {
	reseller, target, ok := h.customer(c)
	if !ok {
		return
	}
	if target.IsAdmin || target.IsReseller {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
		return
	}
	if target.Suspended {
		c.JSON(http.StatusConflict, gin.H{"error": "customer_suspended", "message": "Unsuspend the account first."})
		return
	}
	grant := &models.ImpersonationGrant{
		ID: ids.NewULID(), AdminUserID: reseller.ID, TargetUserID: target.ID,
		ExpiresAt: time.Now().UTC().Add(impersonationGrantTTL),
	}
	if err := h.cfg.Grants.Create(c.Request.Context(), grant); err != nil {
		resellerInternal(c)
		return
	}
	h.audit(c, reseller, target, "login_as")
	c.JSON(http.StatusCreated, toGrantResponse(grant, target.Email, derefStr(target.Username)))
}

func (h *resellerCustomerHandler) endImpersonation(c *gin.Context) {
	id := c.Param("id")
	if !ids.IsValidULID(id) {
		c.Status(http.StatusNoContent)
		return
	}
	reseller, ok := h.reseller(c)
	if !ok {
		return
	}
	grant, err := h.cfg.Grants.FindActive(c.Request.Context(), id, time.Now().UTC())
	if errors.Is(err, repository.ErrNotFound) {
		c.Status(http.StatusNoContent)
		return
	}
	if err != nil {
		resellerInternal(c)
		return
	}
	if grant == nil || grant.AdminUserID != reseller.ID {
		c.Status(http.StatusNoContent)
		return
	}
	target := &models.User{ID: grant.TargetUserID}
	if found, findErr := h.cfg.Users.Repo.FindByID(c.Request.Context(), grant.TargetUserID); findErr == nil && found != nil {
		target = found
	}
	if err := h.cfg.Grants.End(c.Request.Context(), id, time.Now().UTC()); err != nil {
		resellerInternal(c)
		return
	}
	h.audit(c, reseller, target, "login_as_end")
	c.Status(http.StatusNoContent)
}

func (h *resellerCustomerHandler) audit(c *gin.Context, reseller, customer *models.User, action string) {
	if h.cfg.Users.AuditEvents == nil {
		return
	}
	actor := reseller.ID
	subject := customer.ID
	actorName := name(reseller)
	customerName := name(customer)
	meta, _ := json.Marshal(map[string]string{"reseller_username": actorName, "customer_username": customerName})
	ev := &models.AuditEvent{ID: ids.NewULID(), TS: time.Now().UTC(), ActorUserID: &actor, ActorKind: models.AuditActorReseller, SubjectUserID: &subject, Action: "reseller.customer." + action, TargetType: "user", TargetID: customer.ID, Result: models.AuditResultOK, Meta: meta}
	if ip := c.ClientIP(); ip != "" {
		ev.SourceIP = &ip
	}
	if id := ginctx.RequestID(c); id != "" {
		ev.RequestID = &id
	}
	_ = h.cfg.Users.AuditEvents.Create(c.Request.Context(), ev)
}

func resellerInternal(c *gin.Context) {
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
}
func writeResellerUserError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, userops.ErrIdentityExists):
		c.JSON(http.StatusConflict, gin.H{"error": "email_in_use"})
	case errors.Is(err, userops.ErrEmailTaken):
		c.JSON(http.StatusConflict, gin.H{"error": "email_taken"})
	case errors.Is(err, userops.ErrUsernameTaken):
		c.JSON(http.StatusConflict, gin.H{"error": "username_taken"})
	case errors.Is(err, userops.ErrOSAccountExists):
		c.JSON(http.StatusConflict, gin.H{"error": "os_account_exists", "detail": strings.TrimPrefix(err.Error(), userops.ErrOSAccountExists.Error()+": ")})
	case errors.Is(err, repository.ErrResellerSuspended):
		c.JSON(http.StatusForbidden, gin.H{"error": "reseller_suspended"})
	case errors.Is(err, userops.ErrInvalidPackage):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_package_id"})
	case errors.Is(err, userops.ErrPackageOwnerMismatch):
		// Another reseller's package. No detail: the message names that
		// reseller and its package, which this reseller must not learn.
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "package_not_allowed"})
	case errors.Is(err, userops.ErrInvalidUsername):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_username"})
	case userops.IsPasswordRejected(err):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_password"})
	default:
		// Reuse the L2c reseller sentinel mapper for package allowlists,
		// quota resources, unlimited packages, and customer-role failures.
		(&adminResellerHandler{}).fail(c, err)
	}
}
