// app_db_clean_cmd.go: the WordPress database cleanup from the command line:
// a plan (a preview), an apply of the items the admin picks, an undo. Core:
// api.RunWordPressDBCleanPlan / Apply / Undo. The audit log gets ids and
// counts, never content.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const dbCleanTimeout = 5 * time.Minute

func newAppDBCleanCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "db-clean",
		Short: "Fix what the WordPress database scan finds: plan, apply, undo",
		Long: "Fixes what `jabali app db-scan` finds, where the fix is mechanical and can be undone.\n\n" +
			"plan shows what would change and changes nothing. apply changes the items you pick from a plan.\n" +
			"undo puts back what one apply changed.",
	}
	cmd.AddCommand(newAppDBCleanPlanCmd(), newAppDBCleanApplyCmd(), newAppDBCleanUndoCmd())
	return cmd
}

func newAppDBCleanPlanCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "plan <install-id>",
		Short:   "Show what the cleanup would change (changes nothing)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), dbCleanTimeout)
			defer cancel()
			cfg, err := buildAppDeps()
			if err != nil {
				return fmt.Errorf("wire app deps: %w", err)
			}
			plan, err := api.RunWordPressDBCleanPlan(ctx, cfg, repository.NewSSLCertificateRepository(sharedDB), args[0])
			if err != nil {
				cliAuditErr(ctx, "app.injection_cleanup.plan", "app_install", args[0], nil)
				return err
			}
			cliAuditOKMeta(ctx, "app.injection_cleanup.plan", "app_install", args[0], nil, dbCleanPlanAudit(plan))
			if jsonOutput {
				return printJSON(plan)
			}
			printDBCleanPlan(cmd.OutOrStdout(), args[0], plan)
			return nil
		},
	}
}

// dbCleanSelection reads --items, --host and --all-fixes: exactly one of them.
func dbCleanSelection(items, host string, allFixes bool) (ids, hosts []string, err error) {
	list := func(s string) (out []string) {
		for _, v := range strings.Split(s, ",") {
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	ids, hosts = list(items), list(host)
	if (allFixes && len(ids)+len(hosts) > 0) || (!allFixes && (len(ids) > 0) == (len(hosts) > 0)) {
		return nil, nil, errors.New("pass --items <id,id,...>, --host <host,host,...> or --all-fixes: one of the three")
	}
	return ids, hosts, nil
}

func newAppDBCleanApplyCmd() *cobra.Command {
	var items, host string
	var allFixes bool
	cmd := &cobra.Command{
		Use:   "apply <install-id> <plan-id>",
		Short: "Apply items of a cleanup plan",
		Args:  cobra.ExactArgs(2),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if _, _, err := dbCleanSelection(items, host, allFixes); err != nil {
				return err
			}
			return requireDBAndAgent(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), dbCleanTimeout)
			defer cancel()
			cfg, err := buildAppDeps()
			if err != nil {
				return fmt.Errorf("wire app deps: %w", err)
			}
			ids, hosts, err := dbCleanSelection(items, host, allFixes)
			if err != nil {
				return err
			}
			res, err := api.RunWordPressDBCleanApply(ctx, cfg, args[0], args[1], ids, hosts, allFixes)
			if err != nil {
				cliAuditErrMeta(ctx, "app.injection_cleanup.apply", "app_install", args[0], nil, map[string]any{"plan_id": args[1]})
				return err
			}
			// The audit and the run id come before the cache steps: when one
			// of those fails, the admin still has what an undo needs.
			cliAuditOKMeta(ctx, "app.injection_cleanup.apply", "app_install", args[0], nil,
				dbCleanResultAudit(map[string]any{"plan_id": args[1], "run_id": res.RunID}, "applied", res.Applied, res.Skipped))
			var steps []api.WPDBCleanCacheStep
			if len(res.Applied) > 0 {
				if steps, err = api.FlushWordPressCachesAfterDBClean(ctx, cfg, args[0], res.ObjectCacheDropIn); err != nil {
					steps = []api.WPDBCleanCacheStep{{Step: "caches", Detail: err.Error()}}
				}
			}
			if jsonOutput {
				if err := printJSON(map[string]any{"result": res, "cache_steps": steps}); err != nil {
					return err
				}
			} else {
				printDBCleanApply(cmd.OutOrStdout(), args[0], res)
				printDBCleanCacheSteps(cmd.OutOrStdout(), steps)
			}
			return dbCleanCacheError(steps)
		},
	}
	cmd.Flags().StringVar(&items, "items", "", "Comma-separated ids of the plan's items to apply")
	cmd.Flags().StringVar(&host, "host", "", "Comma-separated hosts: remove the script and iframe elements the plan lists on these hosts (exact match)")
	cmd.Flags().BoolVar(&allFixes, "all-fixes", false, "Apply the siteurl and home fixes only (elements in posts and options: --host or --items; must-use plugin files: --items)")
	return cmd
}

func newAppDBCleanUndoCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "undo <install-id> <run-id>",
		Short:   "Put back what one cleanup apply changed",
		Args:    cobra.ExactArgs(2),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), dbCleanTimeout)
			defer cancel()
			cfg, err := buildAppDeps()
			if err != nil {
				return fmt.Errorf("wire app deps: %w", err)
			}
			res, err := api.RunWordPressDBCleanUndo(ctx, cfg, args[0], args[1])
			if err != nil {
				cliAuditErrMeta(ctx, "app.injection_cleanup.undo", "app_install", args[0], nil, map[string]any{"run_id": args[1]})
				return err
			}
			cliAuditOKMeta(ctx, "app.injection_cleanup.undo", "app_install", args[0], nil,
				dbCleanResultAudit(map[string]any{"run_id": args[1]}, "restored", res.Restored, res.Skipped))
			var steps []api.WPDBCleanCacheStep
			if len(res.Restored) > 0 {
				if steps, err = api.FlushWordPressCachesAfterDBClean(ctx, cfg, args[0], res.ObjectCacheDropIn); err != nil {
					steps = []api.WPDBCleanCacheStep{{Step: "caches", Detail: err.Error()}}
				}
			}
			if jsonOutput {
				if err := printJSON(map[string]any{"result": res, "cache_steps": steps}); err != nil {
					return err
				}
			} else {
				printDBCleanUndo(cmd.OutOrStdout(), res)
				printDBCleanCacheSteps(cmd.OutOrStdout(), steps)
			}
			return dbCleanCacheError(steps)
		},
	}
}

// dbCleanPlanAudit is what the audit log keeps of a plan: its id, counts and
// item ids. No excerpt, no reason.
func dbCleanPlanAudit(p *agentwire.WPDBCleanPlan) map[string]any {
	fixes, manual := []string{}, []string{}
	for _, it := range p.Items {
		if it.Action == agentwire.WPDBCleanActionFix {
			fixes = append(fixes, it.ID)
		} else {
			manual = append(manual, it.ID)
		}
	}
	return map[string]any{"plan_id": p.PlanID, "items": len(p.Items), "fix_count": len(fixes), "manual_count": len(manual),
		"fix_ids": fixes, "manual_ids": manual, "truncated": p.Truncated}
}

// dbCleanResultAudit adds an apply's or undo's item ids and counts to meta.
func dbCleanResultAudit(meta map[string]any, done string, doneIDs, skipped []string) map[string]any {
	meta[done+"_ids"], meta[done+"_count"] = doneIDs, len(doneIDs)
	meta["skipped_ids"], meta["skipped_count"] = skipped, len(skipped)
	return meta
}

// dbCleanCacheError makes the command exit non-zero when a cache step failed.
func dbCleanCacheError(steps []api.WPDBCleanCacheStep) error {
	for _, s := range steps {
		if !s.OK {
			return errors.New("the cleanup is done, but a cache step failed: see above")
		}
	}
	return nil
}

// printDBCleanPlan lists the plan. Everything that came from the site or the
// agent goes through termSafe.
func printDBCleanPlan(w io.Writer, installID string, p *agentwire.WPDBCleanPlan) {
	fixes, mu := 0, false
	byHost := map[string]int{} // host -> fix items that remove elements on it
	for _, it := range p.Items {
		mu = mu || it.Kind == agentwire.WPDBCleanKindMUPlugin
		if it.Action == agentwire.WPDBCleanActionFix {
			fixes++
			if it.Host != "" {
				byHost[it.Host]++
			}
		}
	}
	fmt.Fprintf(w, "plan %s: %d items, %d can be fixed, %d are for you to look at\n", termSafe(p.PlanID), len(p.Items), fixes, len(p.Items)-fixes)
	if len(byHost) > 0 {
		hosts := make([]string, 0, len(byHost))
		for h := range byHost {
			hosts = append(hosts, h)
		}
		sort.Slice(hosts, func(i, j int) bool {
			if byHost[hosts[i]] != byHost[hosts[j]] {
				return byHost[hosts[i]] > byHost[hosts[j]]
			}
			return hosts[i] < hosts[j]
		})
		fmt.Fprintln(w, "\nscript and iframe elements that can be removed, by host (items):")
		for _, h := range hosts {
			fmt.Fprintf(w, "  %6d  %s\n", byHost[h], termSafe(h))
		}
	}
	for _, it := range p.Items {
		where := ""
		if it.Table != "" {
			where = fmt.Sprintf("  %s %s %s", termSafe(it.Table), termSafe(it.RowID), termSafe(it.Column))
		}
		fmt.Fprintf(w, "\n  %-6s %s%s\n         %s\n", termSafe(it.Action), termSafe(it.ID), where, termSafe(it.Reason))
		if it.OldExcerpt != "" {
			fmt.Fprintf(w, "         - %s\n", termSafe(it.OldExcerpt))
		}
		if it.NewExcerpt != "" {
			fmt.Fprintf(w, "         + %s\n", termSafe(it.NewExcerpt))
		}
	}
	if len(p.Items) == 0 {
		fmt.Fprintln(w, "nothing to clean")
	}
	if p.Truncated {
		fmt.Fprintln(w, "\nthere is more than this plan holds: apply it, then plan again")
	}
	if fixes > 0 {
		apply := "  jabali app db-clean apply " + termSafe(installID) + " " + termSafe(p.PlanID)
		fmt.Fprintf(w, "\nNothing was changed. To apply, within 30 minutes:\n%s --items <id,id,...>\n%s --host <host,host,...>\n%s --all-fixes\n", apply, apply, apply)
		fmt.Fprintln(w, "--all-fixes sets siteurl and home only. Elements in posts and options are removed by --host or --items:")
		fmt.Fprintln(w, "an embed the site wants (a video, a map) is listed like any other. Must-use plugin files are moved only by --items.")
	}
	if mu {
		fmt.Fprintln(w, "Every PHP file in mu-plugins is listed, not only the ones that look wrong.")
	}
}

func printDBCleanSkipped(w io.Writer, skipped []string, reasons map[string]string) {
	for _, id := range skipped {
		fmt.Fprintf(w, "  skipped %s: %s\n", termSafe(id), termSafe(reasons[id]))
	}
}

func printDBCleanApply(w io.Writer, installID string, r *agentwire.WPDBCleanApplyResult) {
	fmt.Fprintf(w, "applied %d items, skipped %d\n", len(r.Applied), len(r.Skipped))
	for _, id := range r.Applied {
		fmt.Fprintf(w, "  applied %s\n", termSafe(id))
	}
	printDBCleanSkipped(w, r.Skipped, r.SkipReasons)
	if r.RunID != "" {
		fmt.Fprintf(w, "run %s. To put it back:\n  jabali app db-clean undo %s %s\n", termSafe(r.RunID), termSafe(installID), termSafe(r.RunID))
	}
}

func printDBCleanUndo(w io.Writer, r *agentwire.WPDBCleanUndoResult) {
	fmt.Fprintf(w, "restored %d items, skipped %d\n", len(r.Restored), len(r.Skipped))
	for _, id := range r.Restored {
		fmt.Fprintf(w, "  restored %s\n", termSafe(id))
	}
	printDBCleanSkipped(w, r.Skipped, r.SkipReasons)
}

func printDBCleanCacheSteps(w io.Writer, steps []api.WPDBCleanCacheStep) {
	for _, s := range steps {
		state := "ok"
		if !s.OK {
			state = "FAILED"
		}
		fmt.Fprintf(w, "%s %s: %s\n", termSafe(s.Step), state, termSafe(s.Detail))
	}
}
