package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// DomainPHPDedicatedHandlerConfig wires the admin dedicated PHP master of one
// domain (GH #2680 phase 2). Admin-only, like php-limits.
type DomainPHPDedicatedHandlerConfig struct {
	Domains             repository.DomainRepository
	PHPPools            repository.PHPPoolRepository
	PHPPoolIniOverrides repository.PHPPoolIniOverrideRepository
	LimitOverrides      repository.UserLimitOverrideRepository
	Users               repository.UserRepository
	Packages            repository.PackageRepository
	Agent               agent.AgentInterface
	// Reconciler schedules the domain's vhost re-render after a change.
	Reconciler DomainPHPScheduler
	// SocketReady reports whether a master's socket is up. nil = a stat.
	SocketReady func(path string) bool
}

// RegisterDomainPHPDedicatedRoutes adds GET and PUT /admin/domains/:id/php-dedicated.
func RegisterDomainPHPDedicatedRoutes(rg *gin.RouterGroup, cfg DomainPHPDedicatedHandlerConfig) {
	if cfg.Domains == nil {
		panic("api.RegisterDomainPHPDedicatedRoutes: cfg.Domains is nil")
	}
	h := &domainPHPDedicatedHandler{cfg: cfg}
	admin := rg.Group("/admin/domains/:id/php-dedicated", middleware.RequireAdmin())
	admin.GET("", h.get)
	admin.PUT("", h.put)
}

type domainPHPDedicatedHandler struct {
	cfg DomainPHPDedicatedHandlerConfig
}

type domainPHPDedicatedRequest struct {
	Enabled *bool `json:"enabled"`
	// CPUQuotaPercent is raw so a missing key and an explicit null both mean the default.
	CPUQuotaPercent json.RawMessage `json:"cpu_quota_percent"`
}

func (h *domainPHPDedicatedHandler) deps() phppoolops.ReconcileDeps {
	return phppoolops.ReconcileDeps{
		Agent:          h.cfg.Agent,
		Users:          h.cfg.Users,
		Overrides:      h.cfg.PHPPoolIniOverrides,
		Pools:          h.cfg.PHPPools,
		Packages:       h.cfg.Packages,
		Domains:        h.cfg.Domains,
		LimitOverrides: h.cfg.LimitOverrides,
	}
}

// wired reports whether every repository the handler reads is set. A partly
// wired build answers 503 rather than panic (Agent is checked by PUT only).
func (h *domainPHPDedicatedHandler) wired() bool {
	c := h.cfg
	return c.PHPPools != nil && c.Users != nil && c.PHPPoolIniOverrides != nil && c.LimitOverrides != nil && c.Packages != nil
}

func (h *domainPHPDedicatedHandler) socketUp(path string) bool {
	if h.cfg.SocketReady != nil {
		return h.cfg.SocketReady(path)
	}
	_, err := os.Stat(path)
	return err == nil
}

// pool loads the domain's bound pool; nil when it has none.
func (h *domainPHPDedicatedHandler) pool(ctx context.Context, dom *models.Domain) (*models.PHPPool, error) {
	if dom.PHPPoolID == nil || *dom.PHPPoolID == "" || h.cfg.PHPPools == nil {
		return nil, nil
	}
	p, err := h.cfg.PHPPools.FindByID(ctx, *dom.PHPPoolID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, nil
	}
	return p, err
}

func (h *domainPHPDedicatedHandler) get(c *gin.Context) {
	if !h.wired() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "php_dedicated_not_wired"})
		return
	}
	ctx := c.Request.Context()
	dom, ok := h.findDomain(c)
	if !ok {
		return
	}
	v, err := phppoolops.DedicatedViewOf(ctx, h.deps(), *dom)
	if err != nil {
		slog.ErrorContext(ctx, "domain_php_dedicated: view failed", "domain_id", dom.ID, "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"enabled":           v.Enabled,
		"cpu_quota_percent": v.CPUQuotaPercent,
		"cpu_default":       v.CPUDefault,
		"cpu_max":           v.CPUMax,
		"socket_ready":      v.SocketPath != "" && h.socketUp(v.SocketPath),
		"accepted":          v.Accepted,
		"workers_left":      v.WorkersLeft,
	})
}

func (h *domainPHPDedicatedHandler) put(c *gin.Context) {
	if !h.wired() || h.cfg.Agent == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "php_dedicated_not_wired"})
		return
	}
	var req domainPHPDedicatedRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_body"})
		return
	}
	if req.Enabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "enabled_required"})
		return
	}
	enabled := *req.Enabled

	var cpu *uint32
	if raw := bytes.TrimSpace(req.CPUQuotaPercent); len(raw) > 0 && string(raw) != "null" {
		var v uint32
		if err := json.Unmarshal(raw, &v); err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": phppoolops.DedicatedCPURange, "detail": "cpu_quota_percent must be a whole number"})
			return
		}
		cpu = &v
	}

	ctx := c.Request.Context()
	dom, ok := h.findDomain(c)
	if !ok {
		return
	}
	rej, err := phppoolops.CheckDedicated(ctx, h.deps(), *dom, enabled, cpu)
	if err != nil {
		slog.ErrorContext(ctx, "domain_php_dedicated: check failed", "domain_id", dom.ID, "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if rej != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": rej.Code, "detail": rej.Detail})
		return
	}

	oldEnabled, oldCPU := dom.PHPDedicated, dom.PHPCPUQuotaPercent
	pool, err := h.pool(ctx, dom)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if err := h.cfg.Domains.SetPHPDedicated(ctx, dom.ID, enabled, cpu); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	updated := *dom
	updated.PHPDedicated, updated.PHPCPUQuotaPercent = enabled, cpu

	switch {
	case enabled && oldEnabled && pool != nil:
		// Already on: only the cap moved (or nothing did). php.pool.cpu alone, no reload.
		if !sameCPU(oldCPU, cpu) {
			if err := phppoolops.ApplyDedicatedCPU(ctx, h.deps(), *pool, updated); err != nil {
				h.restore(ctx, dom.ID, oldEnabled, oldCPU)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "internal", "detail": err.Error()})
				return
			}
		}
	case enabled && pool != nil:
		ready, err := phppoolops.ApplyDedicatedDomain(ctx, h.deps(), *pool, updated, h.socketUp)
		if err != nil {
			h.restore(ctx, dom.ID, oldEnabled, oldCPU)
			if errors.Is(err, phppoolops.ErrNoDedicatedRoom) {
				c.JSON(http.StatusUnprocessableEntity, gin.H{"error": phppoolops.DedicatedNoRoom, "detail": err.Error()})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal", "detail": err.Error()})
			return
		}
		slog.InfoContext(ctx, "domain_php_dedicated: master started", "domain_id", dom.ID, "socket_ready", ready)
		h.schedule(dom.ID)
	case !enabled && oldEnabled && pool != nil:
		// Give the section back now; the vhost moves after the account re-applies,
		// and the sweep drains the master.
		deps := h.deps()
		go func(pool models.PHPPool, id string) {
			bg, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if err := phppoolops.ReconcileViaAgent(deps, pool); err != nil {
				slog.WarnContext(bg, "domain_php_dedicated: account pool re-apply failed", "domain_id", id, "error", err)
			}
			h.schedule(id)
		}(*pool, dom.ID)
	default:
		h.schedule(dom.ID)
	}

	c.Set("audit_target", "domain_php_dedicated:"+dom.Name)
	slog.InfoContext(ctx, "domain_php_dedicated.updated", "domain_id", dom.ID, "enabled", enabled, "cpu_set", cpu != nil)
	c.JSON(http.StatusOK, gin.H{"enabled": enabled, "cpu_quota_percent": cpu})
}

// restore puts the domain's DB values back after a failed apply. It never
// writes anything but the values read before the change.
func (h *domainPHPDedicatedHandler) restore(ctx context.Context, id string, enabled bool, cpu *uint32) {
	if err := h.cfg.Domains.SetPHPDedicated(ctx, id, enabled, cpu); err != nil {
		slog.ErrorContext(ctx, "domain_php_dedicated: restore failed", "domain_id", id, "error", err)
	}
}

func (h *domainPHPDedicatedHandler) schedule(id string) {
	if h.cfg.Reconciler != nil {
		h.cfg.Reconciler.Schedule(id)
	}
}

func (h *domainPHPDedicatedHandler) findDomain(c *gin.Context) (*models.Domain, bool) {
	dom, err := h.cfg.Domains.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
			return nil, false
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return nil, false
	}
	return dom, true
}

func sameCPU(a, b *uint32) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
