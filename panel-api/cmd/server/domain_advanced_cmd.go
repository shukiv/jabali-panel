// Advanced domain settings CLI (Gitea #558). Ships the clean, fully-faithful
// slices: `domain show` (full advanced-settings state) and `domain ip-acl`
// CRUD (the per-domain IP allow/deny list the nginx snippet renders from).
//
// The reconcile-coupled mutation set — nginx options/rules, redirects, cache,
// directory index, SSL mode — is deliberately NOT shipped here: those apply via
// the in-process domain Reconciler (Schedule/ReconcileSSLInline), and a thin CLI
// repo-write would not reproduce the GUI's reconcile/reload behavior (criterion
// 6). Tracked for a dedicated follow-up that wires the reconcile path properly.
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// resolveDomainCLI resolves a domain by ULID then by name.
func resolveDomainCLI(ctx context.Context, ref string) (*models.Domain, error) {
	repo := domainRepoFromDB()
	if d, err := repo.FindByID(ctx, ref); err == nil && d != nil {
		return d, nil
	}
	d, err := repo.FindByName(ctx, ref)
	if err != nil || d == nil {
		return nil, fmt.Errorf("no domain with id or name %q", ref)
	}
	return d, nil
}

func newDomainShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "show <domain-name|domain-id>",
		Short:   "Show a domain's full advanced-settings state (JSON)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			d, err := resolveDomainCLI(ctx, args[0])
			if err != nil {
				return err
			}
			acls, _ := repository.NewDomainIPACLRepository(sharedDB).ListByDomain(ctx, d.ID)
			if jsonOutput {
				return printJSON(map[string]any{"domain": d, "ip_acls": acls})
			}
			return printJSON(map[string]any{"domain": d, "ip_acls": acls})
		},
	}
}

func newDomainIPACLCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "ip-acl", Short: "Manage a domain's IP allow/deny ACL"}
	cmd.AddCommand(newDomainIPACLListCmd(), newDomainIPACLAddCmd(), newDomainIPACLDeleteCmd())
	return cmd
}

func newDomainIPACLListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list <domain>",
		Short:   "List a domain's IP ACL entries",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			d, err := resolveDomainCLI(ctx, args[0])
			if err != nil {
				return err
			}
			rows, err := repository.NewDomainIPACLRepository(sharedDB).ListByDomain(ctx, d.ID)
			if err != nil {
				return err
			}
			if jsonOutput {
				return printJSON(rows)
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tACTION\tCIDR\tPRIORITY\tCOMMENT")
			for _, r := range rows {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", r.ID, r.Action, r.CIDR, r.Priority, r.Comment)
			}
			return tw.Flush()
		},
	}
}

func newDomainIPACLAddCmd() *cobra.Command {
	var cidr, action, comment string
	var priority int
	cmd := &cobra.Command{
		Use:     "add <domain>",
		Short:   "Add an IP ACL entry to a domain",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			if action != "allow" && action != "deny" {
				return fmt.Errorf("--action must be allow|deny")
			}
			if _, _, err := net.ParseCIDR(cidr); err != nil {
				if net.ParseIP(cidr) == nil {
					return fmt.Errorf("--cidr %q is not a valid IP or CIDR", cidr)
				}
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			d, err := resolveDomainCLI(ctx, args[0])
			if err != nil {
				return err
			}
			row := &models.DomainIPACL{ID: ids.NewULID(), DomainID: d.ID, CIDR: cidr, Action: action, Priority: priority, Comment: comment}
			if err := repository.NewDomainIPACLRepository(sharedDB).Create(ctx, row); err != nil {
				return fmt.Errorf("create ACL: %w", err)
			}
			cliAuditOK(ctx, "domain.ip_acl_add", "domain_ip_acl", row.ID, &d.UserID)
			fmt.Fprintf(cmd.OutOrStdout(), "Added %s %s (id=%s). Converges on the next domain reconcile.\n", action, cidr, row.ID)
			return nil
		},
	}
	cmd.Flags().StringVar(&cidr, "cidr", "", "IP or CIDR (required)")
	cmd.Flags().StringVar(&action, "action", "deny", "allow|deny")
	cmd.Flags().IntVar(&priority, "priority", 0, "rule priority (lower = first)")
	cmd.Flags().StringVar(&comment, "comment", "", "optional comment")
	_ = cmd.MarkFlagRequired("cidr")
	return cmd
}

func newDomainIPACLDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "delete <acl-id>",
		Short:   "Delete an IP ACL entry by id",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			if err := repository.NewDomainIPACLRepository(sharedDB).Delete(ctx, args[0]); err != nil {
				return fmt.Errorf("delete ACL: %w", err)
			}
			cliAuditOK(ctx, "domain.ip_acl_delete", "domain_ip_acl", args[0], nil)
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted ACL %s\n", args[0])
			return nil
		},
	}
}

// --- #558 domain set (scalar advanced settings) + #583 skip-auto-san / mta-sts ---
// All are DB writes; the live panel-api reconciler ReconcileAll converges them
// (nginx re-render/reload, SSL re-issue, mta-sts DNS publish) within ~60s — same
// end-state as the GUI (feedback_cli_reconcile_apply).

// validateDomainSetInput enforces on the CLI `domain set` path the SAME field
// validation the HTTP PATCH handler applies (JAB-318 parity): the admin nginx
// directive validator (api.ValidateNginxDirectivesAdmin — the relaxed denylist,
// since `jabali domain set` is an operator/admin surface, matching the panel
// admin path per GH #1580), the redirect destination scheme/host check
// (api.ValidateRedirectURL) and the index-priority enum (api.IsValidIndexPriority).
// It also normalises the redirect type to the numeric nginx return code the
// renderer emits — redirects.Compile writes `return <type> <url>;` verbatim, so
// only 301|302|307|308 (or the friendly aliases permanent=301 / temporary=302)
// produce valid nginx. Each pointer is nil when its flag was not set, so an
// unchanged field is never validated. Pure (no DB, no cobra) so it is
// unit-testable directly.
func validateDomainSetInput(nginxDirs, redirectTo, redirectType, indexPriority *string) (normRedirectType string, err error) {
	if nginxDirs != nil {
		if msg := api.ValidateNginxDirectivesAdmin(*nginxDirs); msg != "" {
			return "", fmt.Errorf("--nginx-directives: %s", msg)
		}
	}
	if redirectTo != nil {
		// Empty clears the redirect (mirrors the HTTP handler); only a
		// non-empty destination is scheme/host-validated.
		if trimmed := strings.TrimSpace(*redirectTo); trimmed != "" {
			if verr := api.ValidateRedirectURL(trimmed); verr != nil {
				return "", fmt.Errorf("--redirect-all-to: %w", verr)
			}
		}
	}
	if indexPriority != nil {
		if p := strings.TrimSpace(*indexPriority); !api.IsValidIndexPriority(p) {
			return "", fmt.Errorf("--index-priority: invalid value %q", p)
		}
	}
	if redirectType != nil {
		norm, ok := normalizeRedirectType(*redirectType)
		if !ok {
			return "", fmt.Errorf("--redirect-type must be one of 301|302|307|308 (or permanent|temporary)")
		}
		normRedirectType = norm
	}
	return normRedirectType, nil
}

// normalizeRedirectType maps the redirect-type flag to the numeric nginx return
// code redirects.Compile emits. The friendly aliases permanent/temporary (the
// only values the CLI historically accepted — and which the renderer then
// rejected as invalid nginx) map to their canonical codes; a numeric code is
// accepted as-is when it is one the HTTP handler allows.
func normalizeRedirectType(s string) (string, bool) {
	t := strings.TrimSpace(s)
	if t == "" {
		return "", true // empty clears the redirect type (mirrors HTTP → nil)
	}
	switch strings.ToLower(t) {
	case "permanent":
		return "301", true
	case "temporary":
		return "302", true
	}
	if api.IsValidRedirectType(t) {
		return t, true
	}
	return "", false
}

func newDomainSetCmd() *cobra.Command {
	var (
		redirectTo    string
		redirectType  string
		indexPriority string
		nginxDirs     string
		sslMode       string
		cache         string
		www           string
	)
	cmd := &cobra.Command{
		Use:     "set <domain-name|domain-id>",
		Short:   "Set advanced domain settings (redirect / nginx directives / index / ssl mode / cache / www)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			d, err := resolveDomainCLI(ctx, args[0])
			if err != nil {
				return err
			}
			cacheWasEnabled := d.CacheEnabled
			// JAB-318: apply the SAME field validation the HTTP PATCH handler
			// enforces (parity) BEFORE persisting. The general Update allowlist
			// carries nginx_custom_directives / redirect_all_to / redirect_all_type /
			// index_priority, so an unsafe value set here is written verbatim: an
			// unbalanced brace or a directive outside the admin allowlist bricks
			// nginx reload for every vhost on the box, and a non-numeric redirect
			// type makes redirects.Compile emit `return permanent <url>;` — invalid
			// nginx. The old CLI validated none of these (it only checked
			// permanent|temporary, which the renderer then rejected anyway).
			var nginxPtr, redirToPtr, redirTypePtr, indexPtr *string
			if cmd.Flags().Changed("nginx-directives") {
				nginxPtr = &nginxDirs
			}
			if cmd.Flags().Changed("redirect-all-to") {
				redirToPtr = &redirectTo
			}
			if cmd.Flags().Changed("redirect-type") {
				redirTypePtr = &redirectType
			}
			if cmd.Flags().Changed("index-priority") {
				indexPtr = &indexPriority
			}
			normRedirectType, verr := validateDomainSetInput(nginxPtr, redirToPtr, redirTypePtr, indexPtr)
			if verr != nil {
				return verr
			}

			changed := false
			if cmd.Flags().Changed("redirect-all-to") {
				// Mirror the HTTP handler: an empty destination clears the redirect
				// (nil), it is not stored as an empty string.
				if trimmed := strings.TrimSpace(redirectTo); trimmed == "" {
					d.RedirectAllTo = nil
				} else {
					d.RedirectAllTo = &trimmed
				}
				changed = true
			}
			if cmd.Flags().Changed("redirect-type") {
				// Empty clears the type (mirrors the HTTP handler → nil); a set
				// value is the normalised numeric nginx code.
				if normRedirectType == "" {
					d.RedirectAllType = nil
				} else {
					d.RedirectAllType = &normRedirectType
				}
				changed = true
			}
			if cmd.Flags().Changed("index-priority") {
				d.IndexPriority = strings.TrimSpace(indexPriority)
				changed = true
			}
			if cmd.Flags().Changed("nginx-directives") {
				v := nginxDirs
				d.NginxCustomDirectives = &v
				changed = true
			}
			if cmd.Flags().Changed("ssl-mode") {
				if sslMode == models.SSLModeCustom {
					return fmt.Errorf("--ssl-mode=custom is set by installing a custom cert, not here")
				}
				if !models.ValidSSLMode(sslMode) {
					return fmt.Errorf("--ssl-mode must be le|self|none|shared")
				}
				// JAB-318 AC3: enforce the SAME protected-domain TLS invariants the
				// HTTP PATCH and `ssl disable` doors enforce, via the shared leaf so
				// the doors can't drift. Before this, `domain set --ssl-mode none`
				// stranded the panel cert / mail TLS from the CLI (the HTTP door
				// already refused). Runs before the transaction, so no audit fires
				// on a refusal.
				if _, detail, refused := models.SSLModeProtectedRefusal(d, sslMode); refused {
					return fmt.Errorf("refusing to set --ssl-mode=none for %s: %s", d.Name, detail)
				}
				d.SSLMode = sslMode
				d.SSLEnabled = models.SSLEnabledForMode(sslMode)
				changed = true
			}
			if cmd.Flags().Changed("cache") {
				b, perr := parseBool(cache)
				if perr != nil {
					return perr
				}
				d.CacheEnabled = b
				changed = true
			}
			wwwChanged := false
			if cmd.Flags().Changed("www") {
				b, perr := parseBool(www)
				if perr != nil {
					return perr
				}
				wwwChanged = b != d.CreateWWW
				d.CreateWWW = b
				changed = true
			}
			if !changed {
				return fmt.Errorf("no settings specified (--redirect-all-to/--redirect-type/--index-priority/--nginx-directives/--ssl-mode/--cache/--www)")
			}
			// JAB-318 AC4: apply the general Update and the dedicated ssl_mode /
			// cache_enabled writers as ONE transaction. Before this the three
			// writes ran sequentially against fresh repo handles, so a later
			// writer failing left the row half-applied — the general Update's
			// nginx/redirect/index columns persisted while ssl_mode or
			// cache_enabled did not. The transaction rolls the whole apply back on
			// any failure, and cliAuditOK below records success only after a clean
			// commit, so a partial failure is never reported as success.
			if err := domainRepoFromDB().Transaction(ctx, func(tx repository.DomainRepository) error {
				if err := tx.Update(ctx, d); err != nil {
					return fmt.Errorf("update domain: %w", err)
				}
				// JAB-313: ssl_mode is authoritative (ADR-0141) but is NOT in the
				// general Update column allowlist (domain_repository.go: "SSL flags
				// ... have their own dedicated repo methods"), so the struct
				// assignment above is otherwise silently dropped — the command
				// would report success while the mode never changed and the
				// reconciler kept the old TLS behavior. Persist it through the
				// dedicated writer, which also keeps ssl_enabled consistent,
				// exactly as the HTTP path and ssl_custom_cmd.go do.
				if cmd.Flags().Changed("ssl-mode") {
					if err := tx.UpdateSSLMode(ctx, d.ID, sslMode); err != nil {
						return fmt.Errorf("persist ssl mode: %w", err)
					}
				}
				// JAB-313 sibling: cache_enabled is likewise excluded from the
				// general Update allowlist and has its own dedicated writer
				// (ADR-0108), so --cache was being silently dropped the same way.
				if cmd.Flags().Changed("cache") {
					if err := tx.UpdateCacheEnabled(ctx, d.ID, d.CacheEnabled); err != nil {
						return fmt.Errorf("persist cache setting: %w", err)
					}
				}
				// create_www is likewise outside the allowlist (own writer).
				if wwwChanged {
					if err := tx.UpdateCreateWWW(ctx, d.ID, d.CreateWWW); err != nil {
						return fmt.Errorf("persist www setting: %w", err)
					}
				}
				return nil
			}); err != nil {
				return err
			}
			cliAuditOK(ctx, "domain.settings_update", "domain", d.ID, &d.UserID)
			fmt.Fprintf(cmd.OutOrStdout(), "Updated %s. Converges on the next reconcile pass (≤60s): nginx re-render/reload%s.\n",
				d.Name, map[bool]string{true: " + SSL re-issue", false: ""}[cmd.Flags().Changed("ssl-mode")])
			if wwwChanged && d.CreateWWW {
				added, werr := api.EnsureWWWRecord(ctx, dnsZoneRepoFromDB(), dnsRecordRepoFromDB(), repository.NewServerSettingsRepository(sharedDB), d)
				switch {
				case werr != nil:
					fmt.Fprintf(cmd.OutOrStdout(), "www is on, but adding the www DNS record failed: %v\n", werr)
				case added:
					fmt.Fprintf(cmd.OutOrStdout(), "Added the www CNAME to the %s zone.\n", d.Name)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "www.%s goes into the certificate at the next certificate pass (within the hour) once it resolves to this server.\n", d.Name)
			}
			if cmd.Flags().Changed("cache") && cacheWasEnabled && !d.CacheEnabled {
				if err := initAgent(); err != nil {
					return fmt.Errorf("initialize agent for WordPress cache disable: %w", err)
				}
				appCfg, err := buildAppDeps()
				if err != nil {
					return err
				}
				disabled, failed, err := api.DisableDomainApplicationCaches(ctx, appCfg, d.ID)
				if err != nil {
					return fmt.Errorf("disable WordPress caches for domain: %w", err)
				}
				for _, id := range disabled {
					fmt.Fprintf(cmd.OutOrStdout(), "Disabled WordPress cache for install %s.\n", id)
				}
				for _, failure := range failed {
					fmt.Fprintf(cmd.OutOrStdout(), "Failed to disable WordPress cache for install %s: %s\n", failure.ID, failure.Error)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&redirectTo, "redirect-all-to", "", "redirect the whole domain to this URL ('' clears)")
	cmd.Flags().StringVar(&redirectType, "redirect-type", "", "301|302|307|308 (permanent=301, temporary=302)")
	cmd.Flags().StringVar(&indexPriority, "index-priority", "", "directory index priority (e.g. html_first, php_first)")
	cmd.Flags().StringVar(&nginxDirs, "nginx-directives", "", "raw custom nginx directives for the server block")
	cmd.Flags().StringVar(&sslMode, "ssl-mode", "", "le|self|none (custom = install a cert)")
	cmd.Flags().StringVar(&cache, "cache", "", "on|off — nginx fastcgi page cache")
	cmd.Flags().StringVar(&www, "www", "", "on|off — put www.<domain> in the certificate; on also adds a www CNAME to a zone served here that has none")
	return cmd
}

func newDomainSkipAutoSANCmd() *cobra.Command {
	var enable, disable bool
	cmd := &cobra.Command{
		Use:     "skip-auto-san <domain-name|domain-id>",
		Short:   "Opt a domain in/out of the panel-cert auto-SAN",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			if enable == disable {
				return fmt.Errorf("pass exactly one of --enable / --disable")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			d, err := resolveDomainCLI(ctx, args[0])
			if err != nil {
				return err
			}
			if err := domainRepoFromDB().UpdateSkipAutoSAN(ctx, d.ID, enable); err != nil {
				return fmt.Errorf("update skip_auto_san: %w", err)
			}
			cliAuditOK(ctx, "domain.skip_auto_san", "domain", d.ID, &d.UserID)
			fmt.Fprintf(cmd.OutOrStdout(), "%s skip-auto-SAN=%v. Converges on the next reconcile pass.\n", d.Name, enable)
			return nil
		},
	}
	cmd.Flags().BoolVar(&enable, "enable", false, "exclude this domain from the panel cert SAN")
	cmd.Flags().BoolVar(&disable, "disable", false, "include this domain in the panel cert SAN")
	return cmd
}

func newDomainMTAStsCmd() *cobra.Command {
	var enable, disable bool
	cmd := &cobra.Command{
		Use:     "mta-sts <domain-name|domain-id>",
		Short:   "Enable/disable MTA-STS for a mail domain",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			if enable == disable {
				return fmt.Errorf("pass exactly one of --enable / --disable")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			d, err := resolveDomainCLI(ctx, args[0])
			if err != nil {
				return err
			}
			newID, err := domainRepoFromDB().UpdateMTASTSEnabled(ctx, d.ID, enable)
			if err != nil {
				return fmt.Errorf("update mta_sts_enabled: %w", err)
			}
			cliAuditOK(ctx, "domain.mta_sts", "domain", d.ID, &d.UserID)
			// The DNS records are published here, as the mail page's toggle
			// does: nothing else publishes them (GH #1993).
			d.MTASTSEnabled = enable
			if enable && newID != 0 {
				d.MTASTSId = newID
			}
			out := cmd.OutOrStdout()
			if err := api.SyncMTAStsDNS(ctx, api.MTAStsDNSDeps{
				Zones:    repository.NewDNSZoneRepository(sharedDB),
				Records:  repository.NewDNSRecordRepository(sharedDB),
				Settings: repository.NewServerSettingsRepository(sharedDB),
			}, d); err != nil {
				fmt.Fprintf(out, "WARNING: %s MTA-STS DNS records not updated: %v\n", d.Name, err)
			}
			fmt.Fprintf(out, "%s MTA-STS=%v. The reconciler converges the certificate and the policy on the next pass.\n", d.Name, enable)
			return nil
		},
	}
	cmd.Flags().BoolVar(&enable, "enable", false, "enable MTA-STS")
	cmd.Flags().BoolVar(&disable, "disable", false, "disable MTA-STS")
	return cmd
}
