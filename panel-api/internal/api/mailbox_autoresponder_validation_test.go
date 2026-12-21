package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type autoresponderValidationMailboxes struct{ repository.MailboxRepository }

func (autoresponderValidationMailboxes) FindByID(context.Context, string) (*models.Mailbox, error) {
	return &models.Mailbox{ID: "mb1", DomainID: "d1", LocalPart: "user"}, nil
}

type autoresponderValidationDomains struct{ repository.DomainRepository }

func (autoresponderValidationDomains) FindByID(context.Context, string) (*models.Domain, error) {
	return &models.Domain{ID: "d1", Name: "example.com", UserID: "u1"}, nil
}

type autoresponderValidationRepo struct {
	repository.EmailAutoresponderRepository
	updates int
}

func (r *autoresponderValidationRepo) Update(context.Context, *models.EmailAutoresponder) error {
	r.updates++
	return nil
}

type autoresponderValidationAgent struct{ calls int }

func (a *autoresponderValidationAgent) Call(context.Context, string, any) (json.RawMessage, error) {
	a.calls++
	return nil, nil
}

var _ agent.AgentInterface = (*autoresponderValidationAgent)(nil)

func TestMailboxAutoresponderPutRejectsSubjectLineBreak(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "u1"})
		c.Next()
	})
	repo := &autoresponderValidationRepo{}
	ag := &autoresponderValidationAgent{}
	RegisterMailboxAutoresponderRoutes(v1, MailboxAutoresponderHandlerConfig{
		Mailboxes: autoresponderValidationMailboxes{}, Domains: autoresponderValidationDomains{},
		Autoresponders: repo, Agent: ag,
	})
	w := doJSON(t, r, http.MethodPut, "/api/v1/mailboxes/mb1/autoresponder", map[string]any{
		"enabled": true, "subject": "a\nb", "text_body": "away",
	})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Zero(t, repo.updates, "invalid subject must not be stored")
	require.Zero(t, ag.calls, "invalid subject must not call the agent")
}
