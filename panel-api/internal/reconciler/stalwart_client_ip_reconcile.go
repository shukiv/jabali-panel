package reconciler

import (
	"context"
	"encoding/json"
)

// reconcileStalwartClientIP has the agent switch Stalwart to the client address
// nginx writes in X-Forwarded-For (mail.client_ip.ensure), on a mail-enabled
// server, once per process until it is done. It runs right after the mail
// vhost pass: the agent switches only once no enabled nginx file proxies to
// Stalwart without overwriting that header, and that pass is what rewrites
// the vhosts an older agent left. Until then the verb reports the files and
// this retries on the next tick. "Done" includes a Stalwart that has no such
// setting (0.16); "skipped" (Stalwart not answering) is not done.
func (r *Reconciler) reconcileStalwartClientIP(ctx context.Context) {
	if r.agent == nil || r.serverSettings == nil || r.clientIPConverged {
		return
	}
	s, err := r.settingsGet(ctx)
	if err != nil || s == nil || !s.MailEnabled {
		return
	}
	raw, err := r.agent.Call(ctx, "mail.client_ip.ensure", map[string]any{})
	if err != nil {
		r.log.Warn("stalwart client address: ensure failed, will retry next tick", "error", err)
		return
	}
	var resp struct {
		ClientIPSource string   `json:"client_ip_source"`
		Changed        bool     `json:"changed"`
		Unsafe         []string `json:"unsafe"`
		Skipped        bool     `json:"skipped"`
		Unsupported    bool     `json:"unsupported"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		r.log.Warn("stalwart client address: unreadable reply, will retry next tick", "error", err)
		return
	}
	switch {
	case resp.Skipped:
		r.log.Debug("stalwart client address: Stalwart not reachable yet, retrying next tick")
		return
	case len(resp.Unsafe) > 0 && resp.Changed:
		r.log.Warn("stalwart client address: back to the peer address, nginx files pass the client's X-Forwarded-For",
			"files", resp.Unsafe)
		return
	case len(resp.Unsafe) > 0:
		r.log.Debug("stalwart client address: nginx files still pass the client's X-Forwarded-For, retrying next tick",
			"files", resp.Unsafe)
		return
	}
	r.clientIPConverged = true
	if resp.Changed {
		r.log.Info("stalwart now sees the client address nginx forwards", "client_ip_source", resp.ClientIPSource)
	}
}
