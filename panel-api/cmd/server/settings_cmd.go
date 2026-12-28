// `jabali settings get|set` (Gitea #539): a root-only CLI surface for
// inspecting and patching server settings without a browser session or raw
// SQL. Validation reuses settingsops.Validate and the nginx side effect reuses
// settingsops.NginxEffects — the exact rules and agent wire the REST PATCH
// applies (JAB-290). Side effects (postgres/docker/python installs, nginx
// reload) are dispatched SYNCHRONOUSLY here (unlike the REST handler's
// background goroutines) so the operator sees success/failure inline; the
// agent's own `nginx -t` gate is the second validation layer for nginx
// tunables. The remaining side effects (hostname/postgres/docker/python) are
// still mirrored from the REST handler rather than shared — JAB-294 folds those
// into settingsops. Mutations are CLI-audited as actor_kind=cli (#537).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/settingsops"
)

func newSettingsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "settings",
		Short: "Inspect and patch server settings (headless equivalent of /admin/settings)",
	}
	cmd.AddCommand(newSettingsGetCmd(), newSettingsSetCmd(), newSettingsKeysCmd(), newSettingsMailHostnameCmd())
	return cmd
}

func newSettingsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get",
		Short:   "Print current server settings (JSON or key=value)",
		Args:    cobra.NoArgs,
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			s, err := repository.NewServerSettingsRepository(sharedDB).Get(ctx)
			if err != nil {
				return fmt.Errorf("load settings: %w", err)
			}
			if jsonOutput {
				return printJSON(s) // honours json:"-" — secrets never printed
			}
			m, err := settingsToMap(s)
			if err != nil {
				return err
			}
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(cmd.OutOrStdout(), "%s=%v\n", k, m[k])
			}
			return nil
		},
	}
}

func newSettingsKeysCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "keys",
		Short: "List the settable keys for `settings set`",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			keys := make([]string, 0, len(settableKeys))
			for k := range settableKeys {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", k, settableKeys[k].help)
			}
			return nil
		},
	}
}

func newSettingsSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <key>=<value> [<key>=<value>...]",
		Short: "Patch one or more server settings (same validation + side effects as the UI)",
		Long: "Patch server settings. Unknown keys and invalid values are rejected. " +
			"Settings that drive host changes (postgres/docker/python installs, nginx " +
			"reload) apply synchronously and may take several minutes. Run `jabali " +
			"settings keys` for the full list of settable keys.",
		Args:    cobra.MinimumNArgs(1),
		PreRunE: requireDBAndAgent,
		RunE:    runSettingsSet,
	}
}

func runSettingsSet(cmd *cobra.Command, args []string) error {
	repo := repository.NewServerSettingsRepository(sharedDB)
	return runSettingsSetWithRepo(cmd, args, repo)
}

func runSettingsSetWithRepo(cmd *cobra.Command, args []string, repo repository.ServerSettingsRepository) error {
	ctx := cmd.Context()

	loadCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	s, err := repo.Get(loadCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("load settings: %w", err)
	}

	// Full pre-mutation snapshot. settingsops derives every host side effect
	// (optional modules + nginx) by diffing it against the merged settings.
	before := *s

	// Apply each key=value. Unknown key / bad value → hard error (criterion #4).
	for _, arg := range args {
		k, v, ok := strings.Cut(arg, "=")
		if !ok {
			return fmt.Errorf("argument %q is not key=value", arg)
		}
		k = strings.TrimSpace(k)
		def, known := settableKeys[k]
		if !known {
			return fmt.Errorf("unknown setting key %q (run `jabali settings keys`)", k)
		}
		if err := def.apply(s, v); err != nil {
			return fmt.Errorf("%s: %w", k, err)
		}
	}

	// Same validation the REST PATCH runs (settingsops owns it — JAB-290).
	if err := settingsops.Validate(s); err != nil {
		return fmt.Errorf("invalid settings: %w", err)
	}
	if err := settingsops.ValidateAdminEmailChange(before.AdminEmail, s.AdminEmail); err != nil {
		return fmt.Errorf("invalid settings: %w", err)
	}

	// REST precondition: tenant Docker requires the marketplace engine.
	if s.DockerAppsForUsersEnabled && !before.DockerAppsForUsersEnabled && !s.DockerMarketplaceEnabled {
		return fmt.Errorf("docker_apps_for_users_enabled requires docker_marketplace_enabled (enable the Docker marketplace first)")
	}
	// REST precondition (GH #2056): mail can't be turned on without DNS. The
	// CLI has no dns/mail setters today; the shared rule keeps it in step.
	if err := settingsops.CheckModuleDependencies(&before, s); err != nil {
		return err
	}
	auditMeta := settingsChangeAuditMeta(&before, s)

	if err := repo.Upsert(ctx, s); err != nil {
		return fmt.Errorf("persist settings: %w", err)
	}

	// Side effects, synchronous, in the REST order. A failure here means the DB
	// is updated but the host apply failed — report it explicitly (no silent
	// drift) and exit non-zero.
	if applyErr := applySettingsSideEffects(ctx, cmd, repo, s, before); applyErr != nil {
		cliAuditErrMeta(ctx, "server_settings.update", "server_settings", "1", nil, auditMeta)
		return applyErr
	}

	cliAuditOKMeta(ctx, "server_settings.update", "server_settings", "1", nil, auditMeta)
	for _, note := range addressChangeNotes(ctx, before, *s) {
		fmt.Fprintln(cmd.ErrOrStderr(), note)
	}
	if jsonOutput {
		return printJSON(s)
	}
	fmt.Fprintln(cmd.OutOrStdout(), "Settings updated.")
	return nil
}

func settingsChangeAuditMeta(before, after *models.ServerSettings) map[string]any {
	fields, switches := settingsops.ChangedFields(before, after)
	if len(fields) == 0 {
		return nil
	}
	return map[string]any{"fields": fields, "switches": switches}
}

// applySettingsSideEffects dispatches the agent calls the REST PATCH would,
// synchronously, with the REST per-operation timeouts. Returns the first
// failure (the DB is already persisted at this point). `before` is the full
// pre-change snapshot; settingsops derives every transition from it.
func applySettingsSideEffects(ctx context.Context, cmd *cobra.Command, repo repository.ServerSettingsRepository, s *models.ServerSettings, before models.ServerSettings) error {
	out := cmd.OutOrStdout()

	// Hostname → apply on the host. settingsops.HostnameEffects owns the calls
	// (the OS name, /etc/hosts and config.toml; the :443 landing vhost), shared
	// with the REST PATCH and the free-hostname claim; here synchronous like the
	// rest of this command so the operator sees the result inline. The calls are
	// independent, so a failed set_hostname still re-points the landing vhost;
	// the first failure is returned. The panel-cert reconciler reissues the
	// panel certificate for the new name on its next pass — same as the UI flow.
	var hostnameErr error
	for _, call := range settingsops.HostnameEffects(&before, s).Calls() {
		fmt.Fprintf(out, "Applying hostname change (%s %s)…\n", call.Method, s.Hostname)
		if err := dispatchSettingsAgentCall(ctx, call); err != nil && hostnameErr == nil {
			hostnameErr = fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
	}
	if hostnameErr != nil {
		return hostnameErr
	}

	// New nameserver addresses: PowerDNS binds them (a restart, only if one is
	// on this server and not listened on yet). Same call as the REST PATCH.
	if call := settingsops.NameserverAddrCall(&before, s); call != nil {
		fmt.Fprintln(out, "Binding PowerDNS to the nameserver addresses (dns.pdns_rebind)…")
		if err := dispatchSettingsAgentCall(ctx, *call); err != nil {
			return fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
	}

	// Optional-module lifecycle. settingsops.ModuleEffects owns every verb, its
	// params, timeout, and the failed-enable rollback decision (JAB-294), shared
	// with the REST PATCH. The CLI dispatches the subset it has setters for —
	// postgres, docker marketplace, tenant docker, python — synchronously (unlike
	// REST's best-effort goroutines) so the operator sees each result inline; the
	// execution policy stays this adapter's. The CLI consumes the ftp entry of
	// the generic module loop and FTPReapply; dns/mail/quota/security stay REST-only.
	plan := settingsops.ModuleEffects(&before, s)

	if call := plan.Postgres.Call; call != nil {
		fmt.Fprintf(out, "Applying Postgres change (%s) — this may take several minutes…\n", call.Method)
		if err := dispatchSettingsAgentCall(ctx, *call); err != nil {
			return fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
	}

	if call := plan.Docker.Call; call != nil {
		fmt.Fprintf(out, "Applying Docker marketplace change (%s) — this may take several minutes…\n", call.Method)
		if err := dispatchSettingsAgentCall(ctx, *call); err != nil {
			return fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
	}

	if call := plan.DockerTenant.Call; call != nil {
		fmt.Fprintf(out, "Applying tenant Docker change (%s enabled=%v) — this may take several minutes…\n", call.Method, s.DockerAppsForUsersEnabled)
		if err := dispatchSettingsAgentCall(ctx, *call); err != nil {
			// On a failed ENABLE, revert the flag so the DB reflects that host setup
			// did not happen. settingsops owns the decision (RevertOnFailure);
			// the repo write is this adapter's (mirrors the REST revert).
			if plan.DockerTenant.RevertOnFailure {
				rctx, rcancel := context.WithTimeout(context.Background(), 15*time.Second)
				if cur, gerr := repo.Get(rctx); gerr == nil && cur != nil {
					cur.DockerAppsForUsersEnabled = false
					_ = repo.Upsert(rctx, cur)
				}
				rcancel()
				return fmt.Errorf("DB updated, but %s failed (flag reverted): %w", call.Method, err)
			}
			return fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
	}

	if call := plan.Python.Call; call != nil {
		fmt.Fprintln(out, "Installing Python app runtime — this may take several minutes…")
		if err := dispatchSettingsAgentCall(ctx, *call); err != nil {
			return fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
	}

	applyModuleCall := func(key string, call *settingsops.AgentCall) error {
		if call == nil {
			return nil
		}
		switch {
		case key == "ftp" && call.Method == "system.module.install":
			fmt.Fprintln(out, "Installing the FTP server (system.module.install) — this may take a few minutes…")
		case key == "ftp" && call.Method == "ftp.disable":
			fmt.Fprintln(out, "Turning the FTP server off (ftp.disable)…")
		default:
			fmt.Fprintf(out, "Applying %s module change (%s)…\n", key, call.Method)
		}
		if err := dispatchSettingsAgentCall(ctx, *call); err != nil {
			if call.Method == "ftp.disable" {
				return fmt.Errorf("DB updated, but %s failed (the panel retries the shutdown on its next pass): %w", call.Method, err)
			}
			return fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
		return nil
	}
	for _, module := range plan.Modules {
		// REST checks through the agent that DNS is installed and running before mail enable; CLI skips non-FTP transitions until setters add those checks.
		if module.Key != "ftp" {
			continue
		}
		if err := applyModuleCall(module.Key, module.Call); err != nil {
			return err
		}
	}
	if err := applyModuleCall("ftp", plan.FTPReapply.Call); err != nil {
		return err
	}

	// Exchange: Stalwart's switch, the same call as the REST PATCH. The mail
	// vhosts gain or lose their Exchange routes on the reconciler's next pass.
	if call := settingsops.ExchangeEffect(&before, s); call != nil {
		fmt.Fprintf(out, "Setting Exchange in Stalwart (%s enabled=%v)…\n", call.Method, s.MailExchangeEnabled)
		if err := dispatchSettingsAgentCall(ctx, *call); err != nil {
			return fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
	}

	// nginx tunables. settingsops owns the wire (method/params/timeout), shared
	// with the REST PATCH (JAB-290). The CLI has no cache-capacity setters, so
	// Cache stays false; nginxDirty is the touched signal. Dispatch is
	// synchronous (unlike REST's best-effort goroutine) so the operator sees the
	// result inline — the CLI's execution policy stays in this adapter.
	nginxPlan := settingsops.NginxEffects(&before, s, settingsops.NginxTouched{Tunables: nginxDirty})
	if call := nginxPlan.Tunables.Call; call != nil {
		fmt.Fprintln(out, "Applying nginx tunables (validated with nginx -t)…")
		if err := dispatchSettingsAgentCall(ctx, *call); err != nil {
			return fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
	}

	// Support chat: the panel CSP allows the chat's origin while it is on in
	// either panel. settingsops owns the wire and the revert decision, shared
	// with the REST PATCH; a failed enable puts both switches back, as there.
	chatPlan := settingsops.SupportChatEffect(&before, s, supportChatDirty)
	if call := chatPlan.Call; call != nil {
		fmt.Fprintln(out, "Applying the panel CSP for the support chat (validated with nginx -t)…")
		if err := dispatchSettingsAgentCall(ctx, *call); err != nil {
			if chatPlan.RevertOnFailure {
				rctx, rcancel := context.WithTimeout(context.Background(), 15*time.Second)
				if cur, gerr := repo.Get(rctx); gerr == nil && cur != nil {
					cur.SupportChatAdmin = before.SupportChatAdmin
					cur.SupportChatClients = before.SupportChatClients
					_ = repo.Upsert(rctx, cur)
				}
				rcancel()
				return fmt.Errorf("DB updated, but %s failed (support chat switched back): %w", call.Method, err)
			}
			return fmt.Errorf("DB updated, but %s failed: %w", call.Method, err)
		}
	}
	return nil
}

// lookupDefaultIP is the IP pool's default address for a family ("ipv4",
// "ipv6"), "" when there is none (a var so tests can stand in for the DB).
var lookupDefaultIP = func(ctx context.Context, family string) string {
	ip, err := repository.NewManagedIPRepository(sharedDB).FindDefaultByFamily(ctx, family)
	if err != nil {
		return ""
	}
	return ip.Address
}

// addressChangeNotes tells the operator what follows a change of the server's
// addresses or nameservers, and what of an IP move is still undone: the IP
// pool's default (step 1 of the move, docs/site/admin/ip-addresses.md) still
// on another address, or a nameserver address left on the old public IPv4.
func addressChangeNotes(ctx context.Context, before, after models.ServerSettings) []string {
	if before.PublicIPv4 == after.PublicIPv4 && before.PublicIPv6 == after.PublicIPv6 &&
		before.NS1Name == after.NS1Name && before.NS1IPv4 == after.NS1IPv4 &&
		before.NS2Name == after.NS2Name && before.NS2IPv4 == after.NS2IPv4 {
		return nil
	}
	notes := []string{"DNS zones pick up the new addresses and nameserver names on the panel's next reconcile pass (about a minute)."}
	for _, f := range []struct{ family, old, cur string }{
		{"ipv4", before.PublicIPv4, after.PublicIPv4},
		{"ipv6", before.PublicIPv6, after.PublicIPv6},
	} {
		if f.cur == "" || sameIP(f.old, f.cur) {
			continue
		}
		if def := lookupDefaultIP(ctx, f.family); def != "" && !sameIP(def, f.cur) {
			notes = append(notes, fmt.Sprintf("Warning: the IP pool's default %s is still %s, so domains on Default still serve there. "+
				"Promote %s too: jabali ip list, then jabali ip update <id> --default (jabali ip add %s first if it isn't listed).",
				f.family, def, f.cur, f.cur))
		}
	}
	if before.PublicIPv4 != "" && after.PublicIPv4 != "" && !sameIP(before.PublicIPv4, after.PublicIPv4) {
		for _, ns := range []struct{ key, addr string }{{"ns1_ipv4", after.NS1IPv4}, {"ns2_ipv4", after.NS2IPv4}} {
			if sameIP(ns.addr, before.PublicIPv4) {
				notes = append(notes, fmt.Sprintf("Warning: %s is still the old address %s. If the nameserver moved too: jabali settings set %s=%s",
					ns.key, ns.addr, ns.key, after.PublicIPv4))
			}
		}
	}
	return notes
}

// sameIP compares two addresses as addresses (2001:db8::1 == 2001:DB8:0::1).
func sameIP(a, b string) bool {
	if a == b {
		return true
	}
	pa, pb := net.ParseIP(a), net.ParseIP(b)
	return pa != nil && pb != nil && pa.Equal(pb)
}

// dispatchSettingsAgentCall executes one settingsops.AgentCall synchronously via
// the shared agent. It is a package var so tests can substitute a recorder
// (sharedAgent is a concrete *agent.Client, not an interface).
var dispatchSettingsAgentCall = func(ctx context.Context, call settingsops.AgentCall) error {
	return callAgentTimeout(ctx, call.Timeout, call.Method, call.Params)
}

func callAgentTimeout(ctx context.Context, d time.Duration, method string, params map[string]any) error {
	cctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	raw, err := sharedAgent.Call(cctx, method, params)
	if err == nil {
		// The CLI runs this synchronously, so a classical fallback is shown here.
		if reason := settingsops.PostQuantumFallbackReason(params, raw); reason != "" {
			fmt.Fprintln(os.Stderr, "warning: nginx post-quantum TLS not active: "+reason)
		}
	}
	return err
}

// nginxDirty is set by any nginx-key setter so the nginx side effect fires.
// Reset is unnecessary: each CLI process applies a single `set`.
var nginxDirty bool

// supportChatDirty is set by either support-chat setter so the panel CSP side
// effect fires, also when the value doesn't change (a re-save re-applies).
var supportChatDirty bool

// settingDef is one settable key: a human help string and a parser/setter.
type settingDef struct {
	help  string
	apply func(s *models.ServerSettings, raw string) error
}

// lookupSettingsPackage resolves a package name or ID for default_package (a
// var so tests can stand in for the database).
var lookupSettingsPackage = func(ctx context.Context, nameOrID string) (*models.HostingPackage, error) {
	return resolvePackage(ctx, packageRepoFromDB(), nameOrID)
}

func parseBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on", "enable", "enabled":
		return true, nil
	case "false", "0", "no", "off", "disable", "disabled":
		return false, nil
	}
	return false, fmt.Errorf("invalid boolean %q (use true/false)", raw)
}

func boolKey(help string, set func(*models.ServerSettings, bool)) settingDef {
	return settingDef{help: help, apply: func(s *models.ServerSettings, raw string) error {
		b, err := parseBool(raw)
		if err != nil {
			return err
		}
		set(s, b)
		return nil
	}}
}

func strKey(help string, set func(*models.ServerSettings, string)) settingDef {
	return settingDef{help: help, apply: func(s *models.ServerSettings, raw string) error {
		set(s, strings.TrimSpace(raw))
		return nil
	}}
}

func nginxStrKey(help string, set func(*models.ServerSettings, string)) settingDef {
	return settingDef{help: help, apply: func(s *models.ServerSettings, raw string) error {
		set(s, strings.TrimSpace(raw))
		nginxDirty = true
		return nil
	}}
}

func supportChatKey(help string, set func(*models.ServerSettings, bool)) settingDef {
	return settingDef{help: help, apply: func(s *models.ServerSettings, raw string) error {
		b, err := parseBool(raw)
		if err != nil {
			return err
		}
		set(s, b)
		supportChatDirty = true
		return nil
	}}
}

func nginxBoolKey(help string, set func(*models.ServerSettings, bool)) settingDef {
	return settingDef{help: help, apply: func(s *models.ServerSettings, raw string) error {
		b, err := parseBool(raw)
		if err != nil {
			return err
		}
		set(s, b)
		nginxDirty = true
		return nil
	}}
}

// settableKeys is the registry. Intentionally a SUBSET of the full model —
// the keys with clear CLI semantics + the acceptance-criteria toggles/tunables.
// It is NOT full-model coverage (branding/colors/VAPID/etc. stay UI-only).
var settableKeys = map[string]settingDef{
	// hostname: the one field that previously had NO CLI writer, so the
	// free-hostname (JAB-213) conversion couldn't be driven headlessly — the
	// panel only serves on a name once its stored hostname is that name, and
	// that write lived only behind the settings PATCH / free-hostname claim
	// endpoints (admin session). Setting it here runs the same host apply
	// (settingsops.HostnameEffects) the REST PATCH fires; the panel-cert reconciler then
	// reissues the panel cert for the new name, exactly as the UI path does.
	// FQDN-format validation is enforced by settingsops.Validate below.
	"hostname": settingDef{
		help: "panel hostname / FQDN (applies to the OS, /etc/hosts, config.toml and the landing vhost; the panel-cert reconciler reissues the cert)",
		apply: func(s *models.ServerSettings, raw string) error {
			v := strings.TrimSpace(raw)
			if v == "" {
				return fmt.Errorf("hostname cannot be empty")
			}
			s.Hostname = v
			return nil
		},
	},
	"panel_extra_hostnames": settingDef{
		help: "extra hostnames that serve the panel through a proxy or tunnel, comma-separated; empty turns it off",
		apply: func(s *models.ServerSettings, raw string) error {
			v, err := settingsops.NormalizePanelExtraHostnames(raw, s.Hostname)
			if err != nil {
				return err
			}
			s.PanelExtraHostnames = v
			return nil
		},
	},
	"default_package": settingDef{
		help: "hosting package (name or ID) a migration gives a user it creates without a target package; empty = none",
		apply: func(s *models.ServerSettings, raw string) error {
			v := strings.TrimSpace(raw)
			if v == "" {
				s.DefaultPackageID = nil
				return nil
			}
			p, err := lookupSettingsPackage(context.Background(), v)
			if err != nil {
				return err
			}
			s.DefaultPackageID = &p.ID
			return nil
		},
	},
	"postgres_enabled":              boolKey("enable/disable Postgres (installs/stops the engine)", func(s *models.ServerSettings, b bool) { s.PostgresEnabled = b }),
	"webmail_enabled":               boolKey("enable/disable webmail (DB flag)", func(s *models.ServerSettings, b bool) { s.WebmailEnabled = b }),
	"docker_marketplace_enabled":    boolKey("enable/disable the Docker marketplace (installs/stops Docker)", func(s *models.ServerSettings, b bool) { s.DockerMarketplaceEnabled = b }),
	"docker_apps_for_users_enabled": boolKey("enable/disable tenant Docker apps (runs host tenant setup)", func(s *models.ServerSettings, b bool) { s.DockerAppsForUsersEnabled = b }),
	"python_apps_enabled":           boolKey("enable/disable Python apps (installs the runtime on enable)", func(s *models.ServerSettings, b bool) { s.PythonAppsEnabled = b }),
	"mail_exchange":                 boolKey("Exchange protocols (MAPI over HTTP, EWS, ActiveSync) on every mail.<domain>, on/off", func(s *models.ServerSettings, b bool) { s.MailExchangeEnabled = b }),
	"node_apps_enabled":             boolKey("enable/disable Node.js apps (DB flag; Node.js 22 is already installed)", func(s *models.ServerSettings, b bool) { s.NodeAppsEnabled = b }),
	"automation_api_public_enabled": boolKey("also serve the signed Automation API (/api/v1/automation/) on :443; the reconciler writes the nginx include within a minute", func(s *models.ServerSettings, b bool) { s.AutomationApiPublicEnabled = b }),
	"ftp_enabled":                   boolKey("turn the FTP server (vsftpd, FTPS) on or off; off shuts it down hard and the panel keeps it closed", func(s *models.ServerSettings, b bool) { s.FTPEnabled = b }),
	"tenant_domain_options_enabled": boolKey("expose per-domain options to tenants (DB flag)", func(s *models.ServerSettings, b bool) { s.TenantDomainOptionsEnabled = b }),
	// Ask Jabali support chat (#2146): the panel CSP allows the chat's origin
	// while either switch is on (agent nginx.panel_csp.apply).
	"support_chat_admin":   supportChatKey("Ask Jabali support chat in the admin panel (updates the panel CSP)", func(s *models.ServerSettings, b bool) { s.SupportChatAdmin = b }),
	"support_chat_clients": supportChatKey("Ask Jabali support chat in the client panels (updates the panel CSP)", func(s *models.ServerSettings, b bool) { s.SupportChatClients = b }),
	"release_channel": settingDef{
		help: "release channel: stable|development (GUI Updates page shares this contract)",
		apply: func(s *models.ServerSettings, raw string) error {
			v := strings.TrimSpace(raw)
			if v != "stable" && v != "development" {
				return fmt.Errorf("must be stable|development")
			}
			s.ReleaseChannel = v
			return nil
		},
	},
	// GH #2131: secondary DNS servers allowed to transfer every hosted zone
	// and sent a NOTIFY when one changes. Same normalization as the REST
	// PATCH; settingsops.Validate checks each address.
	"dns_secondary_ips": strKey("secondary DNS server IPs for AXFR + NOTIFY, comma-separated (empty clears)", func(s *models.ServerSettings, v string) {
		s.DNSSecondaryIPs = settingsops.NormalizeIPList(v)
	}),
	// GH #2846: server default for new domains. A domain on "Default" follows
	// it; a domain set to Yes or No keeps its own choice.
	"dns_subdomain_in_parent_zone": boolKey("publish a subdomain's DNS records in its parent's zone, for domains on Default (on/off)", func(s *models.ServerSettings, b bool) { s.DNSSubdomainInParentZone = b }),
	// Server addresses and nameservers: what the REST PATCH sets on Settings →
	// DNS / General. settingsops.Validate checks them; the reconciler moves the
	// records that name the server (mail A/AAAA, SPF, in-zone ns1/ns2 A) and
	// re-pushes every zone with the new NS names on its next pass, as after the
	// PATCH. A new nameserver address rebinds PowerDNS (applySettingsSideEffects).
	"public_ipv4": strKey("the server's public IPv4 (mail A, SPF; change the IP pool's default first)", func(s *models.ServerSettings, v string) { s.PublicIPv4 = v }),
	"public_ipv6": strKey("the server's public IPv6 (mail AAAA, SPF; empty clears)", func(s *models.ServerSettings, v string) { s.PublicIPv6 = v }),
	"ns1_name":    strKey("primary nameserver name, e.g. ns1.example.com", func(s *models.ServerSettings, v string) { s.NS1Name = v }),
	"ns1_ipv4":    strKey("primary nameserver IPv4", func(s *models.ServerSettings, v string) { s.NS1IPv4 = v }),
	"ns2_name":    strKey("secondary nameserver name, e.g. ns2.example.com", func(s *models.ServerSettings, v string) { s.NS2Name = v }),
	"ns2_ipv4":    strKey("secondary nameserver IPv4", func(s *models.ServerSettings, v string) { s.NS2IPv4 = v }),
	"dns_user_record_policy_preset": settingDef{
		help: "set the DNS user-record policy from a named preset (e.g. hosting-safe, locked-down)",
		apply: func(s *models.ServerSettings, raw string) error {
			pol, ok := models.DNSPolicyPreset(strings.TrimSpace(raw))
			if !ok {
				return fmt.Errorf("unknown DNS policy preset %q", raw)
			}
			s.DNSUserRecordPolicy = pol
			return nil
		},
	},
	// nginx tunables (criterion #3) — validated by settingsops.Validate.
	"nginx_client_max_body_size":  nginxStrKey("nginx client_max_body_size (e.g. 50m)", func(s *models.ServerSettings, v string) { s.NginxClientMaxBodySize = v }),
	"nginx_keepalive_timeout":     nginxStrKey("nginx keepalive_timeout (e.g. 65s)", func(s *models.ServerSettings, v string) { s.NginxKeepaliveTimeout = v }),
	"nginx_server_tokens":         nginxBoolKey("nginx server_tokens on/off", func(s *models.ServerSettings, b bool) { s.NginxServerTokens = b }),
	"nginx_gzip":                  nginxBoolKey("nginx gzip on/off", func(s *models.ServerSettings, b bool) { s.NginxGzip = b }),
	"nginx_post_quantum_tls":      nginxBoolKey("nginx post-quantum TLS (X25519MLKEM768) on/off", func(s *models.ServerSettings, b bool) { s.NginxPostQuantumTLS = b }),
	"nginx_client_body_timeout":   nginxStrKey("nginx client_body_timeout (e.g. 60s)", func(s *models.ServerSettings, v string) { s.NginxClientBodyTimeout = v }),
	"nginx_client_header_timeout": nginxStrKey("nginx client_header_timeout (e.g. 60s)", func(s *models.ServerSettings, v string) { s.NginxClientHeaderTimeout = v }),
	"nginx_send_timeout":          nginxStrKey("nginx send_timeout (e.g. 60s)", func(s *models.ServerSettings, v string) { s.NginxSendTimeout = v }),
	"nginx_proxy_connect_timeout": nginxStrKey("nginx proxy_connect_timeout (e.g. 60s)", func(s *models.ServerSettings, v string) { s.NginxProxyConnectTimeout = v }),
	"nginx_proxy_read_timeout":    nginxStrKey("nginx proxy_read_timeout (e.g. 60s)", func(s *models.ServerSettings, v string) { s.NginxProxyReadTimeout = v }),
	"nginx_proxy_send_timeout":    nginxStrKey("nginx proxy_send_timeout (e.g. 60s)", func(s *models.ServerSettings, v string) { s.NginxProxySendTimeout = v }),
	"nginx_worker_processes":      nginxStrKey("nginx worker_processes ('auto' or 1-99)", func(s *models.ServerSettings, v string) { s.NginxWorkerProcesses = v }),
	"nginx_proxy_allow_internal":  boolKey("let proxy_pass rules target loopback/private addresses (DB flag)", func(s *models.ServerSettings, b bool) { s.NginxProxyAllowInternal = b }),
	"nginx_custom_http":           nginxStrKey("nginx custom http{} snippet (<=4000 chars)", func(s *models.ServerSettings, v string) { s.NginxCustomHTTP = v }),
	"nginx_worker_connections": settingDef{
		help: "nginx worker_connections (<=1048576)",
		apply: func(s *models.ServerSettings, raw string) error {
			n, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 32)
			if err != nil {
				return fmt.Errorf("invalid uint %q", raw)
			}
			s.NginxWorkerConnections = uint32(n)
			nginxDirty = true
			return nil
		},
	},
}

// settingsToMap renders settings as a flat key→value map via JSON, so the
// table form inherits the model's json tags (json:"-" secrets stay hidden).
func settingsToMap(s *models.ServerSettings) (map[string]any, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("marshal settings: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode settings: %w", err)
	}
	return m, nil
}
