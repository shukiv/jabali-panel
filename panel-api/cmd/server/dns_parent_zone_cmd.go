package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dnsparent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// GH #2846: `jabali dns parent-zone` shows or sets whether a subdomain's DNS
// records are published in its parent's zone. The server default is the
// dns_subdomain_in_parent_zone key of `jabali settings set`. Like the record
// commands it writes the DB; the reconciler moves the zone on its next tick.

// dnsParentZoneDeps are the stores the CLI reads from the database.
func dnsParentZoneDeps(serverDefault bool) dnsparent.Deps {
	return dnsparent.Deps{
		Domains:         domainRepoFromDB(),
		Zones:           dnsZoneRepoFromDB(),
		Records:         dnsRecordRepoFromDB(),
		DefaultInParent: func(context.Context) (bool, error) { return serverDefault, nil },
	}
}

func serverDefaultInParent(ctx context.Context) (bool, error) {
	srv, err := repository.NewServerSettingsRepository(sharedDB).Get(ctx)
	if err != nil {
		return false, fmt.Errorf("read server settings: %w", err)
	}
	return srv != nil && srv.DNSSubdomainInParentZone, nil
}

// dnsParentZoneSetter writes the per-domain setting.
type dnsParentZoneSetter interface {
	SetDNSInParentZone(ctx context.Context, id string, v *bool) error
}

// dnsParentZoneRun sets the domain's setting when setting is not empty
// (default|yes|no), then reports where its records are published.
func dnsParentZoneRun(ctx context.Context, deps dnsparent.Deps, w dnsParentZoneSetter, serverDefault bool, dom *models.Domain, setting string) (*dnsparent.Report, error) {
	if setting != "" {
		v, ok := dnsparent.ParseSetting(setting)
		if !ok {
			return nil, fmt.Errorf("invalid --set %q: use default, yes or no", setting)
		}
		if err := w.SetDNSInParentZone(ctx, dom.ID, v); err != nil {
			return nil, fmt.Errorf("save the setting: %w", err)
		}
		dom.DNSInParentZone = v
	}
	return dnsparent.Describe(ctx, deps, dom, serverDefault)
}

func newDNSParentZoneCmd() *cobra.Command {
	var set string
	cmd := &cobra.Command{
		Use:   "parent-zone <domain>",
		Short: "Show or set whether a subdomain's DNS records are published in its parent's zone",
		Long: "A subdomain hosted as its own domain can have its DNS records served from the\n" +
			"parent's zone instead of a zone of its own. The setting is default (follow the\n" +
			"server setting dns_subdomain_in_parent_zone), yes or no. The status is own_zone,\n" +
			"merged, or moving while the reconciler changes it; reason says why a domain keeps\n" +
			"its own zone.",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			dom, err := resolveDomainSpec(ctx, domainRepoFromDB(), args[0])
			if err != nil {
				return err
			}
			serverDefault, err := serverDefaultInParent(ctx)
			if err != nil {
				return err
			}
			rep, err := dnsParentZoneRun(ctx, dnsParentZoneDeps(serverDefault), domainRepoFromDB(), serverDefault, dom, set)
			if err != nil {
				return err
			}
			if set != "" {
				cliAuditOK(ctx, "dns.parent_zone.set", "domain", dom.ID, &dom.UserID)
			}
			if jsonOutput {
				return printJSON(rep)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "domain:         %s\n", dom.Name)
			fmt.Fprintf(out, "setting:        %s\n", rep.Setting)
			fmt.Fprintf(out, "server default: %t\n", rep.ServerDefault)
			fmt.Fprintf(out, "status:         %s\n", rep.Status)
			if rep.Parent != nil {
				fmt.Fprintf(out, "parent:         %s\n", *rep.Parent)
			}
			if rep.Reason != nil {
				fmt.Fprintf(out, "reason:         %s\n", *rep.Reason)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&set, "set", "", "set the setting: default, yes or no")
	return cmd
}

// refuseDNSSECInParentZone is the CLI twin of the API's 409: a signed zone
// must be a zone of its own.
func refuseDNSSECInParentZone(ctx context.Context, dom *models.Domain) error {
	z, err := dnsZoneRepoFromDB().FindByDomainID(ctx, dom.ID)
	if err == nil && z.PublishedInZoneID != nil {
		return fmt.Errorf("%s is published in its parent's zone: turn that off first (jabali dns parent-zone %s --set no)", dom.Name, dom.Name)
	}
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return err
	}
	serverDefault, err := serverDefaultInParent(ctx)
	if err != nil {
		return err
	}
	dec, err := dnsparent.Decide(ctx, dnsParentZoneDeps(serverDefault), dom)
	if err != nil {
		return err
	}
	if dec.Status == dnsparent.StatusMerged {
		return fmt.Errorf("%s would be published in its parent's zone: turn that off first (jabali dns parent-zone %s --set no)", dom.Name, dom.Name)
	}
	return nil
}
