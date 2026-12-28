package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/crowdsecctl"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/appsecops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// newAppSecCmd is the operator-facing parent for AppSec config ops
// (ADR-0102 / ADR-0083 single-source). Sub: `render-config`.
func newAppSecCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "appsec",
		Short: "CrowdSec AppSec config operator subcommands",
	}
	cmd.AddCommand(newAppSecRenderConfigCmd())
	cmd.AddCommand(newAppSecExplainCmd())
	cmd.AddCommand(newAppSecExclusionCmd())
	cmd.AddCommand(newAppSecHostModeCmd())
	cmd.AddCommand(newAppSecFlarumSyncCmd())
	return cmd
}

const (
	appsecConfigPath    = "/etc/crowdsec/appsec-configs/jabali-appsec.yaml"
	appsecModeHeader    = "# jabali-mode:"
	appsecCountriesHead = "# jabali-countries:"
	appsecBotDetectHead = "# jabali-bot-detection:"
	appsecBotScopeHead  = "# jabali-bot-detection-scope:"
)

// appsecPanelScope names the panel for the scope of the config's panel-path
// allowlist: this host's name and the addresses jabali's default vhost holds,
// read as the agent reads them, so neither writer's render undoes the other's.
// A var for tests.
var appsecPanelScope = func() (host string, addrs []string) {
	return appseccfg.LocalPanelHost(), appseccfg.LocalPanelAddrs()
}

// appsecConfigOpts scopes o's panel-path allowlist to the panel (GH #706), so
// it holds on the panel and nowhere else.
func appsecConfigOpts(o appseccfg.Opts) appseccfg.Opts {
	o.PanelHost, o.PanelAddrs = appsecPanelScope()
	return o
}

// newAppSecRenderConfigCmd is the canonical writer of
// /etc/crowdsec/appsec-configs/jabali-appsec.yaml. Replaces install.sh's
// bash heredoc + reconcile-awk + idempotent-ensure (plans/appsec-config-
// single-source.md). The agent geoblock handler already calls
// appseccfg.Render directly via Go; this puts install.sh on the same
// rail so the schema + the ADR-0102 allowlist live in ONE place.
//
// --reconcile (default true) preserves the operator's
// jabali-mode/jabali-countries header from the existing file. Without
// it (`--reconcile=false`) the file is written at default state
// (mode=off, no countries) — used only on a forced reset.
func newAppSecRenderConfigCmd() *cobra.Command {
	var reconcile bool
	var reload bool
	cmd := &cobra.Command{
		Use:   "render-config",
		Short: "Write /etc/crowdsec/appsec-configs/jabali-appsec.yaml from internal/appseccfg.Render",
		Long: `Idempotent canonical writer for the jabali-appsec.yaml config.
Single source of truth — replaces the install.sh bash heredoc and the
hand-duplicated on_match allowlist. The agent's geoblock handler
already calls internal/appseccfg.Render via Go; this subcommand puts
install.sh + update.go on the same code path.

With --reconcile (default) the operator header (jabali-mode +
jabali-countries) is parsed from the existing file and preserved.
Without it the file is reset to defaults (mode=off, no countries).

Inband rules are presence-gated by stat()ing /etc/crowdsec/appsec-rules/
— a hub regression that removes crs.yaml automatically degrades the
config to vpatch+generic without referencing a missing rule (crowdsec
otherwise refuses to start).

Exits 0 with "written" / "unchanged" on the last line so callers can
gate a 'systemctl reload crowdsec' on real diffs.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Targeted CRS false-positive exclusions (jabali CRS "before"
			// plugin). Independent of the geoblock config; loaded before
			// REQUEST-933/949. Write-on-diff; --reload (below) or the caller
			// reloads crowdsec.
			crsChanged, rows, rowsKnown, err := writeCRSPluginBefore(cmd)
			if err != nil {
				return err
			}

			mode := "off"
			botMode := "off"
			botScope := "all"
			var countries []string
			if reconcile {
				m, c, bm, bs := readOperatorHeader(appsecConfigPath)
				if m != "" {
					mode = m
				}
				countries = c
				if bm != "" {
					botMode = bm
				}
				if bs != "" {
					botScope = bs
				}
			}
			inband := appseccfg.DetectInbandRules(appseccfg.AppsecRulesDir)
			existing, _ := os.ReadFile(appsecConfigPath)

			// Operator exclusions by AppSec rule name render into this file.
			// From the database; when it cannot be read, as the live file has
			// them, so an outage does not drop them (the operator before-plugin
			// is left as-is for the same reason).
			ruleExclusions := appseccfg.RuleNameExclusions(rows)
			if !rowsKnown {
				ruleExclusions = appseccfg.RuleExclusionsFromConfig(string(existing))
			}

			// Webmail allowlist sourced from the panel-api
			// reconciler's state file (one FQDN per line, written on
			// every pass). Missing file → empty list → no on_match
			// webmail filter; safe default until the reconciler
			// has run at least once.
			webmailHosts, err := appseccfg.LoadWebmailHosts(appseccfg.WebmailHostsPath)
			if err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warn: load %s: %v\n", appseccfg.WebmailHostsPath, err)
			}

			body := appseccfg.Render(appsecConfigOpts(appseccfg.Opts{
				Mode:           mode,
				Countries:      countries,
				Inband:         inband,
				AdminAllowlist: true,
				WebmailHosts:   webmailHosts,
				// Preserve the operator's bot-detection selection across every
				// re-render (install / `jabali update`). Without this the header
				// resets to off and the agent's readback disagrees with the
				// applied acquis. The acquis file itself is owned by install.sh
				// (singular, OFF state) and the agent (plural, ON state); this
				// command only keeps the jabali-appsec header honest.
				BotDetection: botMode,
				// Preserve scope too — a reset from "selected" to "all" would
				// challenge every hosted site at once.
				BotScope:       botScope,
				RuleExclusions: ruleExclusions,
				VhostNames:     appseccfg.LocalVhostNames(),
			}))

			// Write-on-diff: cheap before any nginx/crowdsec reload
			// upstream that may key off mtime or content hash.
			cfgChanged := string(existing) != body
			if cfgChanged {
				if err := atomicWriteAppSec(appsecConfigPath, body); err != nil {
					return fmt.Errorf("write %s: %w", appsecConfigPath, err)
				}
				fmt.Fprintf(cmd.OutOrStdout(),
					"written %s (mode=%s, countries=[%s], inband=%d rules)\n",
					appsecConfigPath, mode, strings.Join(countries, ","), len(inband))
			} else {
				// "unchanged" on the last line is the install.sh reload gate: it
				// reloads crowdsec whenever render-config prints anything else,
				// and a before-plugin write above already made stdout non-empty.
				fmt.Fprintln(cmd.OutOrStdout(), "unchanged")
			}

			// --reload applies the change on this box in one step, best-effort.
			// Off by default: install.sh calls render-config early in an update
			// and owns a single deferred reload at the end of its crowdsec setup,
			// so an update never reloads crowdsec mid-run (the GH discussion #109
			// fresh-install ordering scar). The operator/UI path passes --reload
			// so `exclusion add` + render-config takes effect without a separate
			// `systemctl reload crowdsec` (GH #1653).
			if reload && (crsChanged || cfgChanged) {
				reloadCrowdsec(cmd)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&reconcile, "reconcile", true,
		"preserve operator jabali-mode/jabali-countries header from existing file (default true)")
	cmd.Flags().BoolVar(&reload, "reload", false,
		"best-effort `systemctl reload crowdsec` after a real diff (default false; "+
			"install.sh owns its own deferred reload, so leave off inside an update)")
	return cmd
}

// readOperatorHeader parses the two `# jabali-mode:` / `# jabali-countries:`
// lines from the existing file. Both writers (this subcommand + the agent
// geoblock handler) emit those lines so the operator state survives every
// re-render. Missing file → ("", nil) which the caller maps to defaults.
func readOperatorHeader(path string) (mode string, countries []string, botMode, botScope string) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, "", ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		// Stop at the first non-comment, non-blank line — header is
		// always at the very top of the rendered file.
		if line != "" && !strings.HasPrefix(line, "#") {
			break
		}
		switch {
		case strings.HasPrefix(line, appsecModeHeader):
			mode = strings.TrimSpace(strings.TrimPrefix(line, appsecModeHeader))
		case strings.HasPrefix(line, appsecCountriesHead):
			csv := strings.TrimSpace(strings.TrimPrefix(line, appsecCountriesHead))
			for _, c := range strings.Split(csv, ",") {
				if c = strings.TrimSpace(c); c != "" {
					countries = append(countries, c)
				}
			}
		case strings.HasPrefix(line, appsecBotScopeHead):
			botScope = strings.TrimSpace(strings.TrimPrefix(line, appsecBotScopeHead))
		case strings.HasPrefix(line, appsecBotDetectHead):
			botMode = strings.TrimSpace(strings.TrimPrefix(line, appsecBotDetectHead))
		}
	}
	return mode, countries, botMode, botScope
}

// writeCRSPluginBefore reconciles the two jabali CRS "before" plugin files and
// reports whether either changed (so --reload can gate a crowdsec reload). It
// also returns the operator exclusions it read, and whether it could read them,
// for the exclusions by rule name that render into jabali-appsec.yaml.
// Skips cleanly on a host without crowdsec (CI, dev) so we never create a stray
// /var/lib/crowdsec tree.
//
// The two files, both matched by the crs-plugins/*/*-before.conf glob:
//
//   - CRSPluginBeforePath (jabali-before.conf): the built-in exclusions from
//     appseccfg.CRSPluginBefore(). Written VERBATIM — byte-identical to what the
//     agent's ApplyAppSecBeforePlugin writes at boot — so the two writers never
//     diverge and never clobber each other (GH #1655).
//   - CRSPluginOperatorBeforePath (jabali-operator-before.conf): the
//     operator-managed exclusions from the DB. A SEPARATE file precisely because
//     the agent — which has no DB access — re-renders the built-in file on every
//     boot; before the split it wrote built-ins-only over the combined file and
//     dropped every operator exclusion on each restart (GH #1655).
//
// render-config deliberately has no requireDB PreRunE: install.sh calls it
// early, before the database necessarily exists, and it must still write the
// built-in file on such a host. So the DB is opened best-effort here, and when
// it is unreachable the operator file is left UNTOUCHED (never removed) — a
// transient DB outage must not drop live exclusions and re-ban users, the exact
// failure this split fixes.
func writeCRSPluginBefore(cmd *cobra.Command) (changed bool, list []appseccfg.Exclusion, operatorKnown bool, err error) {
	if _, statErr := os.Stat("/var/lib/crowdsec/data"); statErr != nil {
		return false, nil, false, nil // crowdsec not installed here — nothing to manage
	}

	// Fetch operator exclusions best-effort. render-config has no requireDB
	// PreRunE (install.sh calls it before the DB necessarily exists), so a
	// missing or erroring DB must NOT block the built-in write below — and must
	// leave the operator file UNTOUCHED (operatorKnown=false), never removed, so
	// a transient outage cannot drop live exclusions and re-ban users.
	var modes []appseccfg.HostMode
	if sharedDB == nil {
		if initErr := initConfig(); initErr == nil {
			_ = initDB()
		}
	}
	switch {
	case sharedDB == nil:
		fmt.Fprintf(cmd.OutOrStdout(),
			"! operator CRS exclusions NOT reconciled (database unavailable) — %s left as-is\n",
			appseccfg.CRSPluginOperatorBeforePath)
	default:
		// Both the exclusions (JAB-227) and the host modes (GH #1641) render into
		// the ONE operator file, so both must be known before it is safe to
		// rewrite/remove it. If EITHER read fails, leave the file untouched
		// (operatorKnown=false) — a partial read must not drop the other's live
		// entries and re-ban users, the same discipline as GH #1655.
		excl, exclErr := repository.NewCRSRuleExclusionRepository(sharedDB).List(cmd.Context())
		hm, hmErr := repository.NewCRSHostModeRepository(sharedDB).List(cmd.Context())
		switch {
		case exclErr != nil:
			fmt.Fprintf(cmd.OutOrStdout(),
				"! operator CRS config NOT reconciled (%v) — %s left as-is\n",
				exclErr, appseccfg.CRSPluginOperatorBeforePath)
		case hmErr != nil:
			fmt.Fprintf(cmd.OutOrStdout(),
				"! operator CRS config NOT reconciled (%v) — %s left as-is\n",
				hmErr, appseccfg.CRSPluginOperatorBeforePath)
		default:
			list = make([]appseccfg.Exclusion, 0, len(excl))
			for _, e := range excl {
				list = append(list, appsecops.ExclusionOf(e))
			}
			list = appseccfg.ActiveExclusions(list, time.Now())
			modes = make([]appseccfg.HostMode, 0, len(hm))
			for _, m := range hm {
				modes = append(modes, appseccfg.HostMode{Host: m.Host, Mode: m.Mode, Note: m.Note})
			}
			operatorKnown = true
			// Never a silent cut: the file only carries a comment, and a stored
			// exclusion that doesn't render leaves the site blocked.
			if n := appseccfg.RenderOverflow(list); n > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(),
					"WARNING: %d operator exclusion rule(s) past the limit of %d are NOT rendered, so those exclusions do not apply. "+
						"Exclusions with the same host and path share one rule; remove scopes with `jabali appsec exclusion rm`.\n",
					n, appseccfg.MaxOperatorExclusions)
			}
		}
	}

	changed, err = reconcileCRSBeforeFiles(cmd.OutOrStdout(),
		appseccfg.CRSPluginBeforePath, appseccfg.CRSPluginOperatorBeforePath, list, modes, operatorKnown)
	if err != nil {
		return changed, list, operatorKnown, err
	}
	afterChanged, err := writeCRSPluginAfter(cmd.OutOrStdout(), appseccfg.CRSPluginAfterPath)
	return changed || afterChanged, list, operatorKnown, err
}

// writeCRSPluginAfter writes the built-in CRS after-plugin verbatim: the same
// bytes jabali-agent writes at start, so the two writers never undo each other.
func writeCRSPluginAfter(out io.Writer, path string) (bool, error) {
	wrote, err := writeOnDiff(path, appseccfg.CRSPluginAfter())
	if err == nil && wrote {
		fmt.Fprintf(out, "written %s (CRS after-plugin, built-in)\n", path)
	}
	return wrote, err
}

// reconcileCRSBeforeFiles writes the built-in before-plugin file verbatim and,
// when the operator exclusions are known (DB reachable), the operator file —
// removing it when the list is empty so a since-removed exclusion cannot linger
// live. When operatorKnown is false the operator file is left exactly as-is.
// Returns whether anything on disk changed (so --reload can gate a reload).
//
// Split from writeCRSPluginBefore so the invariant this fix (GH #1655) rests on
// is unit-testable without a DB or the real /var/lib/crowdsec paths: the
// built-in file is written byte-identical to what the agent boot writer emits
// (appseccfg.CRSPluginBefore, no operator content appended), and operator
// content only ever lands in operatorPath.
func reconcileCRSBeforeFiles(out io.Writer, builtinPath, operatorPath string,
	list []appseccfg.Exclusion, modes []appseccfg.HostMode, operatorKnown bool) (changed bool, err error) {

	// 1. Built-in exclusions → builtinPath, VERBATIM.
	wrote, err := writeOnDiff(builtinPath, appseccfg.CRSPluginBefore())
	if err != nil {
		return changed, err
	}
	if wrote {
		changed = true
		fmt.Fprintf(out, "written %s (CRS before-plugin, built-in)\n", builtinPath)
	}

	if !operatorKnown {
		return changed, nil // DB unreachable — leave the operator file untouched
	}

	// 2. Operator-managed exclusions + host modes → operatorPath.
	body := appseccfg.RenderOperatorBeforeFile(list, modes, appseccfg.LocalVhostNames())
	if body == "" {
		// No operator exclusions and no host modes: remove the file so a
		// since-removed entry cannot linger live. Absent already → no-op.
		removed, rmErr := removeIfPresent(operatorPath)
		if rmErr != nil {
			return changed, fmt.Errorf("remove %s: %w", operatorPath, rmErr)
		}
		if removed {
			changed = true
			fmt.Fprintf(out, "removed %s (no operator exclusions)\n", operatorPath)
		}
		return changed, nil
	}
	wrote, err = writeOnDiff(operatorPath, body)
	if err != nil {
		return changed, err
	}
	if wrote {
		changed = true
		fmt.Fprintf(out, "written %s (CRS before-plugin, %d operator exclusion(s))\n", operatorPath, len(list))
	}
	return changed, nil
}

// writeOnDiff writes body to path via atomicWriteAppSec only when the current
// content differs. Returns whether it wrote.
func writeOnDiff(path, body string) (bool, error) {
	existing, _ := os.ReadFile(path)
	if string(existing) == body {
		return false, nil
	}
	if err := atomicWriteAppSec(path, body); err != nil {
		return false, fmt.Errorf("write %s: %w", path, err)
	}
	return true, nil
}

// removeIfPresent removes path, treating an already-absent file as success.
// Returns whether it actually removed anything.
func removeIfPresent(path string) (bool, error) {
	err := os.Remove(path)
	switch {
	case err == nil:
		return true, nil
	case os.IsNotExist(err):
		return false, nil
	default:
		return false, err
	}
}

// reloadCrowdsec applies a freshly-written appsec/before-plugin change on the
// box. Best-effort, mirroring the agent boot path (panel-agent
// security_appsec_before.go): reload, fall back to restart, never fail the
// command. Gated on the CRS data tree so CI/dev never shells out. Invoked only
// under --reload; install.sh leaves the flag off and owns its own deferred
// reload (GH #1653 / the GH discussion #109 fresh-install ordering scar).
func reloadCrowdsec(cmd *cobra.Command) {
	if _, err := os.Stat("/var/lib/crowdsec/data"); err != nil {
		return // crowdsec not installed — nothing to reload
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	if crowdsecctl.Masked(ctx) {
		// The Security module is off; the config loads when it is turned back on (GH #2640).
		fmt.Fprintln(cmd.OutOrStdout(), "crowdsec is masked (Security module off): not reloaded")
		return
	}
	if out, err := exec.CommandContext(ctx, "systemctl", "reload", "crowdsec").CombinedOutput(); err != nil {
		if out2, err2 := exec.CommandContext(ctx, "systemctl", "restart", "crowdsec").CombinedOutput(); err2 != nil {
			fmt.Fprintf(cmd.ErrOrStderr(),
				"warn: crowdsec reload+restart failed: reload=%v (%s) restart=%v (%s)\n",
				err, strings.TrimSpace(string(out)), err2, strings.TrimSpace(string(out2)))
			return
		}
	}
	verifyAppsecAfterReload(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr())
	fmt.Fprintln(cmd.OutOrStdout(), "reloaded crowdsec")
}

// verifyAppsecAfterReload waits for AppSec to answer after a reload and
// restarts a hung crowdsec (internal/crowdsecctl). It has its own deadline, so
// a caller that gives up does not leave crowdsec hung.
func verifyAppsecAfterReload(parent context.Context, out, errOut io.Writer) {
	if !crowdsecctl.AppsecExpected() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Minute)
	defer cancel()
	restarted, err := crowdsecctl.Default().AfterReload(ctx)
	switch {
	case err != nil:
		fmt.Fprintf(errOut, "warn: AppSec is not answering after the crowdsec reload (restarted=%v): %v\n", restarted, err)
	case restarted:
		fmt.Fprintln(out, "! AppSec did not come back after the reload: crowdsec was hung and has been restarted")
	}
}

// atomicWriteAppSec writes via tmpfile + rename in the same dir so the
// reader never sees a half-written file. 0644 root:root matches the
// installed perms install.sh seeded.
func atomicWriteAppSec(path, body string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "jabali-appsec-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once rename succeeded
	if _, err := tmp.WriteString(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
