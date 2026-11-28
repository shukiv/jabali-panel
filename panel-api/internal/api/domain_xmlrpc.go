// Per-domain xmlrpc.php block, admin only. Shuki 11-28: the admin's choice,
// never a default — a migration or a new domain leaves it alone. The state is
// the agent's nginx snippet (the one a panel WordPress install writes), so the
// switch shows that block too and can lift it.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type DomainXmlrpcConfig struct {
	Domains repository.DomainRepository
	Agent   agent.AgentInterface
}

func RegisterDomainXmlrpcRoutes(g *gin.RouterGroup, cfg DomainXmlrpcConfig) {
	if cfg.Domains == nil || cfg.Agent == nil {
		return
	}
	h := &domainXmlrpcHandler{cfg: cfg}
	rg := g.Group("/domains/:id/xmlrpc", middleware.RequireAdmin())
	rg.GET("", h.get)
	rg.PUT("", h.put)
}

type domainXmlrpcHandler struct{ cfg DomainXmlrpcConfig }

type domainXmlrpcResponse struct {
	DomainID   string `json:"domain_id"`
	DomainName string `json:"domain_name"`
	Blocked    bool   `json:"blocked"`
}

type domainXmlrpcRequest struct {
	Blocked *bool `json:"blocked" binding:"required"`
}

func (h *domainXmlrpcHandler) get(c *gin.Context) {
	if dom, ok := h.domain(c); ok {
		h.call(c, dom, "status")
	}
}

func (h *domainXmlrpcHandler) put(c *gin.Context) {
	dom, ok := h.domain(c)
	if !ok {
		return
	}
	var req domainXmlrpcRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "validation_failed", "detail": "blocked (true or false) is required"})
		return
	}
	action := "allow"
	if *req.Blocked {
		action = "block"
	}
	h.call(c, dom, action)
}

func (h *domainXmlrpcHandler) call(c *gin.Context, dom *models.Domain, action string) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	raw, err := h.cfg.Agent.Call(ctx, "domain.xmlrpc_block", map[string]string{"domain": dom.Name, "action": action})
	if err != nil {
		respondAgentErr(c, "agent_error", err)
		return
	}
	var resp struct {
		Blocked bool `json:"blocked"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		respondAgentErr(c, "agent_error", err)
		return
	}
	c.JSON(http.StatusOK, domainXmlrpcResponse{DomainID: dom.ID, DomainName: dom.Name, Blocked: resp.Blocked})
}

func (h *domainXmlrpcHandler) domain(c *gin.Context) (*models.Domain, bool) {
	dom, err := h.cfg.Domains.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "domain_not_found"})
			return nil, false
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return nil, false
	}
	return dom, true
}
