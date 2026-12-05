package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type countingMailVhosts struct{ runs atomic.Int32 }

func (c *countingMailVhosts) ReconcileWebmailVhosts(context.Context) { c.runs.Add(1) }

func exchangeRouter(repo *mockServerSettingsRepo, a agent.AgentInterface, vhosts MailVhostReconciler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "test-admin", IsAdmin: true})
		c.Next()
	})
	RegisterServerSettingsRoutes(v1, ServerSettingsHandlerConfig{Repo: repo, Agent: a, Log: slog.Default(), MailVhosts: vhosts})
	return r
}

func patchExchange(t *testing.T, r *gin.Engine, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/settings", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func exchangeCalls(m *agent.MockClient) []map[string]any {
	var out []map[string]any
	for _, c := range m.Calls() {
		if c.Command == "mail.exchange.apply" {
			var p map[string]any
			_ = json.Unmarshal(c.Params, &p)
			out = append(out, p)
		}
	}
	return out
}

// Turning Exchange on sets Stalwart at once and re-renders every mail vhost;
// off does both too.
func TestServerSettingsPatch_Exchange(t *testing.T) {
	for _, on := range []bool{true, false} {
		repo := &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, SSHPort: 22, MailExchangeEnabled: !on}}
		a := agent.NewMockClient()
		a.On("mail.exchange.apply", map[string]any{"enabled": on, "changed": true})
		vh := &countingMailVhosts{}
		rec := patchExchange(t, exchangeRouter(repo, a, vh), map[string]any{"mail_exchange_enabled": on})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, []map[string]any{{"enabled": on}}, exchangeCalls(a))
		require.Eventually(t, func() bool { return vh.runs.Load() == 1 }, 2*time.Second, 5*time.Millisecond,
			"the mail vhosts were not re-rendered")
		var got models.ServerSettings
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, on, got.MailExchangeEnabled)
	}
}

func TestServerSettingsPatch_ExchangeUnchangedCallsNothing(t *testing.T) {
	repo := &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, SSHPort: 22, MailExchangeEnabled: true}}
	a := agent.NewMockClient()
	vh := &countingMailVhosts{}
	rec := patchExchange(t, exchangeRouter(repo, a, vh), map[string]any{"mail_exchange_enabled": true})
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, exchangeCalls(a))
	time.Sleep(20 * time.Millisecond)
	require.Zero(t, vh.runs.Load())
}

// A Stalwart that refuses the enable answers 500 with why, and the switch is
// saved back off.
func TestServerSettingsPatch_ExchangeAgentFailure(t *testing.T) {
	repo := &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, SSHPort: 22}}
	a := agent.NewMockClient()
	a.OnError("mail.exchange.apply", errors.New("this Stalwart has no Exchange support"))
	vh := &countingMailVhosts{}
	rec := patchExchange(t, exchangeRouter(repo, a, vh), map[string]any{"mail_exchange_enabled": true})
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Contains(t, rec.Body.String(), "exchange_apply_failed")
	require.Contains(t, rec.Body.String(), "no Exchange support")
	require.False(t, repo.getResult.MailExchangeEnabled, "a failed enable must leave the switch off")
	require.Eventually(t, func() bool { return vh.runs.Load() == 1 }, 2*time.Second, 5*time.Millisecond)
}
