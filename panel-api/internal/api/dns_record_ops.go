package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// dnsRecordOpError keeps the GUI's error contract independent of the caller's
// response envelope. Empty Detail deliberately stays absent in GUI responses.
type dnsRecordOpError struct {
	Status int
	Code   string
	Detail string
}

func (e *dnsRecordOpError) Error() string { return e.Code + ": " + e.Detail }

func (e *dnsRecordOpError) respondGUI(c *gin.Context) {
	body := gin.H{"error": e.Code}
	if e.Detail != "" {
		body["detail"] = e.Detail
	}
	c.JSON(e.Status, body)
}

func createDNSRecord(ctx context.Context, records interface {
	Create(context.Context, *models.DNSRecord) error
	Update(context.Context, *models.DNSRecord) error
}, record *models.DNSRecord) error {
	wantedEnabled := record.IsEnabled
	if err := records.Create(ctx, record); err != nil {
		return err
	}
	if !wantedEnabled {
		record.IsEnabled = false
		if err := records.Update(ctx, record); err != nil {
			return err
		}
	}
	return nil
}

// createDNSRecordOp is the GUI and automation record-create path. The optional
// idempotent lookup happens after validation and before conflict checking; an
// existing row never writes or schedules a reconciliation.
func createDNSRecordOp(ctx context.Context, cfg DNSHandlerConfig, domain *models.Domain, zone *models.DNSZone, req createRecordRequest, idempotent bool) (*models.DNSRecord, bool, *dnsRecordOpError) {
	// GH #1622: refuse records the reconciler will never push (DNS hosted
	// elsewhere, or a disabled zone) instead of accepting one that lands in the
	// DB but never reaches PowerDNS — the tenant otherwise sees it "added but not
	// resolvable."
	if reason := dnsZoneNotServedReason(domain, zone); reason != "" {
		return nil, false, &dnsRecordOpError{Status: http.StatusConflict, Code: "dns_not_served", Detail: reason}
	}

	// Build record from request
	record := &models.DNSRecord{
		ID:        ids.NewULID(),
		ZoneID:    zone.ID,
		Name:      req.Name,
		Type:      req.Type,
		Content:   req.Content,
		TTL:       (&dnsHandler{cfg: cfg}).defaultRecordTTL(ctx),
		Priority:  0,
		Managed:   false,
		IsEnabled: true,
	}

	// Override defaults if provided
	if req.TTL != nil {
		record.TTL = *req.TTL
	}
	if req.Priority != nil {
		record.Priority = *req.Priority
	}
	if req.IsEnabled != nil {
		record.IsEnabled = *req.IsEnabled
	}

	NormaliseSRVRecord(record, req.Priority)

	// Validate record
	if err := ValidateDNSRecord(record); err != nil {
		return nil, false, &dnsRecordOpError{Status: http.StatusBadRequest, Code: "invalid_record", Detail: err.Error()}
	}

	if idempotent {
		existing, err := cfg.Records.ListByZoneID(ctx, zone.ID)
		if err != nil {
			return nil, false, &dnsRecordOpError{Status: http.StatusInternalServerError, Code: "internal"}
		}
		for _, e := range existing {
			if strings.EqualFold(strings.TrimSpace(e.Name), record.Name) &&
				strings.EqualFold(strings.TrimSpace(e.Type), record.Type) &&
				strings.TrimSpace(e.Content) == record.Content && e.Priority == record.Priority {
				return &e, true, nil
			}
		}
	}

	// Conflict check: CNAME exclusivity + exact-duplicate rejection.
	if err := CheckDNSRecordConflict(ctx, cfg.Records, zone.ID, record, ""); err != nil {
		return nil, false, &dnsRecordOpError{Status: http.StatusConflict, Code: "record_conflict", Detail: err.Error()}
	}

	// Persist record
	if err := createDNSRecord(ctx, cfg.Records, record); err != nil {
		return nil, false, &dnsRecordOpError{Status: http.StatusInternalServerError, Code: "internal", Detail: ""}
	}

	// Schedule reconciliation
	cfg.Reconciler.Schedule(domain.ID)

	return record, false, nil
}

// updateDNSRecordOp preserves the GUI policy gate's position after SRV
// normalization and before validation. Automation passes nil: its token is a
// server-wide admin credential. Work on a copy until the repository accepts it.
func updateDNSRecordOp(ctx context.Context, cfg DNSHandlerConfig, domain *models.Domain, zone *models.DNSZone, record *models.DNSRecord, req updateRecordRequest, policy func(*models.DNSRecord) *dnsRecordOpError) (*models.DNSRecord, *dnsRecordOpError) {
	updated := *record
	record = &updated
	// GH #1622: refuse edits the reconciler will never push (DNS hosted
	// elsewhere, or a disabled zone), same as createRecord — an accepted edit
	// that never reaches PowerDNS reads as "changed but not resolvable."
	if reason := dnsZoneNotServedReason(domain, zone); reason != "" {
		return nil, &dnsRecordOpError{Status: http.StatusConflict, Code: "dns_not_served", Detail: reason}
	}

	// SOA / NS are zone infrastructure, NOT content records: PowerDNS
	// regenerates the SOA serial on every change (a hand-edit is a
	// no-op it overwrites), and the apex NS set must point at jabali's
	// authoritative nameservers or the entire zone stops resolving.
	// Those two stay panel-owned. EVERYTHING else (MX/SRV/A/AAAA/TXT/
	// CNAME) is freely editable: an operator/admin edit is
	// authoritative — see the demote-to-operator-owned step after the
	// updates are applied, which makes the reconciler hand off so the
	// edit persists and converges into PowerDNS (ADR-0107).
	if record.Managed && (record.Type == "SOA" || record.Type == "NS") {
		return nil, &dnsRecordOpError{Status: http.StatusBadRequest, Code: "record_managed", Detail: "This " + record.Type + " record is zone" +
			" infrastructure managed by jabali's nameserver" +
			" (the SOA serial is auto-generated; the apex NS set" +
			" must point at the jabali nameservers). It is not" +
			" directly editable."}
	}

	// Apply updates
	if req.Name != nil {
		record.Name = *req.Name
	}
	if req.Type != nil {
		record.Type = *req.Type
	}
	if req.Content != nil {
		record.Content = *req.Content
	}
	if req.TTL != nil {
		record.TTL = *req.TTL
	}
	if req.Priority != nil {
		record.Priority = *req.Priority
	}
	if req.IsEnabled != nil {
		record.IsEnabled = *req.IsEnabled
	}

	NormaliseSRVRecord(record, req.Priority)

	if policy != nil {
		if err := policy(record); err != nil {
			return nil, err
		}
	}

	// Validate updated record
	if err := ValidateDNSRecord(record); err != nil {
		return nil, &dnsRecordOpError{Status: http.StatusBadRequest, Code: "invalid_record", Detail: err.Error()}
	}

	// Conflict check (skip self via excludeID).
	if err := CheckDNSRecordConflict(ctx, cfg.Records, record.ZoneID, record, record.ID); err != nil {
		return nil, &dnsRecordOpError{Status: http.StatusConflict, Code: "record_conflict", Detail: err.Error()}
	}

	// An operator/admin edit is authoritative (ADR-0107). Demote the
	// row to operator-owned (Managed=false, ManagedBy=NULL) so every
	// reconciler path — bootstrap apex converge, migrateBootstrapShape,
	// M6 email ensure — hands off (they all gate on Managed=true and a
	// matching ManagedBy). The edited value becomes the desired state
	// the DNS reconciler pushes into PowerDNS, and nothing reverts it.
	// The model already anticipates exactly this ("…by flipping
	// Managed to false from the API", models/dns.go).
	record.Managed = false
	record.ManagedBy = nil

	// Persist update
	if err := cfg.Records.Update(ctx, record); err != nil {
		return nil, &dnsRecordOpError{Status: http.StatusInternalServerError, Code: "internal", Detail: ""}
	}

	// Schedule reconciliation
	cfg.Reconciler.Schedule(zone.DomainID)

	return record, nil
}

// deleteDNSRecordOp keeps the panel-owned infrastructure guard before the
// optional GUI tenant policy gate, exactly as on the panel's DNS page.
func deleteDNSRecordOp(ctx context.Context, cfg DNSHandlerConfig, domain *models.Domain, zone *models.DNSZone, record *models.DNSRecord, policy func(*models.DNSRecord) *dnsRecordOpError) (*models.DNSRecord, *dnsRecordOpError) {
	if err := dnsRecordDeleteGuard(record); err != nil {
		return nil, err
	}

	if policy != nil {
		if err := policy(record); err != nil {
			return nil, err
		}
	}

	// Delete record
	if err := cfg.Records.Delete(ctx, record.ID); err != nil {
		return nil, &dnsRecordOpError{Status: http.StatusInternalServerError, Code: "internal", Detail: ""}
	}

	// Schedule reconciliation
	cfg.Reconciler.Schedule(zone.DomainID)

	return nil, nil
}

// dnsRecordDeleteGuard also validates automation dry-run previews without writing.
func dnsRecordDeleteGuard(record *models.DNSRecord) *dnsRecordOpError {
	// Only SOA/NS are undeletable (zone infrastructure — see update
	// handler / ADR-0107). MX/SRV/etc may be deleted by the operator;
	// a feature that genuinely requires a record (e.g. M6 mail
	// autoconfig SRV while email is enabled) will legitimately
	// re-create it on the next reconcile — that is correct
	// convergence, not a reverted edit.
	if record.Managed && (record.Type == "SOA" || record.Type == "NS") {
		return &dnsRecordOpError{Status: http.StatusBadRequest, Code: "record_managed", Detail: "This " + record.Type + " record is zone" +
			" infrastructure managed by jabali's nameserver and" +
			" cannot be deleted directly."}
	}

	return nil
}
