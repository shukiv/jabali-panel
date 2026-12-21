package api

import (
	"net/http"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func registerAutomationSSL(g *gin.RouterGroup, cfg AutomationConfig, wl *writeRateLimiter) []capability {
	if cfg.SSL == nil {
		return nil
	}
	const path = "/domains/:id/ssl"
	g.GET(path, middleware.RequireScope("read:ssl"), automationSSLGet(cfg))
	// Audit only requests admitted by the shared limiter and write scope gate.
	g.POST(path+"/issue", wl.middleware(), requireWriteScope("write:ssl"), automationSSLAudit(cfg, "issue"), automationSSLWrite(cfg, false))
	g.POST(path+"/renew", wl.middleware(), requireWriteScope("write:ssl"), automationSSLAudit(cfg, "renew"), automationSSLWrite(cfg, true))
	return []capability{
		{"ssl.status", "GET", "/automation" + path, "read:ssl", false},
		{"ssl.issue", "POST", "/automation" + path + "/issue", "write:ssl", true},
		{"ssl.renew", "POST", "/automation" + path + "/renew", "write:ssl", true},
	}
}

func automationSSLAudit(cfg AutomationConfig, action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		id := c.Param("id")
		if len(id) > 255 {
			id = textcut.Bytes(id, 255)
		}
		result := models.AuditResultOK
		if c.Writer.Status() >= http.StatusBadRequest {
			result = models.AuditResultError
		}
		auditWrite(c, cfg.Audits, middleware.AutomationToken(c), "POST /automation/domains/:id/ssl/"+action, "ssl_certificate", id, result)
	}
}

func automationSSLOpError(c *gin.Context, err *sslOpError) {
	code := "internal"
	switch err.Status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		code = "validation"
	case http.StatusNotFound:
		code = "not_found"
	case http.StatusConflict:
		code = "conflict"
	}
	message := err.Code
	if err.Detail != "" {
		message += ": " + err.Detail
	}
	autoErr(c, err.Status, code, message)
}

func automationSSLDomain(c *gin.Context, cfg SSLHandlerConfig) *models.Domain {
	domain, err := cfg.Domains.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil || domain == nil {
		if isNotFound(err) || (err == nil && domain == nil) {
			autoErr(c, http.StatusNotFound, "not_found", "domain not found")
		} else {
			autoErr(c, http.StatusInternalServerError, "internal", "load domain failed")
		}
		return nil
	}
	return domain
}

func automationSSLResponse(c *gin.Context, cfg SSLHandlerConfig, domain *models.Domain, cert *models.SSLCertificate) SSLResponse {
	resp := sslResponse(cert)
	resp.PendingSANs = pendingWebSANs(cert.Status, cert.CertPath, domain.Name, webCertSANsForDomain(domain, newSSLHandler(cfg).aliasHostnames(c.Request.Context(), domain.ID)))
	return resp
}

func automationSSLGet(cfg AutomationConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		domain := automationSSLDomain(c, *cfg.SSL)
		if domain == nil {
			return
		}
		cert, err := cfg.SSL.SSLCerts.FindByDomainID(c.Request.Context(), domain.ID)
		if err != nil || cert == nil {
			if isNotFound(err) || (err == nil && cert == nil) {
				autoErr(c, http.StatusNotFound, "not_found", "no certificate yet")
			} else {
				autoErr(c, http.StatusInternalServerError, "internal", "load certificate failed")
			}
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "ssl": automationSSLResponse(c, *cfg.SSL, domain, cert)})
	}
}

func automationSSLWrite(cfg AutomationConfig, renew bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct{}
		if !bindSigned(c, &req) {
			return
		}
		domain := automationSSLDomain(c, *cfg.SSL)
		if domain == nil {
			return
		}
		if domainops.CertificateAwaitsOwnership(domain) {
			autoErr(c, http.StatusConflict, "conflict", "domain ownership not proven yet: no CA certificate until it is verified")
			return
		}
		var result sslOpResult
		var err *sslOpError
		if renew {
			result, err = renewSSLOp(c.Request.Context(), *cfg.SSL, domain, true)
		} else {
			result, err = issueSSLOp(c.Request.Context(), *cfg.SSL, domain, true)
		}
		if err != nil {
			automationSSLOpError(c, err)
			return
		}
		if result.Outcome == sslOperatorCertificate {
			c.JSON(http.StatusOK, gin.H{"ok": true, "status": result.Outcome, "ssl_mode": domain.SSLMode})
			return
		}
		status := http.StatusOK
		resp := automationSSLResponse(c, *cfg.SSL, domain, result.Cert)
		// GUI responses retain their historical snapshot; automation reports the
		// queued transition even when the repository does not mutate the loaded row.
		if result.Outcome == sslQueued || result.Outcome == sslRenewing {
			status = http.StatusAccepted
			resp.Status = string(result.Outcome)
			resp.LastError = nil
			resp.PendingSANs = nil
		}
		c.JSON(status, gin.H{"ok": true, "status": result.Outcome, "ssl": resp})
	}
}
