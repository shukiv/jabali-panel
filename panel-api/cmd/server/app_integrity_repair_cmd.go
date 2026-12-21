package main

import (
	"context"
	"fmt"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/wporg"
	"github.com/spf13/cobra"
)

func newAppIntegrityRepairCmd() *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use: "integrity-repair <install-id>", Short: "Preview or repair changed and missing WordPress core files",
		Args: cobra.ExactArgs(1), PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
			defer cancel()
			cfg, err := buildAppDeps()
			if err != nil {
				return fmt.Errorf("wire app deps: %w", err)
			}
			cfg.WPChecksums = wporg.New()
			res, err := api.RunWordPressIntegrityCheck(ctx, cfg, args[0])
			if err != nil {
				return fmt.Errorf("check install: %w", err)
			}
			if jsonOutput {
				if !apply {
					return printJSON(res)
				}
			}
			if !jsonOutput {
				files, skipped := api.RepairableCoreFindings(res)
				for _, f := range files {
					fmt.Fprintf(cmd.OutOrStdout(), "would repair %-8s %s\n", termSafe(f.Issue), termSafe(f.Path))
				}
				for _, f := range skipped {
					fmt.Fprintf(cmd.OutOrStdout(), "skipped %-11s %s\n", termSafe(f.Issue), termSafe(f.Path))
				}
			}
			if !apply {
				return nil
			}
			result, err := api.RunWordPressIntegrityRepair(ctx, cfg, args[0], res)
			if err != nil {
				return err
			}
			if jsonOutput {
				if result.Counts.Refused > 0 {
					if err := printJSON(result); err != nil {
						return err
					}
					return fmt.Errorf("%d core files were refused", result.Counts.Refused)
				}
				return printJSON(result)
			}
			for _, f := range result.Files {
				fmt.Fprintf(cmd.OutOrStdout(), "%-11s %s", termSafe(f.Outcome), termSafe(f.Path))
				if f.Reason != "" {
					fmt.Fprintf(cmd.OutOrStdout(), " (%s)", termSafe(f.Reason))
				}
				fmt.Fprintln(cmd.OutOrStdout())
			}
			if result.Counts.Refused > 0 {
				return fmt.Errorf("%d core files were refused", result.Counts.Refused)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "repair the listed core files; this runs outside the panel's job queue: it takes no busy slot, writes no repair-run row and no audit entry, and needs root")
	return cmd
}
