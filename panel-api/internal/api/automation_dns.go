package api

import (
	"net/http"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/middleware"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func registerAutomationDNS(g *gin.RouterGroup, cfg AutomationConfig, wl *writeRateLimiter) []capability {
	if cfg.DNS == nil || cfg.DNS.Domains == nil || cfg.DNS.Zones == nil || cfg.DNS.Records == nil {
		return nil
	}
	const records = "/domains/:id/dns/records"
	g.GET(records, middleware.RequireScope("read:dns"), automationDNSList(cfg))
	// Only admitted requests are audited, keeping audit writes within the write limit.
	g.POST(records, wl.middleware(), requireWriteScope("write:dns"), automationDNSAudit(cfg), automationDNSCreate(cfg))
	g.PATCH(records+"/:recordId", wl.middleware(), requireWriteScope("write:dns"), automationDNSAudit(cfg), automationDNSUpdate(cfg))
	g.DELETE(records+"/:recordId", wl.middleware(), requireWriteScope("delete:dns"), automationDNSAudit(cfg), automationDNSDelete(cfg))
	return []capability{
		{"dns.records.list", "GET", "/automation" + records, "read:dns", false},
		{"dns.records.create", "POST", "/automation" + records, "write:dns", false},
		{"dns.records.update", "PATCH", "/automation" + records + "/:recordId", "write:dns", false},
		{"dns.records.delete", "DELETE", "/automation" + records + "/:recordId", "delete:dns", false},
	}
}

const automationDNSRecordIDKey = "automation_dns_record_id"

func automationDNSAudit(cfg AutomationConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		id := c.GetString(automationDNSRecordIDKey)
		if id == "" {
			id = c.Param("id")
		}
		// The fallback domain ID also comes from the URL: bound it for the audit column.
		if len(id) > 255 {
			id = textcut.Bytes(id, 255)
		}
		action := c.Request.Method + " /automation/domains/:id/dns/records"
		if c.Param("recordId") != "" {
			action += "/:recordId"
		}
		result := models.AuditResultOK
		if c.Writer.Status() == http.StatusForbidden || c.Writer.Status() == http.StatusUnauthorized {
			result = models.AuditResultDenied
		} else if c.Writer.Status() >= http.StatusBadRequest {
			result = models.AuditResultError
		}
		auditWrite(c, cfg.Audits, middleware.AutomationToken(c), action, "dns_record", id, result)
	}
}

func automationDNSOpError(c *gin.Context, err *dnsRecordOpError) {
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

// automationDNSZone loads only the requested domain. Record lookups below must
// match this zone before any record data can reach the response or a write op.
func automationDNSZone(c *gin.Context, cfg DNSHandlerConfig) (*models.Domain, *models.DNSZone) {
	domain, err := cfg.Domains.FindByID(c.Request.Context(), c.Param("id"))
	if err != nil || domain == nil {
		if isNotFound(err) || (err == nil && domain == nil) {
			autoErr(c, http.StatusNotFound, "not_found", "domain not found")
		} else {
			autoErr(c, http.StatusInternalServerError, "internal", "load domain failed")
		}
		return nil, nil
	}
	zone, err := cfg.Zones.FindByDomainID(c.Request.Context(), domain.ID)
	if err != nil || zone == nil {
		if isNotFound(err) || (err == nil && zone == nil) {
			autoErr(c, http.StatusConflict, "conflict", "DNS zone not yet provisioned. The reconciler will create it on next sync.")
		} else {
			autoErr(c, http.StatusInternalServerError, "internal", "load zone failed")
		}
		return nil, nil
	}
	return domain, zone
}

func automationDNSRecord(c *gin.Context, cfg DNSHandlerConfig, zone *models.DNSZone) *models.DNSRecord {
	record, err := cfg.Records.FindByID(c.Request.Context(), c.Param("recordId"))
	if err != nil && !isNotFound(err) {
		autoErr(c, http.StatusInternalServerError, "internal", "load record failed")
		return nil
	}
	if record == nil || record.ZoneID != zone.ID {
		autoErr(c, http.StatusNotFound, "not_found", "record not found")
		return nil
	}
	c.Set(automationDNSRecordIDKey, record.ID)
	return record
}

func automationDNSList(cfg AutomationConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		_, zone := automationDNSZone(c, *cfg.DNS)
		if zone == nil {
			return
		}
		records, err := cfg.DNS.Records.ListByZoneID(c.Request.Context(), zone.ID)
		if err != nil {
			autoErr(c, http.StatusInternalServerError, "internal", "list records failed")
			return
		}
		if records == nil {
			records = []models.DNSRecord{}
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "records": records})
	}
}

func automationDNSCreate(cfg AutomationConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req createRecordRequest
		if !bindSigned(c, &req) {
			return
		}
		domain, zone := automationDNSZone(c, *cfg.DNS)
		if zone == nil {
			return
		}
		// bindSigned decodes without Gin's required-field tags. The shared
		// validator handles name/type; content is required by the GUI contract
		// even for TXT (whose DNS validator accepts empty content).
		if req.Content == "" {
			automationDNSOpError(c, &dnsRecordOpError{Status: http.StatusBadRequest, Code: "invalid_record", Detail: "content required"})
			return
		}
		record, exists, err := createDNSRecordOp(c.Request.Context(), *cfg.DNS, domain, zone, req, true)
		if err != nil {
			automationDNSOpError(c, err)
			return
		}
		c.Set(automationDNSRecordIDKey, record.ID)
		status, code := "created", http.StatusCreated
		if exists {
			status, code = "exists", http.StatusOK
		}
		c.JSON(code, gin.H{"ok": true, "status": status, "record": record})
	}
}

func automationDNSUpdate(cfg AutomationConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req updateRecordRequest
		if !bindSigned(c, &req) {
			return
		}
		domain, zone := automationDNSZone(c, *cfg.DNS)
		if zone == nil {
			return
		}
		record := automationDNSRecord(c, *cfg.DNS, zone)
		if record == nil {
			return
		}
		record, err := updateDNSRecordOp(c.Request.Context(), *cfg.DNS, domain, zone, record, req, nil)
		if err != nil {
			automationDNSOpError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": "updated", "record": record})
	}
}

func automationDNSDelete(cfg AutomationConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req automationDeleteReq
		if !bindSigned(c, &req) {
			return
		}
		domain, zone := automationDNSZone(c, *cfg.DNS)
		if zone == nil {
			return
		}
		record := automationDNSRecord(c, *cfg.DNS, zone)
		if record == nil {
			return
		}
		if err := dnsRecordDeleteGuard(record); err != nil {
			automationDNSOpError(c, err)
			return
		}
		if req.DryRun {
			c.JSON(http.StatusOK, gin.H{"ok": true, "status": "dry_run", "record": record})
			return
		}
		if !req.Confirm {
			autoErr(c, http.StatusUnprocessableEntity, "unsupported", "confirm:true required for delete")
			return
		}
		if _, err := deleteDNSRecordOp(c.Request.Context(), *cfg.DNS, domain, zone, record, nil); err != nil {
			automationDNSOpError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "status": "deleted", "message": "record " + record.ID + " deleted"})
	}
}
