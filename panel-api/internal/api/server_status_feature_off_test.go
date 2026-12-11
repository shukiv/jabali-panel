package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// statusSettingsRepo serves one settings row (or an error); the embedded nil
// interface supplies the rest.
type statusSettingsRepo struct {
	repository.ServerSettingsRepository
	s   *models.ServerSettings
	err error
}

func (f *statusSettingsRepo) Get(context.Context) (*models.ServerSettings, error) {
	return f.s, f.err
}

// A failed unit whose feature an administrator turned off raises no service
// alert: turning mail or webmail off left a crashed jabali-webmail as a
// permanent critical banner. A failed unit of a feature that is on still
// alerts, and so does every unit when the settings can't be read.
func TestServerStatus_NoServiceAlertForFeatureTurnedOff(t *testing.T) {
	cases := []struct {
		name     string
		settings *statusSettingsRepo
		webmail  bool // want the jabali-webmail alert
	}{
		{"mail off", &statusSettingsRepo{s: &models.ServerSettings{MailEnabled: false, WebmailEnabled: true, DNSEnabled: true}}, false},
		{"webmail off", &statusSettingsRepo{s: &models.ServerSettings{MailEnabled: true, WebmailEnabled: false, DNSEnabled: true}}, false},
		{"mail and webmail on", &statusSettingsRepo{s: &models.ServerSettings{MailEnabled: true, WebmailEnabled: true, DNSEnabled: true}}, true},
		{"settings unreadable", &statusSettingsRepo{err: errors.New("db down")}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := agent.NewMockClient().
				On("system.service_details", map[string]any{
					"services": []map[string]any{
						{"unit": "jabali-webmail.service", "active": "failed", "load_state": "loaded", "unit_file_state": "disabled"},
						{"unit": "mariadb.service", "active": "failed", "load_state": "loaded", "unit_file_state": "enabled"},
					},
				})
			gin.SetMode(gin.TestMode)
			r := gin.New()
			v1 := r.Group("/api/v1")
			v1.Use(injectAdminClaims(true))
			api.RegisterAdminServerStatusRoutes(v1, api.AdminServerStatusHandlerConfig{Agent: mock, ServerSettings: tc.settings})

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/server-status?view=health", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			var env api.ServerStatusEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			got := map[string]bool{}
			for _, a := range env.Alerts {
				if a.Kind == "service" {
					got[a.Detail] = true
				}
			}
			if got["jabali-webmail.service is failed"] != tc.webmail {
				t.Errorf("jabali-webmail failed alert = %v, want %v (alerts %+v)", !tc.webmail, tc.webmail, env.Alerts)
			}
			if !got["mariadb.service is failed"] {
				t.Errorf("mariadb failed alert missing: core units always alert (alerts %+v)", env.Alerts)
			}
		})
	}
}
