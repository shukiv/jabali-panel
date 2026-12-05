package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type fakeExchangeAgent struct {
	calls []map[string]any
	fail  bool
}

func (f *fakeExchangeAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	if method != "mail.exchange.apply" {
		return nil, nil
	}
	f.calls = append(f.calls, params.(map[string]any))
	if f.fail {
		return nil, errors.New("stalwart down")
	}
	return json.RawMessage(`{"enabled":true}`), nil
}

// Start-up converges Stalwart on the saved switch, off included (an Exchange
// turned on by hand in Stalwart goes off); then only a change or a failure
// sends it again.
func TestReconcileStalwartExchange(t *testing.T) {
	a := &fakeExchangeAgent{fail: true}
	s := &models.ServerSettings{MailEnabled: true}
	r := &Reconciler{agent: a, serverSettings: &fakeSettingsRepo{srv: s}, log: slog.New(slog.DiscardHandler)}

	r.reconcileStalwartExchange(context.Background()) // fails
	a.fail = false
	r.reconcileStalwartExchange(context.Background()) // retried
	r.reconcileStalwartExchange(context.Background()) // done this process
	s.MailExchangeEnabled = true
	r.reconcileStalwartExchange(context.Background())
	r.reconcileStalwartExchange(context.Background())
	require.Len(t, a.calls, 3)
	assert.Equal(t, map[string]any{"enabled": false}, a.calls[0])
	assert.Equal(t, map[string]any{"enabled": false}, a.calls[1])
	assert.Equal(t, map[string]any{"enabled": true}, a.calls[2])
}

func TestReconcileStalwartExchange_NoMailNoCall(t *testing.T) {
	a := &fakeExchangeAgent{}
	r := &Reconciler{agent: a, serverSettings: &fakeSettingsRepo{srv: &models.ServerSettings{MailExchangeEnabled: true}},
		log: slog.New(slog.DiscardHandler)}
	r.reconcileStalwartExchange(context.Background())
	assert.Empty(t, a.calls)
}

// The switch reaches every mail vhost: it is in the params, so turning it on
// or off re-renders a vhost the ledger already holds.
func TestMailVhost_ExchangeSwitchReRenders(t *testing.T) {
	ag := &challengeAgent{}
	d := mailDomain()
	r, _ := newChallengeReconciler(t, ag, d, nil, &models.User{ID: "u1"})
	settings := r.serverSettings.(*fakeServerSettingsRepo).settings

	r.reconcileWebmailVhosts(context.Background())
	settings.MailExchangeEnabled = true
	r.reconcileWebmailVhosts(context.Background())
	r.reconcileWebmailVhosts(context.Background())
	settings.MailExchangeEnabled = false
	r.reconcileWebmailVhosts(context.Background())

	applies := ag.of("webmail.vhost_apply")
	require.Len(t, applies, 3)
	assert.NotContains(t, applies[0], "exchange")
	assert.Equal(t, true, applies[1]["exchange"])
	assert.NotContains(t, applies[2], "exchange")
}
