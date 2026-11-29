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
)

type fakeSchedules struct {
	rows []models.BackupSchedule
	err  error
}

func (f fakeSchedules) List(context.Context) ([]models.BackupSchedule, error) { return f.rows, f.err }

type fakeDests struct {
	rows []models.BackupDestination
	err  error
}

func (f fakeDests) ListEnabled(context.Context) ([]models.BackupDestination, error) {
	return f.rows, f.err
}

func backupAlerts(t *testing.T, s fakeSchedules, d fakeDests, view string) []api.ServerStatusAlert {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(injectAdminClaims(true))
	api.RegisterAdminServerStatusRoutes(v1, api.AdminServerStatusHandlerConfig{
		Agent:              agent.NewMockClient(),
		BackupSchedules:    s,
		BackupDestinations: d,
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/server-status"+view, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var env struct {
		Alerts []api.ServerStatusAlert `json:"alerts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	var out []api.ServerStatusAlert
	for _, a := range env.Alerts {
		if a.Kind == "backup" {
			out = append(out, a)
		}
	}
	return out
}

// A server that takes no backups says so on the dashboard and in the header
// badge (?view=health); one with an enabled schedule and destination doesn't.
func TestServerStatus_WarnsWhenNoBackupsAreScheduled(t *testing.T) {
	on := models.BackupSchedule{ID: "s1", Enabled: true}
	off := models.BackupSchedule{ID: "s2", Enabled: false}
	dest := models.BackupDestination{ID: "d1"}
	for _, tc := range []struct {
		name  string
		s     fakeSchedules
		d     fakeDests
		alert bool
	}{
		{"nothing set up", fakeSchedules{}, fakeDests{}, true},
		{"destination but no schedule", fakeSchedules{}, fakeDests{rows: []models.BackupDestination{dest}}, true},
		{"only a disabled schedule", fakeSchedules{rows: []models.BackupSchedule{off}}, fakeDests{rows: []models.BackupDestination{dest}}, true},
		{"schedule but no enabled destination", fakeSchedules{rows: []models.BackupSchedule{on}}, fakeDests{}, true},
		{"schedule and destination", fakeSchedules{rows: []models.BackupSchedule{off, on}}, fakeDests{rows: []models.BackupDestination{dest}}, false},
		{"schedules unreadable", fakeSchedules{err: errors.New("db down")}, fakeDests{}, false},
		{"destinations unreadable", fakeSchedules{}, fakeDests{err: errors.New("db down")}, false},
	} {
		for _, view := range []string{"", "?view=health"} {
			got := backupAlerts(t, tc.s, tc.d, view)
			if tc.alert && (len(got) != 1 || got[0].Level != "warning") {
				t.Errorf("%s %s: want one warning, got %+v", tc.name, view, got)
			}
			if !tc.alert && len(got) != 0 {
				t.Errorf("%s %s: want no backup alert, got %+v", tc.name, view, got)
			}
		}
	}
}
