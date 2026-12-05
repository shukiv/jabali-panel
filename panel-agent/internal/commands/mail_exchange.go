package commands

import (
	"context"
	"encoding/json"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// mail.exchange.apply {enabled} sets Stalwart's x:Exchange.enable, the
// server-wide Exchange switch (Server Settings -> Mail): MAPI over HTTP, EWS,
// ActiveSync, the offline address book and Exchange autodiscover. The mail
// vhosts route those paths only while the panel's switch is on, so turning
// it off closes both doors. Idempotent: no write, no reload when Stalwart
// already matches. The reply reports the state in force afterwards.

type mailExchangeApplyParams struct {
	Enabled *bool `json:"enabled"`
}

type mailExchangeApplyResponse struct {
	Enabled bool `json:"enabled"`
	Changed bool `json:"changed"`
}

func mailExchangeApplyHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p mailExchangeApplyParams
	if len(params) == 0 || json.Unmarshal(params, &p) != nil || p.Enabled == nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "enabled (true or false) is required"}
	}
	want := *p.Enabled
	cur, err := stalwartSingleton(ctx, "x:Exchange")
	if err != nil {
		return nil, err
	}
	var enabled bool
	raw, ok := cur["enable"]
	if !ok || json.Unmarshal(raw, &enabled) != nil {
		if !want { // a Stalwart without Exchange has nothing to turn off
			return mailExchangeApplyResponse{}, nil
		}
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition,
			Message: "this Stalwart has no Exchange support (Stalwart 1.2 or later is needed)"}
	}
	if enabled == want {
		return mailExchangeApplyResponse{Enabled: want}, nil
	}
	if err := updateStalwartSingleton(ctx, "x:Exchange", map[string]any{"enable": want}); err != nil {
		return nil, err
	}
	return mailExchangeApplyResponse{Enabled: want, Changed: true}, nil
}

func init() {
	Default.Register("mail.exchange.apply", mailExchangeApplyHandler)
}
