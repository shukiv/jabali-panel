// security.appsec.operator.apply — GH #1650. Writes the operator-managed CRS
// before-plugin file (appseccfg.CRSPluginOperatorBeforePath) from the full set
// of rows the panel sends, then reloads crowdsec when the file changed.
//
// panel-api runs as `jabali` (JAB-357) and cannot write /var/lib/crowdsec or
// reload crowdsec. Before this verb, a row the panel added did nothing live
// until root next ran `jabali appsec render-config`.
//
// The body is rendered by appseccfg.RenderOperatorBeforeFile, the same function
// `render-config` uses, so the two writers produce byte-identical files for the
// same rows and never undo each other. That is also why an invalid row renders
// as a SKIPPED comment here instead of failing the call: the CLI does the same.
// Only the shape of the request is refused (a missing list, an oversized list).
//
// This verb never touches the built-in file (CRSPluginBeforePath); the agent's
// boot writer owns that one (security_appsec_before.go).
//
// Exclusions that name an AppSec rule (crowdsecurity/vpatch-…) cannot live in
// the before-plugin: CrowdSec turns those off in a pre_eval hook of
// jabali-appsec.yaml. The verb re-renders that file with them, keeping every
// other setting as the live file has it, and checks it with `crowdsec -t`
// before the reload: a config crowdsec cannot load would take AppSec down.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
)

// Overridable in tests.
var (
	appsecOperatorBeforePath = appseccfg.CRSPluginOperatorBeforePath
	appsecCrowdsecDataDir    = "/var/lib/crowdsec/data"
)

func appsecOperatorApplyHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p appseccfg.OperatorApplyParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse: %v", err)}
	}
	if err := p.Check(); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: err.Error()}
	}

	// Gate on the CRS data tree, like the boot writer: absent on hosts without
	// crowdsec, and creating it here would plant a config for nothing to load.
	if _, err := os.Stat(appsecCrowdsecDataDir); err != nil {
		return appseccfg.OperatorApplyResult{Skipped: "crowdsec is not installed"}, nil
	}

	all := p.AllExclusions()
	appsecConfigMu.Lock()
	defer appsecConfigMu.Unlock()
	prevBefore, _, err := snapshotFile(appsecOperatorBeforePath)
	if err != nil {
		return nil, csInternal("read operator before-plugin", err)
	}
	// Read the AppSec config before the first write too: an unreadable one
	// must not leave the before-plugin changed.
	if _, _, err := snapshotFile(appsecRulePath); err != nil {
		return nil, csInternal("read AppSec config", err)
	}
	beforeChanged, err := writeOperatorBeforeFile(appsecOperatorBeforePath,
		appseccfg.RenderOperatorBeforeFile(all, p.HostModes, appseccfg.LocalVhostNames()))
	if err != nil {
		return nil, csInternal("write operator before-plugin", err)
	}
	appsecChanged, prevAppsec, err := writeAppsecRuleExclusions(appseccfg.RuleNameExclusions(all))
	if err != nil {
		if rerr := restoreOperatorFiles(prevBefore, false, nil); rerr != nil {
			err = errors.Join(err, rerr)
		}
		return nil, csInternal("write AppSec config", err)
	}

	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res := appseccfg.OperatorApplyResult{Changed: beforeChanged || appsecChanged}
	if named := appseccfg.RuleNameExclusions(all); len(named) > 0 {
		res.UnknownRules = unknownAppsecRules(rctx, named)
	}
	if !res.Changed {
		return res, nil
	}
	if appsecChanged {
		if verr := validateCrowdsecConfig(rctx); verr != nil {
			// Put both files back, so the next reload (of anything) cannot
			// load this one. The running crowdsec still has the old config.
			if rerr := restoreOperatorFiles(prevBefore, appsecChanged, prevAppsec); rerr != nil {
				verr = errors.Join(verr, rerr)
			}
			return nil, csInternal("crowdsec -t refused the AppSec config, nothing applied", verr)
		}
	}

	if out, err := crowdsecReload(rctx); err != nil {
		if out2, err2 := execCommandContext(rctx, "systemctl", "restart", "crowdsec").CombinedOutput(); err2 != nil {
			// Put both files back as they were: otherwise the next apply with
			// the same rows sees no diff and reports success without a reload,
			// while the running crowdsec still has the old rules.
			reloadErr := fmt.Errorf("reload: %v (%s); restart: %v (%s)",
				err, strings.TrimSpace(string(out)), err2, strings.TrimSpace(string(out2)))
			if rerr := restoreOperatorFiles(prevBefore, appsecChanged, prevAppsec); rerr != nil {
				reloadErr = errors.Join(reloadErr, rerr)
			}
			return nil, csInternal("crowdsec reload and restart failed, nothing applied", reloadErr)
		}
	}
	res.Reloaded = true
	return res, nil
}

// restoreOperatorFiles puts the files this verb wrote back as they were before
// the call. prevBefore is the operator before-plugin's prior bytes; "" means it
// did not exist, and writeOperatorBeforeFile removes it then. The AppSec config
// is restored only when this call changed it, from the bytes
// writeAppsecRuleExclusions returned. Errors are returned, never swallowed.
func restoreOperatorFiles(prevBefore []byte, appsecChanged bool, prevAppsec []byte) error {
	var errs []error
	if _, err := writeOperatorBeforeFile(appsecOperatorBeforePath, string(prevBefore)); err != nil {
		errs = append(errs, fmt.Errorf("restore operator before-plugin: %w", err))
	}
	if appsecChanged {
		if err := writeAppsecFile(appsecRulePath, string(prevAppsec)); err != nil {
			errs = append(errs, fmt.Errorf("restore AppSec config: %w", err))
		}
	}
	return errors.Join(errs...)
}

// writeAppsecRuleExclusions re-renders jabali-appsec.yaml with list, the
// exclusions that name an AppSec rule. Everything else is kept as the live file
// has it: the geoblock and bot-detection settings from its header, and the
// panel host its panel-path allowlist is scoped to. An allowlist scoped to no
// host, or to one that does not read back, is scoped to this host, as the
// agent's own renders are. Write-on-diff. Without the file, AppSec is not set
// up and there is nothing to change. prev is the file as it was, for a
// rollback.
func writeAppsecRuleExclusions(list []appseccfg.Exclusion) (changed bool, prev []byte, err error) {
	prev, had, err := snapshotFile(appsecRulePath)
	if err != nil {
		return false, nil, err
	}
	if !had {
		return false, nil, nil
	}
	panelHost, _ := appseccfg.PanelHostFromConfig(string(prev))
	if panelHost == "" {
		panelHost = appsecPanelHost()
	}
	if panelHost == "" {
		return false, prev, errors.New("this host's name cannot be read, so the AppSec config's panel allowlist cannot be scoped to it; left as it is")
	}
	geoMode, countries := readGeoblockState()
	body := renderJabaliAppsecWith(geoMode, countries, readBotDetectionMode(), readBotScope(), panelHost, list)
	if string(prev) == body {
		return false, prev, nil
	}
	if err := writeFileAtomic(appsecRulePath, []byte(body), 0o644); err != nil {
		return false, prev, err
	}
	return true, prev, nil
}

// unknownAppsecRules returns the rule names in list that no installed AppSec
// rule has, sorted. CrowdSec removes a rule that is not loaded without a word
// (crowdsec -t passes too), so this is how the operator learns of a typo, or of
// a rule the hub has not installed here. nil when cscli cannot answer.
func unknownAppsecRules(ctx context.Context, list []appseccfg.Exclusion) []string {
	raw, err := runCscliJSON(ctx, "appsec-rules", "list")
	if err != nil {
		return nil
	}
	var resp struct {
		Rules []struct {
			Name string `json:"name"`
		} `json:"appsec-rules"`
	}
	if json.Unmarshal(raw, &resp) != nil || len(resp.Rules) == 0 {
		return nil
	}
	installed := make(map[string]bool, len(resp.Rules))
	for _, r := range resp.Rules {
		installed[r.Name] = true
	}
	var unknown []string
	for _, e := range list {
		id := strings.TrimSpace(e.RuleID)
		if installed[id] || appseccfg.ValidateExclusion(e) != nil {
			continue
		}
		installed[id] = true // report each name once
		unknown = append(unknown, id)
	}
	sort.Strings(unknown)
	return unknown
}

// writeOperatorBeforeFile makes path hold body, or removes it when body is ""
// (no exclusions and no host modes, so a since-removed entry cannot linger
// live). Returns whether anything on disk changed.
func writeOperatorBeforeFile(path, body string) (bool, error) {
	if body == "" {
		err := os.Remove(path)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, fs.ErrNotExist):
			return false, nil
		default:
			return false, err
		}
	}
	if existing, err := os.ReadFile(path); err == nil && string(existing) == body {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := writeFileAtomically(path, []byte(body), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

func init() {
	Default.Register(appseccfg.OperatorApplyVerb, appsecOperatorApplyHandler)
}
