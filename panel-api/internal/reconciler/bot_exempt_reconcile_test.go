package reconciler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2328: each path row applies to the domain and www.<domain>, and a row
// whose domain is gone is not written.
func TestBotPathExclusionsFor(t *testing.T) {
	domains := []models.Domain{
		{ID: "d1", Name: "Shop.example"},
		{ID: "d2", Name: "api.example"},
	}
	rows := []models.BotChallengeExclusion{
		{DomainID: "d2", PathPrefix: "/hook", Methods: "POST"},
		{DomainID: "gone", PathPrefix: "/x"},
		{DomainID: "d1", PathPrefix: "/feed"},
	}
	got := botPathExclusionsFor(domains, rows)
	want := []appseccfg.BotPathExclusion{
		{Host: "api.example", PathPrefix: "/hook", Methods: []string{"POST"}},
		{Host: "www.api.example", PathPrefix: "/hook", Methods: []string{"POST"}},
		{Host: "shop.example", PathPrefix: "/feed"},
		{Host: "www.shop.example", PathPrefix: "/feed"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("botPathExclusionsFor =\n%+v\nwant\n%+v", got, want)
	}
	if got := botPathExclusionsFor(domains, nil); got == nil || len(got) != 0 {
		t.Fatalf("no rows: got %#v, want an empty, non-nil list (the state file is emptied)", got)
	}
}

type fakeBotExemptAgent struct {
	calls []map[string]any
}

func (f *fakeBotExemptAgent) Call(_ context.Context, method string, params interface{}) (json.RawMessage, error) {
	if method != "security.crowdsec.appsec.botdetection.refresh_exempt" {
		return nil, fmt.Errorf("unexpected agent call %s", method)
	}
	m, _ := params.(map[string]any)
	f.calls = append(f.calls, m)
	return json.RawMessage(`{"mode":"balanced","reloaded":false}`), nil
}

// The per-pass refresh carries the bot challenge page: the admin's page, or
// the built-in one when the row is missing or empty. It is sent on every
// pass (the agent writes on a diff), and never while detection is off.
func TestRefreshBotExempt_SendsChallengePage(t *testing.T) {
	builtin := repository.DefaultPageTemplateBody(models.PageTemplateBotChallenge)
	if builtin == "" {
		t.Fatal("no built-in bot challenge page")
	}
	const custom = "<html><body><h1>mine</h1>{{.CrowdsecChallenge}}</body></html>"
	cases := []struct {
		name string
		repo repository.PageTemplateRepository
		want string
	}{
		{"row content", &fakePageTplRepo{rows: map[string]string{models.PageTemplateBotChallenge: custom}}, custom},
		{"empty row", &fakePageTplRepo{rows: map[string]string{models.PageTemplateBotChallenge: ""}}, builtin},
		{"missing row", &fakePageTplRepo{rows: map[string]string{}}, builtin},
		{"no repository", nil, builtin},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			agent := &fakeBotExemptAgent{}
			srv := &models.ServerSettings{AppSecBotDetection: "balanced"}
			r := &Reconciler{
				serverSettings: &fakeSettingsRepo{srv: srv},
				agent:          agent,
				log:            slog.New(slog.DiscardHandler),
			}
			if c.repo != nil {
				r.pageTemplates = c.repo
			}
			ctx := context.Background()
			r.refreshBotExempt(ctx)
			r.refreshBotExempt(ctx)
			if len(agent.calls) != 2 {
				t.Fatalf("calls = %d, want one per pass (2)", len(agent.calls))
			}
			for i, call := range agent.calls {
				if got, ok := call["challenge_page"].(string); !ok || got != c.want {
					t.Fatalf("call %d: challenge_page = %.60q (string: %v), want %.60q", i, got, ok, c.want)
				}
			}

			srv.AppSecBotDetection = "off"
			r.refreshBotExempt(ctx)
			if len(agent.calls) != 2 {
				t.Fatal("the agent was called while bot detection is off")
			}
		})
	}
}

type failingPageTplRepo struct{ *fakePageTplRepo }

func (failingPageTplRepo) Get(context.Context, string) (*models.PageTemplate, error) {
	return nil, fmt.Errorf("database is gone")
}

// A failed read of the row is not a missing row: the call goes out without a
// page, so the agent keeps the page it has instead of the built-in one.
func TestRefreshBotExempt_ReadErrorSendsNoPage(t *testing.T) {
	agent := &fakeBotExemptAgent{}
	r := &Reconciler{
		serverSettings: &fakeSettingsRepo{srv: &models.ServerSettings{AppSecBotDetection: "balanced"}},
		pageTemplates:  failingPageTplRepo{},
		agent:          agent,
		log:            slog.New(slog.DiscardHandler),
	}
	r.refreshBotExempt(context.Background())
	if len(agent.calls) != 1 {
		t.Fatalf("calls = %d, want 1: the exemptions are still refreshed", len(agent.calls))
	}
	if _, ok := agent.calls[0]["challenge_page"]; ok {
		t.Fatal("a page was sent though the row could not be read")
	}
}
