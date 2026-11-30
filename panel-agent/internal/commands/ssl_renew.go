package commands

import (
	"context"
	"encoding/json"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-agent/internal/certbot"
)

// sslRenewParams is the input shape for ssl.renew.
type sslRenewParams struct {
	Domain string `json:"domain"`
	Force  bool   `json:"force"`
}

// sslRenewResponse is the output shape for ssl.renew.
type sslRenewResponse struct {
	CertPath  string `json:"cert_path"`
	KeyPath   string `json:"key_path"`
	IssuedAt  string `json:"issued_at"`
	ExpiresAt string `json:"expires_at"`
	Skipped   bool   `json:"skipped"`
}

func sslRenewHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p sslRenewParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("failed to parse params: %v", err),
		}
	}

	// Validate domain format
	if !sslDomainRegex.MatchString(p.Domain) {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("invalid domain %q: must match ^[a-zA-Z0-9][a-zA-Z0-9.-]{1,253}$", p.Domain),
		}
	}

	result, err := renewCertbot(p.Domain, p.Force)

	if err != nil {
		details, _ := json.Marshal(map[string]any{
			"reason":  result.Reason,
			"stderr":  result.Stderr,
			"skipped": result.Skipped,
		})
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("certbot renew failed: %v", err),
			Details: json.RawMessage(details),
		}
	}

	if !result.Skipped {
		reloadNginxForNewCert(ctx, p.Domain)
	}
	return sslRenewResponse{
		CertPath:  result.CertPath,
		KeyPath:   result.KeyPath,
		IssuedAt:  result.IssuedAt.UTC().Format("2006-01-02T15:04:05Z"),
		ExpiresAt: result.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
		Skipped:   result.Skipped,
	}, nil
}

// renewCertbot runs certbot renew. A var so a test can stand in for it.
var renewCertbot = func(domain string, force bool) (*certbot.Result, error) {
	return certbot.NewRunner().Renew(domain, force)
}

func init() {
	Default.Register("ssl.renew", sslRenewHandler)
}
