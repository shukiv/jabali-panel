package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// DomainPHPLimitsHandlerConfig wires the admin per-domain PHP resource limits
// (GH #2680). Admin-only, so it is kept apart from the tenant PHP settings.
type DomainPHPLimitsHandlerConfig struct {
	Domains             repository.DomainRepository
	PHPPools            repository.PHPPoolRepository
	PHPPoolIniOverrides repository.PHPPoolIniOverrideRepository
	// LimitOverrides resolves the effective CPU quota of a dedicated PHP master (GH #2680).
	LimitOverrides repository.UserLimitOverrideRepository
	Users          repository.UserRepository
	Agent          agent.AgentInterface
	Packages       repository.PackageRepository
}

// RegisterDomainPHPLimitsRoutes adds PUT /admin/domains/:id/php-limits. The
// body is {"max_children": <int|null>}: a positive integer sets this domain's
// site cap, null clears it back to the package value and then the default.
// Resource-type neutral on purpose: the next per-domain PHP limit goes here too.
func RegisterDomainPHPLimitsRoutes(rg *gin.RouterGroup, cfg DomainPHPLimitsHandlerConfig) {
	if cfg.Domains == nil {
		panic("api.RegisterDomainPHPLimitsRoutes: cfg.Domains is nil")
	}
	h := &domainPHPLimitsHandler{cfg: cfg}
	admin := rg.Group("/admin/domains/:id/php-limits", middleware.RequireAdmin())
	admin.PUT("", h.put)
}

type domainPHPLimitsHandler struct{ cfg DomainPHPLimitsHandlerConfig }

type domainPHPLimitsRequest struct {
	// MaxChildren is raw so a missing key (400) and an explicit null (clear)
	// stay apart.
	MaxChildren json.RawMessage `json:"max_children"`
}

func (h *domainPHPLimitsHandler) put(c *gin.Context) {
	var req domainPHPLimitsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_body"})
		return
	}
	if len(req.MaxChildren) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "max_children_required"})
		return
	}

	var maxChildren *uint32
	if string(req.MaxChildren) != "null" {
		var v uint32
		if err := json.Unmarshal(req.MaxChildren, &v); err != nil || v < 1 || v > phppoolops.AdminMaxChildrenCap {
			c.JSON(http.StatusBadRequest, gin.H{"error": "max_children_out_of_range", "detail": "max_children must be 1 to the admin pm_max_children cap, or null"})
			return
		}
		maxChildren = &v
	}

	ctx := c.Request.Context()
	dom, err := h.cfg.Domains.FindByID(ctx, c.Param("id"))
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if err := h.cfg.Domains.SetPHPMaxChildren(ctx, dom.ID, maxChildren); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.Set("audit_target", "domain_php_limits:"+dom.Name)
	slog.InfoContext(ctx, "domain_php_limits.updated", "domain_id", dom.ID, "max_children_set", maxChildren != nil)

	// The site section lives in the bound pool's file, so re-apply that pool.
	h.reapply(dom)

	dom.PHPMaxChildren = maxChildren
	c.JSON(http.StatusOK, gin.H{"php_max_children": dom.PHPMaxChildren})
}

// reapply re-renders the pool the domain is bound to (or its owner's default,
// as domainPool does) in the background, so the new cap reaches the pool file.
// A failed apply leaves the pool to the reconcile sweep.
func (h *domainPHPLimitsHandler) reapply(dom *models.Domain) {
	if h.cfg.PHPPools == nil || h.cfg.Agent == nil || h.cfg.Users == nil || h.cfg.PHPPoolIniOverrides == nil {
		return
	}
	deps := phppoolops.ReconcileDeps{
		Agent:          h.cfg.Agent,
		Users:          h.cfg.Users,
		Overrides:      h.cfg.PHPPoolIniOverrides,
		LimitOverrides: h.cfg.LimitOverrides,
		Pools:          h.cfg.PHPPools,
		Packages:       h.cfg.Packages,
		Domains:        h.cfg.Domains,
	}
	domainID, userID, boundPoolID := dom.ID, dom.UserID, dom.PHPPoolID
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		var pool *models.PHPPool
		var err error
		if boundPoolID != nil && *boundPoolID != "" {
			pool, err = h.cfg.PHPPools.FindByID(ctx, *boundPoolID)
		} else {
			pool, err = h.cfg.PHPPools.FindByUserID(ctx, userID)
		}
		if err != nil || pool == nil {
			slog.WarnContext(ctx, "domain_php_limits: no pool to re-apply", "domain_id", domainID, "error", err)
			return
		}
		if err := phppoolops.ReconcileViaAgent(deps, *pool); err != nil {
			slog.WarnContext(ctx, "domain_php_limits: pool re-apply failed", "domain_id", domainID, "pool_id", pool.ID, "error", err)
		}
	}()
}
