package cpanel

import (
	"context"
	"errors"
	"fmt"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// DomainGuards are the stores the import's domain name guards read. All three
// are required: domainops.CheckName reads a nil store as "no conflict", which
// would fail open, so the import refuses to run unless every one is wired.
type DomainGuards struct {
	Aliases      domainops.AliasHostnameFinder
	Settings     domainops.MailSettingsReader
	Containments repository.AccountContainmentRepository
}

// errGuardsUnwired is returned before anything is created.
var errGuardsUnwired = errors.New("domain name guards are not wired (aliases, settings and containment stores are required)")

func (g *DomainGuards) validate() error {
	if g == nil || g.Aliases == nil || g.Settings == nil || g.Containments == nil {
		return errGuardsUnwired
	}
	return nil
}

// checkImportDomain runs the create-time guards for one imported name before
// any vhost, row or zone exists. Names come from the backup, so the actor is
// non-admin (ADR-0170). The domain quota and owner-eligibility checks of
// domainops.Create are not applied here.
func checkImportDomain(ctx context.Context, domains repository.DomainRepository, g *DomainGuards,
	name, ownerID string) (reason string, err error) {
	if err := g.validate(); err != nil {
		return "unwired", err
	}
	deps := domainops.NameCheckDeps{Domains: domains, Aliases: g.Aliases, Settings: g.Settings}
	if err := containops.CheckSiteOnline(ctx, g.Containments, ownerID); err != nil {
		return "contained", err
	}
	if err := domainops.CheckName(ctx, deps, name, ownerID, false); err != nil {
		return "name_guard", err
	}
	return "", nil
}

// refusedEntry is the stable manifest line for a refused name.
func refusedEntry(reason, name string, err error) string {
	return fmt.Sprintf("domain_refused:%s:%s:%v", reason, name, err)
}
