package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/phpext"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ioncube"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/phppoolops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

func newPHPCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "php",
		Short: "PHP version + extension + per-user pool management",
	}
	cmd.AddCommand(
		newPHPVersionCmd(),
		newPHPExtCmd(),
		newPHPPoolCmd(),
	)
	return cmd
}

func newPHPVersionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Manage installed PHP versions",
	}
	cmd.AddCommand(
		newPHPVersionListCmd(),
		newPHPVersionInstallCmd(),
		newPHPVersionReloadCmd(),
		newPHPVersionDefaultCmd(),
	)
	return cmd
}

// newPHPVersionDefaultCmd sets the server default PHP version (GH #2698). The
// API route POST /admin/php/versions/:version/default runs the same
// phppoolops.SetServerDefault.
func newPHPVersionDefaultCmd() *cobra.Command {
	var moveExisting bool
	cmd := &cobra.Command{
		Use:   "default <version>",
		Short: "Set the server default PHP version (new accounts get it)",
		Long: "Set the server default PHP version. New accounts get it. Existing accounts keep " +
			"their version unless --move-existing is given: that also switches every account " +
			"whose default pool is on the old default to <version>. Per-domain PHP versions " +
			"and a tenant's own CLI choice are not changed.",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			version := args[0]
			if !phppoolops.IsSupportedPHPVersion(version) {
				return fmt.Errorf("unsupported version: %s", version)
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			raw, err := sharedAgent.Call(ctx, "php.version.status", map[string]any{})
			if err != nil {
				return fmt.Errorf("php.version.status: %w", err)
			}
			var status struct {
				Versions []phppoolops.VersionState `json:"versions"`
			}
			if err := json.Unmarshal(raw, &status); err != nil {
				return fmt.Errorf("parse php.version.status: %w", err)
			}
			if !phppoolops.ReadyForDefault(status.Versions, version) {
				return fmt.Errorf("version %s is not installed and running", version)
			}
			settingsRepo := repository.NewServerSettingsRepository(sharedDB)
			settings, err := settingsRepo.Get(ctx)
			if err != nil && !errors.Is(err, repository.ErrNotFound) {
				return fmt.Errorf("load settings: %w", err)
			}
			if settings == nil {
				settings = &models.ServerSettings{ID: 1}
			}
			deps := phppoolops.DefaultVersionDeps{
				Settings: settingsRepo,
				Pools:    repository.NewPHPPoolRepository(sharedDB),
				Users:    repository.NewUserRepository(sharedDB),
			}
			from := phppoolops.MoveSource(settings) // SetServerDefault overwrites the saved default
			moved, skipped, err := phppoolops.SetServerDefault(ctx, deps, settings, version, moveExisting)
			if err != nil {
				return err
			}
			cliAuditOK(ctx, "php.default_set", "php_version", version, nil)
			note := ""
			if moveExisting {
				note = phppoolops.AlreadyDefaultHint(ctx, deps.Pools, from, version)
			}
			if jsonOutput {
				out := map[string]any{"default_version": version}
				if moveExisting {
					out["moved"] = moved
					out["skipped"] = skipped
				}
				if note != "" {
					out["note"] = note
				}
				return printJSON(out)
			}
			fmt.Printf("Default PHP is now %s for new accounts.\n", version)
			if moveExisting {
				writeDefaultMoveReport(os.Stdout, version, moved, skipped, note)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&moveExisting, "move-existing", false, "also switch every account whose default pool is on the old default to this version")
	return cmd
}

// writeDefaultMoveReport prints the result of `jabali php version default
// --move-existing`: the accounts moved, the INI overrides a merged pool
// brought along, the accounts skipped, and note (AlreadyDefaultHint) if set.
func writeDefaultMoveReport(w io.Writer, version string, moved []phppoolops.MovedAccount, skipped []phppoolops.SkippedAccount, note string) {
	fmt.Fprintf(w, "Moved %d account(s) to PHP %s.\n", len(moved), version)
	for _, account := range moved {
		if account.MergedPoolID == "" {
			continue
		}
		fmt.Fprintf(w, "  %s: merged its separate PHP %s pool\n", account.Username, version)
		if len(account.CarriedIniOverrides) > 0 {
			fmt.Fprintf(w, "    carried %d INI override(s) from the PHP %s pool", len(account.CarriedIniOverrides), version)
			if len(account.ReplacedIniOverrides) > 0 {
				fmt.Fprintf(w, "; replaced: %s", strings.Join(account.ReplacedIniOverrides, ", "))
			}
			fmt.Fprintln(w)
		}
	}
	for _, sk := range skipped {
		fmt.Fprintf(w, "Skipped %s (%s): %s\n", sk.Username, sk.UserID, sk.Reason)
	}
	if note != "" {
		fmt.Fprintln(w, note)
	}
}

func newPHPVersionListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List installed PHP versions",
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			raw, err := sharedAgent.Call(ctx, "php.version.list", map[string]any{})
			if err != nil {
				return fmt.Errorf("php.version.list: %w", err)
			}
			var resp struct {
				Versions []string `json:"versions"`
			}
			_ = json.Unmarshal(raw, &resp)
			if jsonOutput {
				return printJSON(resp)
			}
			if len(resp.Versions) == 0 {
				fmt.Println("No PHP versions installed.")
				return nil
			}
			for _, v := range resp.Versions {
				fmt.Println(v)
			}
			return nil
		},
	}
}

func newPHPVersionInstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "install <version>",
		Short:   "Install a PHP version (e.g. 8.4) — installs base + required extensions, starts php<v>-fpm",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Minute)
			defer cancel()
			raw, err := sharedAgent.Call(ctx, "php.version.install", map[string]any{"version": args[0]})
			if err != nil {
				return fmt.Errorf("php.version.install: %w", err)
			}
			var resp struct {
				Version    string `json:"version"`
				Installed  bool   `json:"installed"`
				FPMRunning bool   `json:"fpm_running"`
			}
			_ = json.Unmarshal(raw, &resp)
			if jsonOutput {
				return printJSON(resp)
			}
			cliAuditOK(ctx, "php.version_install", "php_version", resp.Version, nil)
			fmt.Printf("PHP %s installed=%t fpm_running=%t\n", resp.Version, resp.Installed, resp.FPMRunning)
			return nil
		},
	}
}

func newPHPVersionReloadCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "reload <version>",
		Short:   "Reload php<v>-fpm.service (zero-downtime SIGUSR2)",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			if _, err := sharedAgent.Call(ctx, "php.version.reload", map[string]any{"version": args[0]}); err != nil {
				return fmt.Errorf("php.version.reload: %w", err)
			}
			if jsonOutput {
				return printJSON(map[string]any{"version": args[0], "reloaded": true})
			}
			fmt.Printf("Reloaded php%s-fpm.\n", args[0])
			return nil
		},
	}
}

func newPHPExtCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ext",
		Short: "Manage PHP extensions (server-wide per PHP version)",
	}
	cmd.AddCommand(
		newPHPExtListCmd(),
		newPHPExtApplyCmd("install", "Install (apt) an extension package"),
		newPHPExtApplyCmd("remove", "Remove (apt) an extension package"),
		newPHPExtApplyCmd("enable", "Enable an installed extension via phpenmod"),
		newPHPExtApplyCmd("disable", "Disable an installed extension via phpdismod"),
	)
	return cmd
}

func newPHPExtListCmd() *cobra.Command {
	var version string
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List PHP extensions and their installed/enabled state for a version",
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			raw, err := sharedAgent.Call(ctx, "php.ext.list", map[string]any{"version": version})
			if err != nil {
				return fmt.Errorf("php.ext.list: %w", err)
			}
			var resp struct {
				Version    string `json:"version"`
				Extensions []struct {
					Name      string `json:"name"`
					Installed bool   `json:"installed"`
					Enabled   bool   `json:"enabled"`
					BuiltIn   bool   `json:"built_in"`
				} `json:"extensions"`
			}
			_ = json.Unmarshal(raw, &resp)
			if jsonOutput {
				return printJSON(resp)
			}
			fmt.Printf("PHP %s extensions:\n", resp.Version)
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tINSTALLED\tENABLED\tBUILT_IN")
			for _, e := range resp.Extensions {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", e.Name, boolYN(e.Installed), boolYN(e.Enabled), boolYN(e.BuiltIn))
			}
			// ionCube is composed in (not a dpkg extension) — mirror the HTTP
			// list so the CLI shows the same row.
			if ioncube.ValidVersion(version) {
				inst, en := ioncubeVersionStateCLI(ctx, version)
				fmt.Fprintf(w, "ioncube\t%s\t%s\t%s\n", boolYN(inst), boolYN(en), boolYN(false))
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "PHP version (e.g. 8.4) (required)")
	_ = cmd.MarkFlagRequired("version")
	return cmd
}

func newPHPExtApplyCmd(action, short string) *cobra.Command {
	var version string
	cmd := &cobra.Command{
		Use:     action + " <ext>",
		Short:   short,
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()
			// ionCube is not a dpkg extension — it appears as a row in the
			// extension list but its actions route to the loader RPCs (parity
			// with the HTTP ext-apply path in php_extensions.go). panel-api
			// fetches the loader (ADR-0050); the agent installs the verified .so.
			if args[0] == "ioncube" {
				return applyIonCubeCLI(ctx, version, action)
			}
			// Built-ins are compiled into php<v>-common (always loaded).
			// Agent has no mods-available file to enable/disable, so the
			// agent call would fail with a misleading "ini file doesn't
			// exist" error. Reject early with a clear message.
			if action == "enable" || action == "disable" {
				if spec, ok := phpext.Lookup(args[0]); ok && spec.BuiltIn {
					return fmt.Errorf("extension %q is built into PHP — already loaded, cannot %s", args[0], action)
				}
			}
			raw, err := sharedAgent.Call(ctx, "php.ext.apply", map[string]any{
				"version": version,
				"ext":     args[0],
				"action":  action,
			})
			if err != nil {
				return fmt.Errorf("php.ext.apply (%s): %w", action, err)
			}
			var resp struct {
				Version   string `json:"version"`
				Ext       string `json:"ext"`
				Installed bool   `json:"installed"`
				Enabled   bool   `json:"enabled"`
				LastError string `json:"last_error,omitempty"`
			}
			_ = json.Unmarshal(raw, &resp)
			if jsonOutput {
				return printJSON(resp)
			}
			cliAuditOK(ctx, "php.ext_apply", "php_extension", resp.Ext, nil)
			fmt.Printf("php%s %s %s: installed=%t enabled=%t\n", resp.Version, action, resp.Ext, resp.Installed, resp.Enabled)
			if resp.LastError != "" {
				fmt.Printf("  warning: %s\n", resp.LastError)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "PHP version (required)")
	_ = cmd.MarkFlagRequired("version")
	return cmd
}

// ioncubeVersionStateCLI reads live ionCube status for the list command.
// Best-effort: a status hiccup renders the row as not-installed/not-enabled.
func ioncubeVersionStateCLI(ctx context.Context, version string) (installed, enabled bool) {
	raw, err := sharedAgent.Call(ctx, "php.ioncube.status", nil)
	if err != nil {
		return false, false
	}
	var status struct {
		InstalledVersions []string `json:"installed_versions"`
		EnabledVersions   []string `json:"enabled_versions"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return false, false
	}
	for _, v := range status.InstalledVersions {
		if v == version {
			installed = true
		}
	}
	for _, v := range status.EnabledVersions {
		if v == version {
			enabled = true
		}
	}
	return installed, enabled
}

// applyIonCubeCLI routes an ext-apply action for the ionCube pseudo-extension
// to the loader RPCs. Mirrors applyIonCube in panel-api/internal/api so the CLI
// and HTTP paths behave identically.
func applyIonCubeCLI(ctx context.Context, version, action string) error {
	if !ioncube.ValidVersion(version) {
		return fmt.Errorf("ionCube loader not offered for PHP %s (supported: %v)", version, ioncube.SupportedVersions())
	}
	var raw json.RawMessage
	var err error
	switch action {
	case "install":
		sum, serr := ioncube.SHA256For(version)
		if serr != nil {
			return serr
		}
		fetchCtx, fcancel := context.WithTimeout(ctx, 2*time.Minute)
		data, ferr := ioncube.Fetcher{}.FetchLoader(fetchCtx, version)
		fcancel()
		if ferr != nil {
			return fmt.Errorf("fetch ionCube loader: %w", ferr)
		}
		raw, err = sharedAgent.Call(ctx, "php.ioncube.install", map[string]any{
			"version": version, "sha256": sum, "so_b64": base64.StdEncoding.EncodeToString(data),
		})
	case "remove":
		raw, err = sharedAgent.Call(ctx, "php.ioncube.uninstall", map[string]any{"version": version})
	case "enable", "disable":
		raw, err = sharedAgent.Call(ctx, "php.ioncube.server_set", map[string]any{
			"version": version, "enabled": action == "enable",
		})
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	if err != nil {
		return fmt.Errorf("php.ioncube.%s: %w", action, err)
	}
	if jsonOutput {
		var v any
		_ = json.Unmarshal(raw, &v)
		return printJSON(v)
	}
	cliAuditOK(ctx, "php.ioncube_"+action, "php_extension", "ioncube@"+version, nil)
	fmt.Printf("php%s %s ioncube: ok\n", version, action)
	return nil
}

func newPHPPoolCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pool",
		Short: "Per-user PHP-FPM pool",
	}
	cmd.AddCommand(
		newPHPPoolGetCmd(),
		newPHPPoolSetCmd(),
		newPHPPoolReapplyAllCmd(),
		newPHPPoolListCmd(),
		newPHPPoolCreateCmd(),
		newPHPPoolDeleteCmd(),
		newPHPPoolIniCmd(),
	)
	return cmd
}

// newPHPPoolReapplyAllCmd — `jabali php pool reapply-all`.
//
// Forces every active per-user pool to be re-rendered from the CURRENT
// /etc/jabali-panel/php-pool.conf.tmpl on the next reconciler tick, by
// flipping its status active -> pending (the reconciler reapplies any
// pending pool, rebuilding the conf + reloading FPM). This is how a
// template change (e.g. the GH #401 disable_functions hardening) reaches
// EXISTING tenants — ReconcilePHPPools otherwise skips active pools, so a
// template edit only affects newly-created pools without this.
//
// `jabali update` runs this after syncing the template. Idempotent + safe
// to run manually; pools self-heal back to active within one tick (~60s).
func newPHPPoolReapplyAllCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "reapply-all",
		Short:   "Mark all active pools pending so the reconciler re-renders them from the current template",
		Args:    cobra.NoArgs,
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()
			n, err := markActivePoolsPending(ctx, repository.NewPHPPoolRepository(sharedDB))
			if err != nil {
				return err
			}
			fmt.Printf("marked %d active pool(s) pending; reconciler will re-render them from the template\n", n)
			return nil
		},
	}
}

func newPHPPoolGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <user>",
		Short:   "Show a user's PHP pool",
		Args:    cobra.ExactArgs(1),
		PreRunE: requireDB,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
			defer cancel()
			u, err := resolveUser(ctx, args[0])
			if err != nil {
				return err
			}
			pool, err := repository.NewPHPPoolRepository(sharedDB).FindByUserID(ctx, u.ID)
			if err != nil {
				if errors.Is(err, repository.ErrNotFound) {
					return fmt.Errorf("no pool for user %s", derefStr(u.Username))
				}
				return fmt.Errorf("get pool: %w", err)
			}
			if jsonOutput {
				return printJSON(pool)
			}
			fmt.Printf("Pool ID:     %s\n", pool.ID)
			fmt.Printf("User:        %s (%s)\n", derefStr(u.Username), u.ID)
			fmt.Printf("PHP version: %s\n", pool.PHPVersion)
			return nil
		},
	}
}

func newPHPPoolSetCmd() *cobra.Command {
	var (
		userLookup string
		version    string
	)
	cmd := &cobra.Command{
		Use:     "set",
		Short:   "Set a user's PHP version (reconciler regenerates pool conf)",
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			u, err := resolveUser(ctx, userLookup)
			if err != nil {
				return err
			}
			repo := repository.NewPHPPoolRepository(sharedDB)
			pool, err := repo.FindByUserID(ctx, u.ID)
			if err != nil && !errors.Is(err, repository.ErrNotFound) {
				return fmt.Errorf("get pool: %w", err)
			}
			created := false
			if pool == nil {
				pool = &models.PHPPool{
					ID:                        ids.NewULID(),
					UserID:                    u.ID,
					PHPVersion:                version,
					PmMode:                    "ondemand",
					PmMaxChildren:             20,
					ProcessIdleTimeoutSeconds: 60,
					Status:                    "pending",
				}
				if err := repo.Create(ctx, pool); err != nil {
					return fmt.Errorf("create pool: %w", err)
				}
				created = true
			} else {
				// JAB-174: switching the default pool to a version the user
				// ALREADY has as a separate per-version pool (per-domain
				// binding, GH #329) would collide with uniq_user_phpver. The
				// shared switch detects it; we return an actionable message.
				// It also marks the pool pending so the reconciler re-applies
				// it (a change left at active never reached disk).
				if err := phppoolops.SwitchDefaultPoolVersion(ctx, repo, pool, version); err != nil {
					var ve *phppoolops.VersionPoolExistsError
					if errors.As(err, &ve) {
						return fmt.Errorf(
							"user %s already has a separate PHP %s pool (%s), likely bound to specific domains; "+
								"the default pool can't switch to a version that already exists as its own pool. "+
								"Delete that pool first (jabali php pool delete %s) or rebind its domains, then retry",
							u.ID, version, ve.PoolID, ve.PoolID)
					}
					return err
				}
			}
			if jsonOutput {
				return printJSON(map[string]any{"pool": pool, "created": created})
			}
			verb := "Updated"
			if created {
				verb = "Created"
			}
			cliAuditOK(ctx, "php.pool_set", "php_pool", u.ID, &u.ID)
			fmt.Printf("%s pool for %s with PHP version %s. Reconciler tick (≤60s) generates pool conf + reloads php-fpm.\n", verb, derefStr(u.Username), version)
			return nil
		},
	}
	cmd.Flags().StringVar(&userLookup, "user", "", "user (id|email|username) (required)")
	cmd.Flags().StringVar(&version, "version", "", "PHP version e.g. 8.4 (required)")
	_ = cmd.MarkFlagRequired("user")
	_ = cmd.MarkFlagRequired("version")
	return cmd
}
