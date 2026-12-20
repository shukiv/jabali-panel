package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// appsec_exclusion_cmd.go — JAB-227.
//
// Operator-managed CRS false-positive exclusions. The built-in set in
// internal/appseccfg covers what jabali ships knowing about; this covers what
// only the operator can see — a customer's webhook whose message bodies read as
// RFI, a plugin route that trips libinjection on ordinary content.
//
// Before this, the options were hand-editing a file on the box (and knowing that
// only ctl:ruleRemoveById has any effect, since the target-scoped forms are
// silent no-ops) or leaving the customer blocked.

func crsExclRepo() repository.CRSRuleExclusionRepository {
	return repository.NewCRSRuleExclusionRepository(sharedDB)
}

func newAppSecExclusionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "exclusion",
		Short: "Manage operator CRS false-positive exclusions",
		Long: "Exclude a specific CRS rule, or a CrowdSec virtual patch, for a specific host + path.\n\n" +
			"Scope is mandatory. The only removal construct that works in CrowdSec's engine\n" +
			"drops the rule for the whole matched request, so every exclusion must name both\n" +
			"a host and a URI prefix — there is no whole-host or whole-server form.\n\n" +
			"A CRS rule is named by its id (942100). A virtual patch or generic AppSec rule\n" +
			"is named by its name (crowdsecurity/vpatch-CVE-2025-29927); its path prefix is\n" +
			"matched against the decoded path, without the query string.\n\n" +
			"Find the rule to exclude with: jabali appsec explain, or cscli alerts list\n" +
			"(a virtual patch's alert is named after it).",
	}
	cmd.AddCommand(newAppSecExclusionAddCmd(), newAppSecExclusionListCmd(), newAppSecExclusionRmCmd())
	return cmd
}

func newAppSecExclusionAddCmd() *cobra.Command {
	var host, uriPrefix, ruleID, note string
	var userAgent, uaMatch, argName, argPrefix, until string
	var wpLoginOnly bool
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add an exclusion (host, path and rule required; user agent, argument and expiry optional)",
		Long: "A user agent is chosen by the client, so --user-agent never narrows an exclusion on its own. With --uri-prefix /, also set --arg.\n\n" +
			"Example: --host example.com --uri-prefix / --user-agent \"WPVibe/\" --arg rest_route --arg-prefix /wpvibe/v1/ --rule 932130",
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()

			// Stored as the panel stores it (GH #1649), so a duplicate check
			// compares like with like.
			var expiresAt *time.Time
			if until != "" {
				parsed, err := parseExclusionUntil(until)
				if err != nil {
					return err
				}
				expiresAt = &parsed
			}
			e := appseccfg.NormalizeExclusion(appseccfg.Exclusion{
				Host: host, URIPrefix: uriPrefix, RuleID: ruleID, Note: note, WPLoginOnly: wpLoginOnly,
				UserAgent: userAgent, UAMatch: uaMatch, ArgName: argName, ArgPrefix: argPrefix, ExpiresAt: expiresAt,
			})
			if err := appseccfg.ValidateExclusion(e); err != nil {
				return err
			}
			if err := appsecops.CheckExpiry(e, time.Now()); err != nil {
				return err
			}
			host, uriPrefix, ruleID = e.Host, e.URIPrefix, e.RuleID
			// The same checks as the panel: a CLI add past the render limit was
			// stored and then silently left out of the WAF.
			rows, err := crsExclRepo().List(ctx)
			if err != nil {
				return fmt.Errorf("list exclusions: %w", err)
			}
			if err := appsecops.CheckNewExclusion(rows, e); err != nil {
				return err
			}
			row := appsecops.RowOf(ids.NewULID(), e)
			if err := crsExclRepo().Create(ctx, &row); err != nil {
				return fmt.Errorf("save exclusion: %w", err)
			}
			cliAuditOK(ctx, "appsec.exclusion_add", "crs_rule_exclusion", row.ID, nil)
			warning := appseccfg.LoginGateWarning(e)
			if jsonOutput {
				out := map[string]any{
					"id": row.ID, "host": host, "uri_prefix": uriPrefix, "rule_id": ruleID, "wp_login_only": row.WPLoginOnly,
					"user_agent": row.UserAgent, "ua_match": row.UAMatch, "arg_name": row.ArgName, "arg_prefix": row.ArgPrefix, "expires_at": row.ExpiresAt,
				}
				if warning != "" {
					out["warning"] = warning
				}
				return printJSON(out)
			}
			var details []string
			if row.WPLoginOnly {
				details = append(details, "only POSTs with a cookie named wordpress_logged_in_*; the login itself is not checked")
			}
			conditions := exclusionConditionsText(appsecops.ExclusionOf(row))
			if conditions != "-" {
				details = append(details, "conditions: "+conditions)
			}
			if row.ExpiresAt != nil {
				details = append(details, "until "+row.ExpiresAt.Format(time.RFC3339))
			}
			when := ""
			if len(details) > 0 {
				when = " (" + strings.Join(details, "; ") + ")"
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"added %s — rule %s excluded for %s%s%s\n"+
					"  apply with: jabali appsec render-config --reconcile --reload\n",
				row.ID, ruleID, host, uriPrefix, when)
			if warning != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&host, "host", "", "hostname the exclusion applies to (required)")
	cmd.Flags().StringVar(&uriPrefix, "uri-prefix", "", "URI prefix the exclusion applies to, e.g. /wp-json/x/ (required)")
	cmd.Flags().StringVar(&ruleID, "rule", "", "CRS rule ID or AppSec rule name to exclude, e.g. 942100 or crowdsecurity/vpatch-CVE-2025-29927 (required)")
	cmd.Flags().StringVar(&note, "note", "", "why this exclusion exists")
	cmd.Flags().StringVar(&userAgent, "user-agent", "", "require a matching User-Agent header; the client chooses it, so this never narrows on its own")
	cmd.Flags().StringVar(&uaMatch, "ua-match", "", "prefix or exact; prefix when --user-agent is set")
	cmd.Flags().StringVar(&argName, "arg", "", "require this query argument (also required with --uri-prefix /)")
	cmd.Flags().StringVar(&argPrefix, "arg-prefix", "", "require the query argument value to begin with this text")
	cmd.Flags().StringVar(&until, "until", "", "expiry as YYYY-MM-DD (through that UTC day) or RFC3339")
	cmd.Flags().BoolVar(&wpLoginOnly, "wp-login-only", false,
		"exclude the rule only for POSTs that carry a cookie named wordpress_logged_in_*, e.g. an editor saving HTML; CRS rule ids only. "+
			"The WAF checks the cookie's name, not that the login is real, so anyone can send one: fine for XSS rules (941…), "+
			"unsafe for SQL injection (942…), command execution (932…), PHP (933…) or generic (934…) injection rules, which warn")
	_ = cmd.MarkFlagRequired("host")
	_ = cmd.MarkFlagRequired("uri-prefix")
	_ = cmd.MarkFlagRequired("rule")
	return cmd
}

func newAppSecExclusionListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List operator CRS exclusions",
		Args:    cobra.NoArgs,
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			return listAppSecExclusions(ctx, appsecops.Deps{Exclusions: crsExclRepo()}, cmd.OutOrStdout(), jsonOutput)
		},
	}
}

// listAppSecExclusions prints the stored exclusions the way the panel's API
// lists them: a row an app install carries (Flarum, Nextcloud) names that
// install and its app. Such a row is put back by the install's next sync, so
// removing it by hand does not last.
func listAppSecExclusions(ctx context.Context, d appsecops.Deps, out io.Writer, asJSON bool) error {
	rows, err := appsecops.ListExclusions(ctx, d)
	if err != nil {
		return fmt.Errorf("list exclusions: %w", err)
	}
	if asJSON {
		b, err := json.MarshalIndent(map[string]any{"exclusions": rows, "total": len(rows)}, "", "  ")
		if err != nil {
			return fmt.Errorf("json encode: %w", err)
		}
		_, err = fmt.Fprintln(out, string(b))
		return err
	}
	if len(rows) == 0 {
		fmt.Fprintln(out, "No operator CRS exclusions.")
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tHOST\tURI PREFIX\tRULE\tCONDITIONS\tUNTIL\tMANAGED BY\tWHEN\tNOTE")
	for _, r := range rows {
		managedBy := "-"
		if r.ManagedApp != "" {
			managedBy = r.ManagedApp + " install " + r.ManagedInstallID
		}
		when := "always"
		if r.WPLoginOnly {
			when = "wp-login POST"
		}
		conditions := exclusionConditionsText(appsecops.ExclusionOf(r.CRSRuleExclusion))
		until := "-"
		if r.ExpiresAt != nil {
			if !r.ExpiresAt.After(time.Now()) {
				until = "expired"
			} else {
				until = r.ExpiresAt.Format(time.RFC3339)
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Host, r.URIPrefix, r.RuleID, conditions, until, managedBy, when, r.Note)
	}
	return w.Flush()
}

func exclusionConditionsText(e appseccfg.Exclusion) string {
	parts := make([]string, 0, 2)
	if e.UserAgent != "" {
		if e.UAMatch == appseccfg.UAMatchExact {
			parts = append(parts, "ua=="+e.UserAgent)
		} else {
			parts = append(parts, "ua^="+e.UserAgent)
		}
	}
	if e.ArgName != "" {
		parts = append(parts, e.ArgName+"^="+e.ArgPrefix)
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

func parseExclusionUntil(raw string) (time.Time, error) {
	if day, err := time.Parse("2006-01-02", raw); err == nil {
		return day.UTC().AddDate(0, 0, 1), nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("until must be a YYYY-MM-DD date or RFC3339 time")
	}
	return parsed, nil
}

func newAppSecExclusionRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm <id>",
		Short:   "Remove an exclusion by id",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			if err := crsExclRepo().DeleteByID(ctx, args[0]); err != nil {
				if errors.Is(err, repository.ErrNotFound) {
					return fmt.Errorf("no exclusion with id %q — nothing to remove (see `jabali appsec exclusion list`)", args[0])
				}
				return fmt.Errorf("delete exclusion: %w", err)
			}
			cliAuditOK(ctx, "appsec.exclusion_rm", "crs_rule_exclusion", args[0], nil)
			if jsonOutput {
				return printJSON(map[string]any{"id": args[0], "deleted": true})
			}
			fmt.Fprintf(cmd.OutOrStdout(),
				"removed %s\n  apply with: jabali appsec render-config --reconcile --reload\n", args[0])
			return nil
		},
	}
}
