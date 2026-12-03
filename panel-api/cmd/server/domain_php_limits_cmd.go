// domain_php_limits_cmd.go — GH #2680 CLI parity for the admin per-domain PHP
// site cap. Mirrors PUT /admin/domains/:id/php-limits: a direct DB write, then
// the bound pool is marked pending so the reconciler re-renders it.

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// domainPHPLimitsSubcommands returns the `domain php-limits` group.
func domainPHPLimitsSubcommands() []*cobra.Command {
	cmd := &cobra.Command{
		Use:   "php-limits",
		Short: "Admin: per-domain PHP limits (site worker cap)",
	}
	cmd.AddCommand(newDomainPHPLimitsSetCmd(false), newDomainPHPLimitsSetCmd(true))
	return []*cobra.Command{cmd}
}

func newDomainPHPLimitsSetCmd(clear bool) *cobra.Command {
	var maxChildren uint32
	use := "set-max-children <domain-name-or-id> --max-children N"
	short := "Set this domain's PHP workers (1 to the admin cap)"
	if clear {
		use = "clear-max-children <domain-name-or-id>"
		short = "Clear this domain's PHP worker override (back to the package value, then the default)"
	}
	cmd := &cobra.Command{
		Use:     use,
		Short:   short,
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			var value *uint32
			if !clear {
				if maxChildren < 1 || maxChildren > phppoolops.AdminMaxChildrenCap {
					return fmt.Errorf("--max-children must be 1 to %d", phppoolops.AdminMaxChildrenCap)
				}
				value = &maxChildren
			}
			dom, err := resolveDomainSpec(ctx, domainRepoFromDB(), args[0])
			if err != nil {
				return err
			}
			if err := domainRepoFromDB().SetPHPMaxChildren(ctx, dom.ID, value); err != nil {
				cliAuditErr(ctx, "domain.php_limits.set", "domain", dom.Name, &dom.UserID)
				return fmt.Errorf("save domain limit: %w", err)
			}
			cliAuditOK(ctx, "domain.php_limits.set", "domain", dom.Name, &dom.UserID)
			// The site section lives in the bound pool's file: mark that pool pending
			// so the reconciler re-renders it (the CLI runs no reconciler).
			pools := repository.NewPHPPoolRepository(sharedDB)
			pool, perr := boundOrDefaultPool(ctx, pools, dom)
			if perr != nil {
				return fmt.Errorf("saved, but the pool was not marked pending: %w", perr)
			}
			if pool != nil {
				if err := pools.SetStatus(ctx, pool.ID, "pending", nil); err != nil {
					return fmt.Errorf("saved, but mark pool pending: %w", err)
				}
			}
			if value == nil {
				fmt.Printf("%s: PHP worker override cleared; the reconciler re-renders the pool within ~60s\n", dom.Name)
			} else {
				fmt.Printf("%s: PHP workers set to %d; the reconciler re-renders the pool within ~60s\n", dom.Name, *value)
			}
			return nil
		},
	}
	if !clear {
		cmd.Flags().Uint32Var(&maxChildren, "max-children", 0, fmt.Sprintf("PHP workers for this domain's site (1 to %d)", phppoolops.AdminMaxChildrenCap))
		_ = cmd.MarkFlagRequired("max-children")
	}
	return cmd
}

// boundOrDefaultPool is the pool that serves dom: its bound pool, else the
// owner's default. nil when the owner has none.
func boundOrDefaultPool(ctx context.Context, pools repository.PHPPoolRepository, dom *models.Domain) (*models.PHPPool, error) {
	if dom.PHPPoolID != nil && *dom.PHPPoolID != "" {
		return pools.FindByID(ctx, *dom.PHPPoolID)
	}
	pool, err := pools.FindByUserID(ctx, dom.UserID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, nil
	}
	return pool, err
}
