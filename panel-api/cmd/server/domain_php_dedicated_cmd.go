// domain_php_dedicated_cmd.go: GH #2680 phase 2 CLI for the admin dedicated PHP
// master of a domain. Mirrors GET/PUT /admin/domains/:id/php-dedicated through
// the same phppoolops rules: a DB write, then the bound pool is marked pending
// so the reconciler sweep starts or drains the master and moves the vhost.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// domainPHPDedicatedSubcommands returns the `domain php-dedicated` group.
func domainPHPDedicatedSubcommands() []*cobra.Command {
	cmd := &cobra.Command{
		Use:   "php-dedicated",
		Short: "Admin: dedicated PHP-FPM master per domain (own CPU cap)",
	}
	cmd.AddCommand(newDomainPHPDedicatedShowCmd(), newDomainPHPDedicatedSetCmd())
	return []*cobra.Command{cmd}
}

// dedicatedCLIDeps are the repositories the shared phppoolops rules read.
func dedicatedCLIDeps() phppoolops.ReconcileDeps {
	return phppoolops.ReconcileDeps{
		Users:          repository.NewUserRepository(sharedDB),
		Overrides:      repository.NewPHPPoolIniOverrideRepository(sharedDB),
		Pools:          repository.NewPHPPoolRepository(sharedDB),
		Packages:       repository.NewPackageRepository(sharedDB),
		Domains:        domainRepoFromDB(),
		LimitOverrides: repository.NewUserLimitOverrideRepository(sharedDB),
	}
}

func newDomainPHPDedicatedShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "show <domain-name-or-id>",
		Short:   "Show a domain's dedicated PHP master: state, CPU cap, workers left",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			dom, err := resolveDomainSpec(ctx, domainRepoFromDB(), args[0])
			if err != nil {
				return err
			}
			v, err := phppoolops.DedicatedViewOf(ctx, dedicatedCLIDeps(), *dom)
			if err != nil {
				return fmt.Errorf("resolve dedicated master: %w", err)
			}
			cpu := "default"
			if v.CPUQuotaPercent != nil {
				cpu = strconv.FormatUint(uint64(*v.CPUQuotaPercent), 10)
			}
			running := v.SocketPath != "" && fileExists(v.SocketPath)
			fmt.Printf("%s: dedicated=%t cpu=%s (default %d, max %d)\n", dom.Name, v.Enabled, cpu, v.CPUDefault, v.CPUMax)
			fmt.Printf("  accepted=%t workers_left=%d socket_ready=%t\n", v.Accepted, v.WorkersLeft, running)
			return nil
		},
	}
}

func newDomainPHPDedicatedSetCmd() *cobra.Command {
	var on, off, all bool
	var cpu string
	cmd := &cobra.Command{
		Use:   "set [<domain-name-or-id>] (--on | --off) [--cpu N|default] | set --all --off",
		Short: "Turn a domain's dedicated PHP master on or off, or set its CPU cap",
		Args: func(cmd *cobra.Command, args []string) error {
			if all {
				return cobra.NoArgs(cmd, args)
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			if on == off {
				return errors.New("pass exactly one of --on or --off")
			}
			if all && on {
				return errors.New("--all only goes with --off (the manual downgrade step)")
			}
			var cpuVal *uint32
			if cpu != "" && cpu != "default" {
				n, err := strconv.ParseUint(strings.TrimSpace(cpu), 10, 32)
				if err != nil {
					return fmt.Errorf("--cpu must be a whole number or default")
				}
				v := uint32(n)
				cpuVal = &v
			}
			cpuChanged := cmd.Flags().Changed("cpu")
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()
			if all {
				return setAllDedicatedOff(ctx)
			}
			dom, err := resolveDomainSpec(ctx, domainRepoFromDB(), args[0])
			if err != nil {
				return err
			}
			return setDedicated(ctx, dom, on, cpuVal, dedicatedCPUWrite(cpuChanged, cpuVal, dom.PHPCPUQuotaPercent))
		},
	}
	cmd.Flags().BoolVar(&on, "on", false, "turn the dedicated master on")
	cmd.Flags().BoolVar(&off, "off", false, "turn the dedicated master off (the section returns)")
	cmd.Flags().StringVar(&cpu, "cpu", "", "CPU cap in percent (1 to the account's CPU quota); default clears it; omitted keeps the current cap")
	cmd.Flags().BoolVar(&all, "all", false, "every dedicated domain (with --off only)")
	return cmd
}

// dedicatedCPUWrite is the cap the CLI stores. An omitted --cpu keeps the
// domain's current cap; --cpu default (cpuVal nil, changed) clears it; a number sets it.
func dedicatedCPUWrite(changed bool, cpuVal *uint32, current *uint32) *uint32 {
	if !changed {
		return current
	}
	return cpuVal
}

// setDedicated applies one domain's change: the shared rules on the value the
// user passed (cpuVal), the DB write of write, the audit, then the pool is
// marked pending for the sweep.
func setDedicated(ctx context.Context, dom *models.Domain, enabled bool, cpuVal, write *uint32) error {
	deps := dedicatedCLIDeps()
	rej, err := phppoolops.CheckDedicated(ctx, deps, *dom, enabled, cpuVal)
	if err != nil {
		return fmt.Errorf("check %s: %w", dom.Name, err)
	}
	if rej != nil {
		return fmt.Errorf("%s: %s: %s", dom.Name, rej.Code, rej.Detail)
	}
	if err := domainRepoFromDB().SetPHPDedicated(ctx, dom.ID, enabled, write); err != nil {
		cliAuditErr(ctx, "domain.php_dedicated.set", "domain", dom.Name, &dom.UserID)
		return fmt.Errorf("save domain: %w", err)
	}
	cliAuditOK(ctx, "domain.php_dedicated.set", "domain", dom.Name, &dom.UserID)
	if !dedicatedNeedsPoolApply(dom.PHPDedicated, enabled) {
		fmt.Printf("%s: dedicated PHP master CPU cap saved; the limits sync applies it within ~60s, without a PHP reload\n", dom.Name)
		return nil
	}
	if err := markBoundPoolPending(ctx, dom); err != nil {
		return fmt.Errorf("saved, but the pool was not marked pending: %w", err)
	}
	state := "off"
	if enabled {
		state = "on"
	}
	fmt.Printf("%s: dedicated PHP master %s; the reconciler converges within ~60s\n", dom.Name, state)
	return nil
}

// setAllDedicatedOff is the runbook's downgrade step: every dedicated domain off.
func setAllDedicatedOff(ctx context.Context) error {
	domains, _, err := domainRepoFromDB().List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		return fmt.Errorf("list domains: %w", err)
	}
	n := 0
	for i := range domains {
		dom := &domains[i]
		if !dom.PHPDedicated {
			continue
		}
		// Downgrade keeps each cap: a disable validates nothing it does not change.
		if err := setDedicated(ctx, dom, false, nil, dom.PHPCPUQuotaPercent); err != nil {
			return err
		}
		n++
	}
	fmt.Printf("%d dedicated domain(s) turned off; wait about 6 minutes before installing an older build\n", n)
	return nil
}

// dedicatedNeedsPoolApply: only turning the master on or off changes the pool
// file. A CPU-only change is applied by the limits sync (php.pool.cpu), like the API.
func dedicatedNeedsPoolApply(wasEnabled, enabled bool) bool {
	return wasEnabled != enabled
}

// markBoundPoolPending marks the pool that serves dom pending, so the sweep
// re-applies it (starting, or draining and returning, the master).
func markBoundPoolPending(ctx context.Context, dom *models.Domain) error {
	pools := repository.NewPHPPoolRepository(sharedDB)
	pool, err := boundOrDefaultPool(ctx, pools, dom)
	if err != nil || pool == nil {
		return err
	}
	return pools.SetStatus(ctx, pool.ID, "pending", nil)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
