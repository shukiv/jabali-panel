package api

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dnsparent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// GH #2846: publish a subdomain's DNS records in its parent's zone.

type parentZoneRequest struct {
	Setting string `json:"setting"`
}

// buildParentZone reports where a domain's records are published. An error
// means a store could not be read.
func (h *dnsHandler) buildParentZone(ctx context.Context, d *models.Domain) (*dnsparent.Report, error) {
	var serverDefault bool
	if h.cfg.ServerSettings != nil {
		srv, err := h.cfg.ServerSettings.Get(ctx)
		if err != nil {
			return nil, err
		}
		serverDefault = srv != nil && srv.DNSSubdomainInParentZone
	}
	return dnsparent.Describe(ctx, dnsparent.Deps{
		Domains:         h.cfg.Domains,
		Zones:           h.cfg.Zones,
		Records:         h.cfg.Records,
		DefaultInParent: func(context.Context) (bool, error) { return serverDefault, nil },
	}, d, serverDefault)
}

func (h *dnsHandler) getParentZone(c *gin.Context) {
	d := h.loadDomainOwned(c, c.Param("id"))
	if d == nil {
		return
	}
	out, err := h.buildParentZone(c.Request.Context(), d)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.JSON(http.StatusOK, out)
}

func (h *dnsHandler) putParentZone(c *gin.Context) {
	d := h.loadDomainOwned(c, c.Param("id"))
	if d == nil {
		return
	}
	var req parentZoneRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_setting"})
		return
	}
	v, ok := dnsparent.ParseSetting(req.Setting)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_setting"})
		return
	}
	ctx := c.Request.Context()
	if err := h.cfg.Domains.SetDNSInParentZone(ctx, d.ID, v); err != nil {
		if isNotFound(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	c.Set("audit_action", "dns.parent_zone.set")
	c.Set("audit_target", d.ID+" parent-zone="+req.Setting)
	c.Set("audit_target_type", "domain")
	d.DNSInParentZone = v
	out, err := h.buildParentZone(ctx, d)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal"})
		return
	}
	if h.cfg.Reconciler != nil {
		h.cfg.Reconciler.Schedule(d.ID)
	}
	c.JSON(http.StatusOK, out)
}
