package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type DomainWafModeConfig struct {
	Domains repository.DomainRepository
	AppSec  appsecops.Deps
}

func RegisterDomainWafModeRoutes(g *gin.RouterGroup, cfg DomainWafModeConfig) {
	if cfg.Domains == nil || cfg.AppSec.Agent == nil || cfg.AppSec.Exclusions == nil || cfg.AppSec.HostModes == nil {
		return
	}
	h := &domainWafModeHandler{cfg: cfg}
	rg := g.Group("/domains/:id/waf-mode", middleware.RequireAdmin())
	rg.GET("", h.get)
	rg.PUT("", h.put)
}

type domainWafModeHandler struct{ cfg DomainWafModeConfig }

type domainWafModeResponse struct {
	DomainID   string                         `json:"domain_id"`
	DomainName string                         `json:"domain_name"`
	Detect     bool                           `json:"detect"`
	Hosts      []string                       `json:"hosts"`
	Applied    *appseccfg.OperatorApplyResult `json:"applied,omitempty"`
}

func wafModeResponse(dom *models.Domain) domainWafModeResponse {
	return domainWafModeResponse{DomainID: dom.ID, DomainName: dom.Name, Detect: dom.WafDetect,
		Hosts: []string{dom.Name, "www." + dom.Name}}
}

func (h *domainWafModeHandler) domain(c *gin.Context) (*models.Domain, bool) {
	dom, err := h.cfg.Domains.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		}
		return nil, false
	}
	return dom, true
}

func (h *domainWafModeHandler) get(c *gin.Context) {
	if dom, ok := h.domain(c); ok {
		c.JSON(http.StatusOK, wafModeResponse(dom))
	}
}

func (h *domainWafModeHandler) put(c *gin.Context) {
	dom, ok := h.domain(c)
	if !ok {
		return
	}
	var body struct {
		Detect *bool `json:"detect" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "validation_failed", "message": "detect (true or false) is required"})
		return
	}
	extendWriteDeadline(c, appsecExclusionWriteBudget)
	ctx, cancel := context.WithTimeout(c.Request.Context(), appsecExclusionWriteBudget)
	defer cancel()
	res, err := appsecops.SetDomainDetect(ctx, h.cfg.AppSec, h.cfg.Domains, dom, *body.Detect)
	if err != nil {
		var applyErr *appsecops.ApplyError
		switch {
		case errors.Is(err, repository.ErrNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
		case errors.Is(err, appsecops.ErrHostModeLimit):
			c.JSON(http.StatusConflict, gin.H{"error": "host_mode_limit", "message": err.Error()})
		case errors.As(err, &applyErr):
			c.JSON(http.StatusBadGateway, gin.H{"error": "appsec_apply_failed", "message": err.Error()})
		default:
			c.JSON(http.StatusBadGateway, gin.H{"error": "appsec_apply_failed", "message": err.Error()})
		}
		return
	}
	resp := wafModeResponse(dom)
	resp.Applied = &res
	c.JSON(http.StatusOK, resp)
}
