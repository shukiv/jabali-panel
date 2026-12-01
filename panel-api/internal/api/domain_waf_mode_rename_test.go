package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/auth"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ginctx"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type renameWafDomains struct {
	repository.DomainRepository
	dom *models.Domain
}

func (d *renameWafDomains) FindByID(_ context.Context, id string) (*models.Domain, error) {
	if id != d.dom.ID {
		return nil, repository.ErrNotFound
	}
	return d.dom, nil
}
func (d *renameWafDomains) FindByName(context.Context, string) (*models.Domain, error) {
	return nil, repository.ErrNotFound
}
func (d *renameWafDomains) Rename(_ context.Context, _, newName, newDocRoot string) error {
	d.dom.Name, d.dom.DocRoot = newName, newDocRoot
	return nil
}

type renameWafUsers struct {
	repository.UserRepository
	user *models.User
}

func (u *renameWafUsers) FindByID(context.Context, string) (*models.User, error) {
	return u.user, nil
}

type renameWafSettings struct {
	repository.ServerSettingsRepository
}

func (renameWafSettings) Get(context.Context) (*models.ServerSettings, error) {
	return &models.ServerSettings{MailEnabled: false}, nil
}

// GH #2640(a): the detection-only flag lives on the row, so a rename carries it
// to the new name on the next apply and drops the old one.
func TestDomainRename_MovesWafDetectHosts(t *testing.T) {
	dom := &models.Domain{
		ID: "d1", Name: "old.example.com", UserID: "u1",
		DocRoot: "/home/alice/public_html/old.example.com", WafDetect: true,
	}
	modes := &wafModeTestModes{dom: dom}
	ag := agent.NewMockClient().
		On(appseccfg.OperatorApplyVerb, appseccfg.OperatorApplyResult{Changed: true}).
		On("domain.reown", map[string]any{"ok": true})
	deps := appsecops.Deps{Agent: ag, Exclusions: &wafExclStore{}, HostModes: modes}
	_, err := appsecops.Apply(context.Background(), deps)
	require.NoError(t, err)

	uname := "alice"
	h := &domainHandler{cfg: DomainHandlerConfig{
		Domains:        &renameWafDomains{dom: dom},
		Users:          &renameWafUsers{user: &models.User{ID: "u1", Username: &uname, LinuxUID: uint32Ptr(1001)}},
		Agent:          ag,
		ServerSettings: renameWafSettings{},
		AppSec:         deps,
	}}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ginctx.SetClaims(c, &auth.AccessClaims{UserID: "admin", IsAdmin: true})
		c.Next()
	})
	r.POST("/domains/:id/rename", h.rename)

	rec := doReq(t, r, http.MethodPost, "/domains/d1/rename", `{"name":"new.example.com"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var applied []string
	for _, c := range ag.Calls() {
		if c.Command == appseccfg.OperatorApplyVerb {
			applied = wafModeApplyHosts(t, c)
		}
	}
	require.ElementsMatch(t, []string{"new.example.com", "www.new.example.com"}, applied)
	require.NotContains(t, applied, "old.example.com")
	require.NotContains(t, applied, "www.old.example.com")
}

func uint32Ptr(v uint32) *uint32 { return &v }
