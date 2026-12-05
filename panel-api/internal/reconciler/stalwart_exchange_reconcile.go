package reconciler

import (
	"context"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/settingsops"
)

// reconcileStalwartExchange sets Stalwart's x:Exchange.enable from
// server_settings.mail_exchange_enabled once per panel process, and again
// whenever the switch changes or a call failed. So a fresh install, an update,
// a failed save and an Exchange turned on by hand in Stalwart all converge on
// the panel's value (off by default). The mail vhost pass renders the
// matching routes.
func (r *Reconciler) reconcileStalwartExchange(ctx context.Context) {
	if r.agent == nil || r.serverSettings == nil {
		return
	}
	s, err := r.settingsGet(ctx)
	if err != nil || s == nil || !s.MailEnabled {
		return
	}
	want := fmt.Sprint(s.MailExchangeEnabled)
	if r.exchangeApplied == want {
		return
	}
	call := settingsops.ExchangeApplyCall(s)
	callCtx, cancel := context.WithTimeout(ctx, call.Timeout)
	defer cancel()
	if _, err := r.agent.Call(callCtx, call.Method, call.Params); err != nil {
		if r.exchangeLastErr != err.Error() {
			r.log.Warn("stalwart exchange: apply failed, will retry next tick", "enabled", s.MailExchangeEnabled, "error", err)
		}
		r.exchangeLastErr = err.Error()
		return
	}
	r.exchangeApplied, r.exchangeLastErr = want, ""
}
