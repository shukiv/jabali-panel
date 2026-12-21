// app_db_scan_cmd.go: the WordPress database scan from the command line.
// Read-only and heuristic: it lists rows to look at, it does not say a site
// is infected. Core: api.RunWordPressDBScan.
package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
)

func newAppDBScanCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "db-scan <install-id>",
		Short:   "Look for common injections in a WordPress install's database (read-only)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			cfg, err := buildAppDeps()
			if err != nil {
				return fmt.Errorf("wire app deps: %w", err)
			}
			res, err := api.RunWordPressDBScan(ctx, cfg, args[0])
			if err != nil {
				cliAuditErr(ctx, "app.db_scan", "app_install", args[0], nil)
				return err
			}
			cliAuditOK(ctx, "app.db_scan", "app_install", args[0], nil)
			if jsonOutput {
				return printJSON(res)
			}
			printWPDBScan(cmd.OutOrStdout(), res)
			return nil
		},
	}
}

// printWPDBScan lists the findings grouped by check, in the order the checks
// ran. Everything shown comes from the site and goes through termSafe.
func printWPDBScan(w io.Writer, r *agentwire.WPDBScanResult) {
	fmt.Fprintf(w, "checked %d options, %d posts, %d users\n", r.Checked.Options, r.Checked.Posts, r.Checked.Users)
	var order []string
	groups := map[string][]agentwire.WPDBFinding{}
	for _, f := range r.Findings {
		if _, ok := groups[f.Check]; !ok {
			order = append(order, f.Check)
		}
		groups[f.Check] = append(groups[f.Check], f)
	}
	for _, check := range order {
		fmt.Fprintf(w, "\n%s (%d)\n", termSafe(check), len(groups[check]))
		for _, f := range groups[check] {
			where := ""
			if f.Table != "" {
				where = fmt.Sprintf("%s %s %s: ", termSafe(f.Table), termSafe(f.RowID), termSafe(f.Column))
			}
			fmt.Fprintf(w, "  %s%s\n      %s\n", where, termSafe(f.Reason), termSafe(f.Excerpt))
		}
	}
	if len(r.Findings) == 0 {
		fmt.Fprintln(w, "nothing to look at")
	}
	if r.Truncated {
		fmt.Fprintln(w, "\na check reached its row limit: the list is not complete")
	}
	fmt.Fprintln(w, "\nThese are rows to look at, not proof of an infection. Nothing was changed.")
}
