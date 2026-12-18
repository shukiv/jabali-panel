package settingsops

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestChangedFields(t *testing.T) {
	t.Run("boolean switch", func(t *testing.T) {
		before := &models.ServerSettings{}
		after := &models.ServerSettings{AutomationApiPublicEnabled: true}
		fields, switches := ChangedFields(before, after)
		if !containsField(fields, "automation_api_public_enabled") || switches["automation_api_public_enabled"] != true {
			t.Fatalf("fields=%v switches=%v", fields, switches)
		}
	})

	t.Run("secret is name only", func(t *testing.T) {
		before := &models.ServerSettings{CrowdSecCaptchaSecretKey: "old-s3cret"}
		after := &models.ServerSettings{CrowdSecCaptchaSecretKey: "new-s3cret"}
		fields, switches := ChangedFields(before, after)
		if !containsField(fields, "crowdsec_captcha_secret_key") {
			t.Fatalf("fields=%v", fields)
		}
		if _, ok := switches["crowdsec_captcha_secret_key"]; ok {
			t.Fatalf("secret appeared in switches: %v", switches)
		}
		meta, err := json.Marshal(map[string]any{"fields": fields, "switches": switches})
		if err != nil || strings.Contains(string(meta), "old-s3cret") || strings.Contains(string(meta), "new-s3cret") {
			t.Fatalf("unsafe meta %s (err=%v)", meta, err)
		}
	})

	t.Run("no changes", func(t *testing.T) {
		fields, switches := ChangedFields(&models.ServerSettings{}, &models.ServerSettings{})
		if len(fields) != 0 || len(switches) != 0 {
			t.Fatalf("fields=%v switches=%v", fields, switches)
		}
	})

	t.Run("updated timestamp ignored", func(t *testing.T) {
		before, after := &models.ServerSettings{}, &models.ServerSettings{}
		after.UpdatedAt = time.Now()
		fields, switches := ChangedFields(before, after)
		if len(fields) != 0 || len(switches) != 0 {
			t.Fatalf("fields=%v switches=%v", fields, switches)
		}
	})

	t.Run("ordinary string is name only", func(t *testing.T) {
		before := &models.ServerSettings{Hostname: "old-host.example"}
		after := &models.ServerSettings{Hostname: "new-host.example"}
		fields, switches := ChangedFields(before, after)
		if !containsField(fields, "hostname") || len(switches) != 0 {
			t.Fatalf("fields=%v switches=%v", fields, switches)
		}
		meta, err := json.Marshal(map[string]any{"fields": fields, "switches": switches})
		if err != nil || strings.Contains(string(meta), "old-host.example") || strings.Contains(string(meta), "new-host.example") {
			t.Fatalf("meta contains values: %s (err=%v)", meta, err)
		}
	})
}

func containsField(fields []string, name string) bool {
	for _, field := range fields {
		if field == name {
			return true
		}
	}
	return false
}
