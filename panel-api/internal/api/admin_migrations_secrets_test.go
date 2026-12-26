package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type secretsJobs struct{ *fakeIMAPJobs }

func (s secretsJobs) FindByID(_ context.Context, id string) (*models.MigrationJob, error) {
	if j, ok := s.byID[id]; ok {
		return j, nil
	}
	return nil, repository.ErrNotFound
}

type secretsAgent struct{ calls int }

func (a *secretsAgent) Call(context.Context, string, any) (json.RawMessage, error) {
	a.calls++
	return json.RawMessage("{}"), nil
}

// A credential with a line break or NUL is refused before the agent is called.
func TestAdminMigration_UploadSecretsRefusesControlChars(t *testing.T) {
	for _, body := range []string{
		`{"ssh_password":"a\nb"}`, `{"ssh_password":"a\rb"}`, `{"ssh_password":"a\u0000b"}`,
		`{"plugin_token":"a\nb"}`, `{"plugin_token":"a\rb"}`, `{"plugin_token":"a\u0000b"}`,
	} {
		jobs := newFakeIMAPJobs()
		jobs.byID["JOBA"] = &models.MigrationJob{ID: "JOBA", State: "validating"}
		ag := &secretsAgent{}
		h := &adminMigrationsHandler{cfg: AdminMigrationsHandlerConfig{Jobs: secretsJobs{jobs}, Agent: ag}}

		c, w := ctxAs("", body, "JOBA")
		gin.SetMode(gin.TestMode)
		h.uploadSecrets(c)

		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: code=%d, want 400", body, w.Code)
		}
		if ag.calls != 0 {
			t.Errorf("%s: agent was called", body)
		}
	}
}
