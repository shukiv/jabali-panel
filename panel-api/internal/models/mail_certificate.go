package models

import "time"

// Mail certificate status state machine. Mirrors PanelCertificate
// (ADR-0066) on purpose so the same verbs work for the panel
// hostname cert AND per-domain mail certs.
//
//   - pending: row just created (domain opted in). The reconciler
//     dispatches ssl.mail.issue on the next tick.
//   - dns_missing: the agent reported that the mail SAN hostnames do not
//     resolve to the panel IP. The reconciler re-checks every few minutes.
//   - issuing: the agent is mid-flight on certbot certonly. Short-lived;
//     the watchdog flips it to failed after a stale window.
//   - issued: certbot returned a lineage and the deploy hook copied the
//     cert into Stalwart. expires_at carries the LE notAfter.
//   - failed: certbot returned a real error (rate limit, HTTP-01 failure,
//     etc). next_retry_at gates the 3h backoff.
//   - disabled: operator opted out; the reconciler ignores the row.
const (
	MailCertStatusPending    = "pending"
	MailCertStatusDNSMissing = "dns_missing"
	MailCertStatusIssuing    = "issuing"
	MailCertStatusIssued     = "issued"
	MailCertStatusFailed     = "failed"
	MailCertStatusDisabled   = "disabled"
)

// MailCertRenewWindow: an issued mail certificate is renewed once it has less
// than this long left. Matches the panel-cert reconciler's window.
const MailCertRenewWindow = 30 * 24 * time.Hour

// MailCertReissueCooldown: a manual reissue of an issued, not-due certificate
// is refused for this long after issue. The SAN set is chosen from DNS at
// issue time, so after the cooldown a reissue can widen it; with unchanged
// SANs certbot keeps the certificate and nothing restarts.
const MailCertReissueCooldown = 24 * time.Hour

// ReissueRefused reports whether a manual reissue should be refused: the
// certificate is issued, outside the renewal window, and was issued less
// than MailCertReissueCooldown ago.
func (c *MailCertificate) ReissueRefused(now time.Time) bool {
	return c.Status == MailCertStatusIssued && c.ExpiresAt != nil &&
		c.ExpiresAt.Sub(now) > MailCertRenewWindow &&
		c.IssuedAt != nil && now.Sub(*c.IssuedAt) < MailCertReissueCooldown
}

// EnableRefused reports whether enabling a disabled certificate should be
// refused: it was issued less than MailCertReissueCooldown ago. Disable keeps
// issued_at, so this stops disable+enable from skipping the reissue limit.
// The second value is when enabling is allowed again.
func (c *MailCertificate) EnableRefused(now time.Time) (time.Time, bool) {
	if c.Status != MailCertStatusDisabled || c.IssuedAt == nil {
		return time.Time{}, false
	}
	until := c.IssuedAt.Add(MailCertReissueCooldown)
	return until, now.Before(until)
}

// MailCertificate tracks per-domain mail TLS state. See M6.6
// blueprint (plans/m6.6-per-domain-mail-tls.md) + ADR-0091.
type MailCertificate struct {
	ID           string     `gorm:"type:char(26);primaryKey" json:"id"`
	DomainID     string     `gorm:"column:domain_id;type:char(26);not null;uniqueIndex" json:"domain_id"`
	LineagePath  string     `gorm:"column:lineage_path;type:varchar(255);not null;default:''" json:"lineage_path"`
	Status       string     `gorm:"type:varchar(32);not null;default:'pending'" json:"status"`
	LastError    *string    `gorm:"column:last_error;type:text;null" json:"last_error,omitempty"`
	AttemptCount uint32     `gorm:"column:attempt_count;type:int unsigned;not null;default:0" json:"attempt_count"`
	NextRetryAt  *time.Time `gorm:"column:next_retry_at;type:timestamp;null" json:"next_retry_at,omitempty"`
	IssuedAt     *time.Time `gorm:"column:issued_at;type:timestamp;null" json:"issued_at,omitempty"`
	ExpiresAt    *time.Time `gorm:"column:expires_at;type:timestamp;null" json:"expires_at,omitempty"`
	CreatedAt    time.Time  `gorm:"column:created_at;type:timestamp;not null;default:CURRENT_TIMESTAMP" json:"created_at"`
	UpdatedAt    time.Time  `gorm:"column:updated_at;type:timestamp;not null;default:CURRENT_TIMESTAMP;onUpdate:CURRENT_TIMESTAMP" json:"updated_at"`
}

func (MailCertificate) TableName() string { return "mail_certificate" }
