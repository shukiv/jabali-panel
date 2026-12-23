package api

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/dnsverify"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/emailaddr"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// sslOpError preserves the GUI contract while callers choose their envelope.
type sslOpError struct {
	Status       int
	Code, Detail string
}

func (e *sslOpError) Error() string { return e.Code + ": " + e.Detail }
func (e *sslOpError) respondGUI(c *gin.Context) {
	body := gin.H{"error": e.Code}
	if e.Detail != "" {
		body["detail"] = e.Detail
	}
	c.JSON(e.Status, body)
}

type sslOpOutcome string

const (
	sslIssuedAlready       sslOpOutcome = "issued"
	sslOperatorCertificate sslOpOutcome = "operator_certificate"
	sslQueued              sslOpOutcome = "pending"
	sslRenewing            sslOpOutcome = "renewing"
	sslNotDue              sslOpOutcome = "not_due"
)

type sslOpResult struct {
	Cert    *models.SSLCertificate
	Outcome sslOpOutcome
}

func panelHostnameCertError(domain *models.Domain) *sslOpError {
	if !domain.IsPanelPrimary {
		return nil
	}
	return &sslOpError{Status: http.StatusConflict, Code: "panel_hostname_certificate", Detail: "This is the panel's hostname; its certificate is managed in SSL Manager → Panel SSL."}
}
func ownershipPendingCertError(domain *models.Domain) *sslOpError {
	if !domainops.CertificateAwaitsOwnership(domain) {
		return nil
	}
	return &sslOpError{Status: http.StatusConflict, Code: "domain_ownership_pending", Detail: "This domain is waiting for proof of ownership. It gets a Let's Encrypt certificate once it is verified; " +
		"until then it uses a self-signed placeholder. The domain's page shows the DNS record that proves it."}
}

// issueSSLOp is the panel enable button's write path. resetRetry is enabled only
// for automation; the GUI retains its existing UpdateStatus behavior.
func issueSSLOp(ctx context.Context, cfg SSLHandlerConfig, domain *models.Domain, resetRetry bool) (sslOpResult, *sslOpError) {
	if err := panelHostnameCertError(domain); err != nil {
		return sslOpResult{}, err
	}
	if domain.SSLMode == models.SSLModeCustom || domain.SSLMode == models.SSLModeShared {
		return sslOpResult{Outcome: sslOperatorCertificate}, nil
	}
	// Check server_settings.admin_email is configured
	settings, err := cfg.ServerSettings.Get(ctx)
	if err != nil {
		return sslOpResult{}, &sslOpError{Status: http.StatusInternalServerError, Code: "internal"}
	}

	if settings.AdminEmail == "" {
		return sslOpResult{}, &sslOpError{Status: http.StatusBadRequest, Code: "missing_admin_email", Detail: "server_settings.admin_email must be configured to enable SSL"}
	}
	if !emailaddr.FullyQualified(settings.AdminEmail) {
		return sslOpResult{}, &sslOpError{Status: http.StatusBadRequest, Code: "invalid_admin_email", Detail: emailaddr.NotFullyQualifiedError(settings.AdminEmail).Error()}
	}

	// Check if an issued cert already exists with >30d to expiry
	cert, err := cfg.SSLCerts.FindByDomainID(ctx, domain.ID)
	if err == nil && cert != nil && cert.Status == models.SSLStatusIssued && cert.ExpiresAt != nil {
		daysToExpiry := time.Until(*cert.ExpiresAt).Hours() / 24
		if daysToExpiry > 30 {
			return sslOpResult{Cert: cert, Outcome: sslIssuedAlready}, nil
		}
	}

	// Set TLS mode = le (GH #246; this legacy endpoint is "enable ACME").
	if err := cfg.Domains.UpdateSSLMode(ctx, domain.ID, models.SSLModeLE); err != nil {
		return sslOpResult{}, &sslOpError{Status: http.StatusInternalServerError, Code: "internal"}
	}
	domain.SSLMode = models.SSLModeLE
	domain.SSLEnabled = true

	// Create or update certificate row with status=pending
	if cert == nil {
		// Create new certificate row
		cert = &models.SSLCertificate{
			ID:       ids.NewULID(),
			DomainID: domain.ID,
			Status:   models.SSLStatusPending,
			Staging:  cfg.Config.ACME.StagingOnly,
		}
		if err := cfg.SSLCerts.Create(ctx, cert); err != nil {
			return sslOpResult{}, &sslOpError{Status: http.StatusInternalServerError, Code: "internal"}
		}
	} else {
		// Automation retries receive the same fresh retry budget as the GUI retry button.
		var updateErr error
		if resetRetry && (cert.Status == models.SSLStatusFailed || cert.Status == models.SSLStatusPendingACMERetry) {
			updateErr = cfg.SSLCerts.ResetForRetry(ctx, cert.ID, time.Now().UTC())
		} else {
			updateErr = cfg.SSLCerts.UpdateStatus(ctx, cert.ID, models.SSLStatusPending, nil)
		}
		if updateErr != nil {
			return sslOpResult{}, &sslOpError{Status: http.StatusInternalServerError, Code: "internal"}
		}
	}

	// Schedule reconciliation
	cfg.Reconciler.Schedule(domain.ID)

	return sslOpResult{Cert: cert, Outcome: sslQueued}, nil
}

// renewSSLOp is shared by the panel renew button and automation. The latter
// avoids premature renewal unless a missing SAN would pass the reconciler's
// public DNS filter and could actually be added to the certificate.
func renewSSLOp(ctx context.Context, cfg SSLHandlerConfig, domain *models.Domain, guardNotDue bool) (sslOpResult, *sslOpError) {
	if err := panelHostnameCertError(domain); err != nil {
		return sslOpResult{}, err
	}
	if err := ownershipPendingCertError(domain); err != nil {
		return sslOpResult{}, err
	}
	cert, err := cfg.SSLCerts.FindByDomainID(ctx, domain.ID)
	if err != nil {
		if isNotFound(err) {
			return sslOpResult{}, &sslOpError{Status: http.StatusNotFound, Code: "no_certificate"}
		}
		return sslOpResult{}, &sslOpError{Status: http.StatusInternalServerError, Code: "internal"}
	}
	if guardNotDue && cert.Status == models.SSLStatusIssued && cert.ExpiresAt != nil && time.Until(*cert.ExpiresAt) > 30*24*time.Hour {
		h := newSSLHandler(cfg)
		pending := pendingWebSANs(cert.Status, cert.CertPath, domain.Name, webCertSANsForDomain(domain, h.aliasHostnames(ctx, domain.ID)))
		if !hasPubliclyResolvableSAN(ctx, pending) {
			return sslOpResult{Cert: cert, Outcome: sslNotDue}, nil
		}
	}
	if err := cfg.SSLCerts.UpdateStatus(ctx, cert.ID, models.SSLStatusRenewing, nil); err != nil {
		return sslOpResult{}, &sslOpError{Status: http.StatusInternalServerError, Code: "internal"}
	}
	cfg.Reconciler.Schedule(domain.ID)
	return sslOpResult{Cert: cert, Outcome: sslRenewing}, nil
}

// sslLookupHostExternal uses the same public A/AAAA lookup as the reconciler's
// resolvableSANs. Injectable so guard tests never depend on live DNS.
var sslLookupHostExternal = dnsverify.LookupHostExternal

// hasPubliclyResolvableSAN checks pending SANs in parallel, with the same
// per-host timeout as reconciler.resolvableSANs. Unresolvable policy names must
// not let a looping client reissue an otherwise healthy certificate.
func hasPubliclyResolvableSAN(ctx context.Context, names []string) bool {
	lookup := sslLookupHostExternal
	results := make(chan bool, len(names))
	for _, name := range names {
		go func(host string) {
			lookupCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			results <- len(lookup(lookupCtx, host)) > 0
		}(name)
	}
	resolvable := false
	for range names {
		if <-results {
			resolvable = true
		}
	}
	return resolvable
}

func sslResponse(cert *models.SSLCertificate) SSLResponse {
	return SSLResponse{Status: cert.Status, IssuedAt: cert.IssuedAt, ExpiresAt: cert.ExpiresAt,
		RenewalCount: cert.RenewalCount, LastRenewedAt: cert.LastRenewedAt, LastError: cert.LastError,
		Staging: cert.Staging, CertPath: cert.CertPath, KeyPath: cert.KeyPath}
}
