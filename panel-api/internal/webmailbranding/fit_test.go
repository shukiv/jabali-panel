package webmailbranding

import (
	"fmt"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func fitRows(owner, prefix string, n int) []repository.WebmailBrandingRow {
	link := "https://customer.example/" + strings.Repeat("p", 480)
	var rows []repository.WebmailBrandingRow
	for i := 0; i < n; i++ {
		rows = append(rows, repository.WebmailBrandingRow{
			DomainWebmailBranding: models.DomainWebmailBranding{
				DomainID: fmt.Sprintf("%s-%d", prefix, i), AppName: "A", CompanyName: strings.Repeat("c", 128),
				WebsiteURL: link, PrivacyURL: link, ImprintURL: link,
			},
			DomainName: fmt.Sprintf("%s%d.com", prefix, i), UserID: owner, Applies: true,
		})
	}
	return rows
}

// Whole accounts are left out, the largest first, only as many as it takes:
// with a small, a medium and a large account over the budget, the large one
// goes and the other two stay.
func TestFitAgentDomains_LargestAccountFirstUntilItFits(t *testing.T) {
	var rows []repository.WebmailBrandingRow
	rows = append(rows, fitRows("large", "l", 40)...)
	rows = append(rows, fitRows("medium", "m", 30)...)
	rows = append(rows, fitRows("small", "s", 5)...)
	if agentwire.WebmailBrandingLineSize(AgentDomains(rows)) <= agentwire.WebmailBrandingEnvBudget {
		t.Fatal("setup: the rows fit")
	}
	domains, dropped := FitAgentDomains(rows)
	if len(dropped) != 1 || dropped[0].UserID != "large" || dropped[0].Domains != 40 {
		t.Fatalf("dropped = %+v, want only the large account", dropped)
	}
	if len(domains) != 35 {
		t.Fatalf("kept %d entries, want 35", len(domains))
	}
	if agentwire.WebmailBrandingLineSize(domains) > agentwire.WebmailBrandingEnvBudget {
		t.Fatal("what is kept is still over the budget")
	}
	// Fitting rows are untouched.
	if d, dr := FitAgentDomains(rows[70:]); len(d) != 5 || len(dr) != 0 {
		t.Fatalf("fitting rows: %d kept, %v dropped", len(d), dr)
	}
}
