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
	rows = append(rows, fitRows("large", "l", 20)...)
	rows = append(rows, fitRows("medium", "m", 14)...)
	rows = append(rows, fitRows("small", "s", 3)...)
	if agentwire.WebmailBrandingLineSize(AgentDomains(rows)) <= agentwire.WebmailBrandingEnvBudget {
		t.Fatal("setup: the rows fit")
	}
	domains, dropped := FitAgentDomains(rows)
	if len(dropped) != 1 || dropped[0].UserID != "large" || dropped[0].Domains != 20 {
		t.Fatalf("dropped = %+v, want only the large account", dropped)
	}
	// The line that is sent still binds the alias of a domain without an entry.
	if line, err := agentwire.WebmailBrandingEnvLine(domains); err != nil || !strings.Contains(line, `{\"host\":\"*.jabali.invalid\",\"loginServerId\":\"jabali\"}`) {
		t.Fatalf("no wildcard entry once an account is left out (%v)", err)
	}
	if len(domains) != 17 {
		t.Fatalf("kept %d entries, want 17", len(domains))
	}
	if agentwire.WebmailBrandingLineSize(domains) > agentwire.WebmailBrandingEnvBudget {
		t.Fatal("what is kept is still over the budget")
	}
	// Fitting rows are untouched.
	if d, dr := FitAgentDomains(rows[34:]); len(d) != 3 || len(dr) != 0 {
		t.Fatalf("fitting rows: %d kept, %v dropped", len(d), dr)
	}
}
