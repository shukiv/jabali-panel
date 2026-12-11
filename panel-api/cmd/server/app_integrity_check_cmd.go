// app_integrity_check_cmd.go: CLI parity for the WordPress file integrity
// check (POST /applications/:id/integrity-check). Same core
// (api.RunWordPressIntegrityCheck), run in the foreground; read-only.
package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/wporg"
)

func newAppIntegrityCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "integrity-check <install-id>",
		Short:   "Compare a WordPress install's core and plugin files with WordPress.org's checksums (read-only)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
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
				cliAuditErr(ctx, "app.integrity_check", "app_install", args[0], nil)
				return err
			}
			cliAuditOK(ctx, "app.integrity_check", "app_install", args[0], nil)
			if jsonOutput {
				return printJSON(res)
			}
			printWPIntegrity(cmd.OutOrStdout(), res)
			return nil
		},
	}
}

// termSafe quotes a name holding a control or format character: file names
// come from the tenant's disk, and an escape sequence must not reach the
// operator's terminal.
func termSafe(s string) string {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return strconv.QuoteToGraphic(s)
		}
	}
	return s
}

func printWPIntegrity(w io.Writer, r *api.WPIntegrityResult) {
	locale := termSafe(r.Locale)
	if locale == "" {
		locale = "en_US"
	}
	if r.CoreLocaleFallback {
		locale += ", compared with en_US"
	}
	fmt.Fprintf(w, "WordPress %s (%s): core %s, %d files checked\n", termSafe(r.Version), locale, r.CoreStatus, r.CoreChecked)
	for _, f := range r.Core {
		fmt.Fprintf(w, "  %-11s %s\n", termSafe(f.Issue), termSafe(f.Path))
	}
	for _, p := range r.Plugins {
		line := fmt.Sprintf("plugin %s %s: %s", termSafe(p.Slug), termSafe(p.Version), termSafe(p.Status))
		if p.Reason != "" {
			line += " (" + termSafe(p.Reason) + ")"
		} else {
			line += fmt.Sprintf(", %d files checked", p.Checked)
		}
		fmt.Fprintln(w, line)
		for _, f := range p.Findings {
			fmt.Fprintf(w, "  %-11s %s\n", termSafe(f.Issue), termSafe(f.Path))
		}
	}
	for _, l := range []struct {
		name  string
		items []string
	}{{"mu-plugins", r.MUPlugins}, {"drop-ins", r.DropIns}, {"loose plugin files", r.PluginFiles}, {"themes", r.Themes}} {
		if len(l.items) > 0 {
			safe := make([]string, len(l.items))
			for i, it := range l.items {
				safe[i] = termSafe(it)
			}
			fmt.Fprintf(w, "not covered by checksums, %s: %s\n", l.name, strings.Join(safe, ", "))
		}
	}
	if r.Truncated {
		fmt.Fprintln(w, "the list of findings was cut short")
	}
}
