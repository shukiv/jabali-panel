package settingsops

import (
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// ExchangeApplyCall is the mail.exchange.apply call that sets Stalwart's
// x:Exchange.enable from s. The settings save, the CLI and the reconciler's
// start-up pass all send it, so they never disagree.
func ExchangeApplyCall(s *models.ServerSettings) AgentCall {
	return AgentCall{
		Method:  "mail.exchange.apply",
		Params:  map[string]any{"enabled": s.MailExchangeEnabled},
		Timeout: 30 * time.Second,
	}
}

// ExchangeEffect returns the call for a changed Exchange switch, nil when it
// did not change.
func ExchangeEffect(before, after *models.ServerSettings) *AgentCall {
	if before.MailExchangeEnabled == after.MailExchangeEnabled {
		return nil
	}
	c := ExchangeApplyCall(after)
	return &c
}
