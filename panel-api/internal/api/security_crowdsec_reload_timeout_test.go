package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// deadlineAgent records how far away the context deadline of each call was.
type deadlineAgent struct {
	*agent.MockClient
	mu    sync.Mutex
	left  map[string]time.Duration
	noDdl map[string]bool
}

func newDeadlineAgent(m *agent.MockClient) *deadlineAgent {
	return &deadlineAgent{MockClient: m, left: map[string]time.Duration{}, noDdl: map[string]bool{}}
}

func (d *deadlineAgent) Call(ctx context.Context, command string, params any) (json.RawMessage, error) {
	d.mu.Lock()
	if dl, ok := ctx.Deadline(); ok {
		d.left[command] = time.Until(dl)
	} else {
		d.noDdl[command] = true
	}
	d.mu.Unlock()
	return d.MockClient.Call(ctx, command, params)
}

// GH #2982: a verb that rewrites crowdsec config and reloads it needs a ceiling
// that outlasts a slow reload. At the old 10s ceiling the call failed while the
// agent's reload job kept going and loaded the new file, so the screen showed
// the old setting while the new one was live.
func TestCrowdsecReloadVerbs_GetTheLongCeiling(t *testing.T) {
	cases := []struct {
		name, method, path, body, verb string
		res                            any
	}{
		{"geoblock", http.MethodPut, "/api/v1/admin/security/crowdsec/appsec/geoblock",
			`{"mode":"allow","countries":["IL"]}`, "security.crowdsec.appsec.geoblock.set",
			map[string]any{"mode": "allow", "countries": []string{"IL"}}},
		{"country_exempt", http.MethodPut, "/api/v1/admin/security/crowdsec/country-exemption",
			`{"countries":["IL"]}`, "security.crowdsec.country_exempt.set",
			map[string]any{"countries": []string{"IL"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := newDeadlineAgent(agent.NewMockClient().On(tc.verb, tc.res))
			repo := &mockServerSettingsRepo{getResult: &models.ServerSettings{}}
			r := countryExemptRouter(t, mock, repo)

			req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			mock.mu.Lock()
			defer mock.mu.Unlock()
			require.False(t, mock.noDdl[tc.verb], "call had no deadline")
			assert.GreaterOrEqual(t, mock.left[tc.verb], 100*time.Second,
				"%s must be allowed to wait for a slow crowdsec reload", tc.verb)
		})
	}
}
