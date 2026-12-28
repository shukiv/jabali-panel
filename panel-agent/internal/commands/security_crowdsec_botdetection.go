package commands

// CrowdSec 1.8 AppSec bot detection (per-server, default OFF).
//
// The upstream crowdsecurity/appsec-bot-challenge collection scores each
// request's fingerprint and, above a threshold, returns a `challenge`
// remediation — a self-contained JS / proof-of-work interstitial the
// crowdsec-nginx-bouncer (>= 1.2.2) serves. This handler composes those
// configs into the AppSec acquisition alongside jabali-appsec, plus a
// jabali-bot-exempt config that shields the things that CANNOT solve a
// challenge (ACME HTTP-01, panel login/API, DB tools, WebDAV, webmail).
//
// Two hard-won operational facts (validated on the test box):
//   - Composing bot-challenge config on a CrowdSec engine < 1.8 FATALs the
//     process on start → AppSec AND all scenario enforcement go down
//     (fail-open). So the ON path version-gates (engine >= 1.8, bouncer
//     >= 1.2.x) and validates with `crowdsec -t` BEFORE touching the
//     running service, rolling the files back if validation fails.
//   - A change to the acquisition (adding/removing datasource configs) is
//     NOT picked up by `systemctl reload` (SIGHUP re-reads rules, not
//     acquisitions) — it needs a `restart`. Geoblock (which only changes
//     appsec-config CONTENT) still uses reload; bot detection restarts.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
)

// Vars, not consts, for tests.
var (
	// botExemptConfigPath is the jabali-owned challenge-exemption config,
	// composed into the acquis only while bot detection is on.
	botExemptConfigPath = "/etc/crowdsec/appsec-configs/jabali-bot-exempt.yaml"
	// appsecAcquisPath is the AppSec acquisition (the :7422 datasource).
	// install.sh seeds it; this handler rewrites it to add/remove the
	// bot-challenge composition.
	appsecAcquisPath = "/etc/crowdsec/acquis.d/jabali-appsec.yaml"
	// challengePagePath is the jabali bot challenge page, where the
	// `challenge.template_path` of jabali-bot-exempt points (CrowdSec reads
	// it relative to its data dir).
	challengePagePath = filepath.Join(appseccfg.CrowdsecDataDir, appseccfg.ChallengePageRelPath)
	// challengePageDirUID is the owner the page's directory must have.
	challengePageDirUID uint32 = 0
)

// csBotDetectionModes is the closed enum shared by the UI, panel-api and
// agent. "balanced" rejects at fingerprint score >= 75, "permissive" >= 100.
var csBotDetectionModes = map[string]struct{}{
	"off":        {},
	"balanced":   {},
	"permissive": {},
}

type csBotDetectionResponse struct {
	Mode string `json:"mode"`
}

// botCollectionsForMode returns the hub collections to install for an ON
// mode: the threshold collection plus the good-bot and path exemptions
// (verified search engines / AI / social / monitoring, and crawler files /
// static assets / API / feeds / webhooks).
func botCollectionsForMode(mode string) []string {
	threshold := "crowdsecurity/appsec-bot-challenge" // balanced
	if mode == "permissive" {
		threshold = "crowdsecurity/appsec-bot-challenge-permissive"
	}
	return []string{
		threshold,
		"crowdsecurity/appsec-bot-challenge-good-bots",
		"crowdsecurity/appsec-bot-challenge-exclude-paths",
	}
}

// readBotDetectionMode reports the applied bot-detection mode. It prefers the
// `# jabali-bot-detection:` marker in jabali-appsec.yaml, but falls back to
// SNIFFING THE ACQUIS when the marker is missing or off — because the acquis
// is the applied truth: a stale panel binary running the old `render-config`
// rewrites jabali-appsec.yaml without the marker (the header ages out at the
// deploy-panel-api-too boundary) while install.sh's plural-guard keeps the
// composed acquis. Without the fallback the agent's readback would then lie
// "off" while crowdsec is actively challenging. The threshold is recovered
// from the scoring config the acquis lists.
func readBotDetectionMode() string {
	if body, err := os.ReadFile(appsecRulePath); err == nil {
		for _, line := range strings.Split(string(body), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "# jabali-bot-detection:") {
				m := strings.TrimSpace(strings.TrimPrefix(line, "# jabali-bot-detection:"))
				if _, ok := csBotDetectionModes[m]; ok && m != "off" {
					return m
				}
				break // header present but off/unknown → sniff the acquis
			}
		}
	}
	return sniffBotModeFromAcquis()
}

// sniffBotModeFromAcquis derives the mode from the AppSec acquisition: a
// plural `appsec_configs:` list means bot detection is on, and the presence
// of the permissive scoring config distinguishes the threshold. Singular /
// absent acquis → off.
func sniffBotModeFromAcquis() string {
	body, err := os.ReadFile(appsecAcquisPath)
	if err != nil {
		return "off"
	}
	return botModeFromAcquisBody(string(body))
}

// botModeFromAcquisBody is the pure core of sniffBotModeFromAcquis: a plural
// `appsec_configs:` list ⇒ on, and the permissive scoring config ⇒ the
// permissive threshold. Singular / absent ⇒ off.
func botModeFromAcquisBody(s string) string {
	if !strings.Contains(s, "appsec_configs:") {
		return "off"
	}
	if strings.Contains(s, "scoring-permissive") {
		return "permissive"
	}
	return "balanced"
}

// readGeoblockState parses the geoblock mode + countries back out of the
// jabali-appsec.yaml header so a bot-detection change re-renders the config
// without wiping the operator's geoblock selection (and vice-versa).
func readGeoblockState() (string, []string) {
	mode := "off"
	var countries []string
	body, err := os.ReadFile(appsecRulePath)
	if err != nil {
		return mode, countries
	}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "# jabali-mode:"):
			mode = strings.TrimSpace(strings.TrimPrefix(line, "# jabali-mode:"))
		case strings.HasPrefix(line, "# jabali-countries:"):
			csv := strings.TrimSpace(strings.TrimPrefix(line, "# jabali-countries:"))
			if csv != "" {
				countries = strings.Split(csv, ",")
			}
		}
	}
	if _, ok := csAppSecGeoblockModes[mode]; !ok {
		mode = "off"
	}
	return mode, countries
}

// appsecRulesDir is where the hub installs AppSec rules. A var for tests.
var appsecRulesDir = appseccfg.AppsecRulesDir

// appsecWebmailHostsPath is the panel reconciler's webmail host list. A var
// for tests.
var appsecWebmailHostsPath = appseccfg.WebmailHostsPath

// appsecPanelAddrs lists the addresses that name the panel in the AppSec
// scope too. A var for tests.
var appsecPanelAddrs = appseccfg.LocalPanelAddrs

// renderJabaliAppsec is the call site for appseccfg.Render used by both the
// geoblock and bot-detection handlers, so neither resets the other's header
// marker. Webmail allowlist comes from the panel reconciler's state file
// (missing → no webmail filter, the safe default). The operator rule
// exclusions by name are kept from the live file's header.
func renderJabaliAppsec(geoMode string, countries []string, botMode, botScope string) string {
	return renderJabaliAppsecWith(geoMode, countries, botMode, botScope, appsecPanelHost(), readRuleExclusions())
}

// renderJabaliAppsecWith is renderJabaliAppsec with the panel host and the
// rule exclusions given. The in-band rules come from the rules on disk, as
// they do for `jabali appsec render-config`, so both writers load the same
// rule sets.
func renderJabaliAppsecWith(geoMode string, countries []string, botMode, botScope, panelHost string, rules []appseccfg.Exclusion) string {
	webmailHosts, _ := appseccfg.LoadWebmailHosts(appsecWebmailHostsPath)
	return appseccfg.Render(appseccfg.Opts{
		Mode:           geoMode,
		Countries:      countries,
		Inband:         appseccfg.DetectInbandRules(appsecRulesDir),
		AdminAllowlist: true,
		PanelHost:      panelHost,
		PanelAddrs:     appsecPanelAddrs(),
		WebmailHosts:   webmailHosts,
		BotDetection:   botMode,
		BotScope:       botScope,
		RuleExclusions: rules,
		VhostNames:     appseccfg.LocalVhostNames(),
	})
}

// readRuleExclusions returns the operator rule exclusions by name that the
// live jabali-appsec config records in its header (nil without a file).
func readRuleExclusions() []appseccfg.Exclusion {
	body, err := os.ReadFile(appsecRulePath)
	if err != nil {
		return nil
	}
	return appseccfg.RuleExclusionsFromConfig(string(body))
}

// readBotScope reports the applied challenge scope ("all"|"selected"),
// preferring the jabali-appsec header and falling back to sniffing the
// jabali-bot-exempt content (the selected-mode labels appear only in that
// scope) — same stale-binary resilience as readBotDetectionMode.
func readBotScope() string {
	if body, err := os.ReadFile(appsecRulePath); err == nil {
		for _, line := range strings.Split(string(body), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "# jabali-bot-detection-scope:") {
				if strings.TrimSpace(strings.TrimPrefix(line, "# jabali-bot-detection-scope:")) == "selected" {
					return "selected"
				}
				return "all"
			}
		}
	}
	if body, err := os.ReadFile(botExemptConfigPath); err == nil {
		s := string(body)
		if strings.Contains(s, "jabali-selected-exclude") || strings.Contains(s, "jabali-selected-none") {
			return "selected"
		}
	}
	return "all"
}

func csBotDetectionGetHandler(_ context.Context, _ json.RawMessage) (any, error) {
	return csBotDetectionResponse{Mode: readBotDetectionMode()}, nil
}

func csBotDetectionSetHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Mode  string `json:"mode"`
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, csInvalidArg(fmt.Sprintf("parse params: %v", err))
	}
	if _, ok := csBotDetectionModes[p.Mode]; !ok {
		return nil, csInvalidArg("mode must be off|balanced|permissive")
	}
	// Scope defaults to "all" (challenge every site) — matches the pre-scope
	// behaviour, so an old panel that omits the field never lands in "selected".
	scope := "all"
	if p.Scope == "selected" {
		scope = "selected"
	} else if p.Scope != "" && p.Scope != "all" {
		return nil, csInvalidArg("scope must be all|selected")
	}
	appsecConfigMu.Lock()
	defer appsecConfigMu.Unlock()
	geoMode, countries := readGeoblockState()
	if p.Mode == "off" {
		return botDetectionApplyOff(ctx, geoMode, countries)
	}
	if err := requireBotDetectionSupport(ctx); err != nil {
		return nil, err
	}
	return botDetectionApplyOn(ctx, p.Mode, scope, geoMode, countries)
}

// botDetectionApplyOn installs the collections, composes the acquis, and
// restarts — validating with `crowdsec -t` before the restart and rolling
// the files back on failure so a bad config can never take AppSec down.
func botDetectionApplyOn(ctx context.Context, mode, scope, geoMode string, countries []string) (any, error) {
	if err := installBotCollections(ctx, mode); err != nil {
		return nil, err
	}
	leaves, err := enumerateBotChallengeConfigs(ctx)
	if err != nil {
		return nil, err
	}
	leaves = filterThreshold(leaves, mode)
	if len(leaves) == 0 {
		return nil, csInternal("bot-challenge configs", fmt.Errorf("no appsec-bot-challenge configs found after install — hub fetch may have failed"))
	}

	if err := os.MkdirAll(filepath.Dir(botExemptConfigPath), 0o755); err != nil {
		return nil, csInternal("mkdir appsec-configs", err)
	}
	// Snapshot the files we are about to overwrite, for rollback.
	prevAcquis, hadAcquis, err := snapshotFile(appsecAcquisPath)
	if err != nil {
		return nil, csInternal("read acquis", err)
	}
	prevAppsec, hadAppsec, err := snapshotFile(appsecRulePath)
	if err != nil {
		return nil, csInternal("read appsec config", err)
	}
	prevExempt, hadExempt, err := snapshotFile(botExemptConfigPath)
	if err != nil {
		return nil, csInternal("read bot-exempt config", err)
	}

	// The challenge page is named only when it is already on disk (the
	// refresh writes it): the same rule as the refresh, so the next pass
	// renders the same bytes and does not reload.
	exemptOpts := botExemptOpts(scope)
	exemptOpts.ChallengePage = challengePageSupported(ctx) && challengePageOnDiskValid()
	if err := writeAppsecFile(botExemptConfigPath, appseccfg.RenderBotExempt(exemptOpts)); err != nil {
		return nil, err
	}
	if err := writeAppsecFile(appsecRulePath, renderJabaliAppsec(geoMode, countries, mode, scope)); err != nil {
		return nil, err
	}
	acquis := appseccfg.RenderAcquis(appseccfg.Opts{BotDetection: mode, BotConfigs: leaves})
	if err := writeAppsecFile(appsecAcquisPath, acquis); err != nil {
		return nil, err
	}

	if verr := validateCrowdsecConfig(ctx); verr != nil {
		// Roll the files back to their pre-change state; leave the running
		// crowdsec untouched (we never restarted), so AppSec keeps serving.
		rollbackAppsecFiles(prevAcquis, hadAcquis, prevAppsec, hadAppsec, prevExempt, hadExempt)
		return nil, csInvalidArg(fmt.Sprintf("bot detection config failed validation, no change applied: %v", verr))
	}
	if err := restartCrowdsec(ctx); err != nil {
		return nil, err
	}
	return csBotDetectionResponse{Mode: mode}, nil
}

// botDetectionApplyOff returns the acquis to the singular jabali-appsec form
// and drops the exemption config. The bot-challenge collections are left
// installed (harmless while unreferenced — configs load only via an acquis —
// and a re-enable then skips the hub download).
func botDetectionApplyOff(ctx context.Context, geoMode string, countries []string) (any, error) {
	prevAcquis, hadAcquis, err := snapshotFile(appsecAcquisPath)
	if err != nil {
		return nil, csInternal("read acquis", err)
	}
	prevAppsec, hadAppsec, err := snapshotFile(appsecRulePath)
	if err != nil {
		return nil, csInternal("read appsec config", err)
	}
	// Read before the remove: the previous acquis still names this config.
	prevExempt, hadExempt, err := snapshotFile(botExemptConfigPath)
	if err != nil {
		return nil, csInternal("read bot-exempt config", err)
	}

	if err := writeAppsecFile(appsecRulePath, renderJabaliAppsec(geoMode, countries, "off", "all")); err != nil {
		return nil, err
	}
	if err := writeAppsecFile(appsecAcquisPath, appseccfg.RenderAcquis(appseccfg.Opts{BotDetection: "off"})); err != nil {
		return nil, err
	}
	if err := os.Remove(botExemptConfigPath); err != nil && !os.IsNotExist(err) {
		return nil, csInternal("remove bot-exempt config", err)
	}
	if verr := validateCrowdsecConfig(ctx); verr != nil {
		rollbackAppsecFiles(prevAcquis, hadAcquis, prevAppsec, hadAppsec, prevExempt, hadExempt)
		return nil, csInternal("crowdsec -t after disabling bot detection", verr)
	}
	if err := restartCrowdsec(ctx); err != nil {
		return nil, err
	}
	return csBotDetectionResponse{Mode: "off"}, nil
}

// botExemptOpts feeds RenderBotExempt the panel host + webmail allowlist that
// jabali-appsec uses (so the built-in exemptions match the on_match allowlist)
// PLUS the operator's per-domain opt-out list and per-path opt-outs (all from
// the panel reconciler's state files; missing or unreadable → the safe default
// of no exemption).
func botExemptOpts(scope string) appseccfg.Opts {
	webmailHosts, _ := appseccfg.LoadWebmailHosts(appsecWebmailHostsPath)
	exemptHosts, _ := appseccfg.LoadBotExemptHosts(appseccfg.BotExemptHostsPath)
	includeHosts, _ := appseccfg.LoadBotIncludeHosts(appseccfg.BotIncludeHostsPath)
	pathExclusions, _ := appseccfg.LoadBotExemptPaths(appseccfg.BotExemptPathsPath)
	return appseccfg.Opts{
		PanelHost:         appsecPanelHost(),
		PanelAddrs:        appsecPanelAddrs(),
		WebmailHosts:      webmailHosts,
		BotScope:          scope,
		BotExemptHosts:    exemptHosts,
		BotIncludeHosts:   includeHosts,
		BotPathExclusions: pathExclusions,
		VhostNames:        appseccfg.LocalVhostNames(),
	}
}

// csBotDetectionRefreshExemptHandler re-renders jabali-bot-exempt.yaml from the
// current per-domain opt-out state file and reloads crowdsec on a real change.
// The panel reconciler calls this EVERY pass while bot detection is on (a
// per-tick idempotent loop, not a change-triggered one — a single failed call
// must never leave the exemptions stale: write-on-diff makes the steady state a
// cheap render+memcmp, and convergence is guaranteed).
//
// A change here is to an appsec-config's CONTENT, not the acquisition's
// datasource list, so SIGHUP (reload) is enough — same as geoblock. Bot
// detection off ⇒ the exempt config isn't composed into the acquis, so there is
// nothing to reload; the next botdetection.set renders it fresh.
//
// The call also carries the bot challenge page (`challenge_page`, the panel's
// bot_challenge page template). On CrowdSec >= 1.8.3 the page is written
// under the data dir and jabali-bot-exempt names it (challenge.template_path).
// An older engine does not know the key and would not start with it, so there
// the page is ignored and the key is never written. A panel that sends no
// page keeps the page file on disk as it is.
//
// The two files are one change: both are written, `crowdsec -t` checks them,
// and on a failure both go back to their bytes with no reload. So the exempt
// config names the page only while the page file is on disk and CrowdSec
// accepted the pair.
func csBotDetectionRefreshExemptHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		ChallengePage *string `json:"challenge_page"`
	}
	// The reconciler of an older panel sends {} and other callers nothing.
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, csInvalidArg(fmt.Sprintf("parse params: %v", err))
		}
	}
	appsecConfigMu.Lock()
	defer appsecConfigMu.Unlock()
	mode := readBotDetectionMode()
	if mode == "off" {
		return map[string]any{"mode": "off", "reloaded": false}, nil
	}

	var prevPage []byte
	hadPage := false
	if checkChallengePageDir() == nil {
		var err error
		if prevPage, hadPage, err = snapshotFile(challengePagePath); err != nil {
			return nil, csInternal("read challenge page", err)
		}
	}
	prevExempt, hadExempt, err := snapshotFile(botExemptConfigPath)
	if err != nil {
		return nil, csInternal("read bot-exempt config", err)
	}

	usePage, writePage := false, false
	if challengePageSupported(ctx) {
		if p.ChallengePage == nil {
			usePage = challengePageOnDiskValid()
		} else {
			if err := appseccfg.ValidateChallengePage(*p.ChallengePage); err != nil {
				return nil, csInvalidArg(fmt.Sprintf("bot challenge page refused, no change applied: %v", err))
			}
			usePage = true
			writePage = !hadPage || string(prevPage) != *p.ChallengePage
		}
	}
	opts := botExemptOpts(readBotScope())
	opts.ChallengePage = usePage
	body := appseccfg.RenderBotExempt(opts)
	writeExempt := !hadExempt || string(prevExempt) != body
	if !writePage && !writeExempt {
		return map[string]any{"mode": mode, "reloaded": false}, nil
	}

	restore := func() {
		if writePage {
			restoreAppsecFile(challengePagePath, prevPage, hadPage)
		}
		restoreAppsecFile(botExemptConfigPath, prevExempt, hadExempt)
	}
	// The page first: the config must never name a page that is not there.
	// A failed page write changed nothing (the write is atomic), and may mean
	// the directory was refused, so nothing is restored through it.
	if writePage {
		if err := writeChallengePage(*p.ChallengePage); err != nil {
			return nil, err
		}
	}
	if writeExempt {
		if err := writeAppsecFile(botExemptConfigPath, body); err != nil {
			restore()
			return nil, err
		}
	}
	if verr := validateCrowdsecConfig(ctx); verr != nil {
		restore()
		return nil, csInvalidArg(fmt.Sprintf("bot detection exemptions failed validation, no change applied: %v", verr))
	}
	if err := reloadCrowdsec(ctx); err != nil {
		return nil, err
	}
	return map[string]any{"mode": mode, "reloaded": true}, nil
}

// challengePageOnDiskValid reports whether the challenge page file exists, in
// a directory checkChallengePageDir accepts, and passes the page checks.
func challengePageOnDiskValid() bool {
	if checkChallengePageDir() != nil {
		return false
	}
	b, ok := readFileOK(challengePagePath)
	return ok && appseccfg.ValidateChallengePage(string(b)) == nil
}

// checkChallengePageDir refuses a page directory that is not a real directory
// owned by root, or that group or others can write. CrowdSec publishes the
// page to every challenged visitor and follows symlinks, so a symlink in the
// directory's place, or a directory another account controls or can write,
// could publish any file CrowdSec can read.
func checkChallengePageDir() error {
	dir := filepath.Dir(challengePagePath)
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory (a symlink is refused)", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != challengePageDirUID {
		return fmt.Errorf("%s is not owned by root", dir)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by group or others", dir)
	}
	return nil
}

// writeChallengePage writes the bot challenge page for CrowdSec to read,
// making its directory (0755) on the first write.
func writeChallengePage(content string) error {
	dir := filepath.Dir(challengePagePath)
	if err := os.Mkdir(dir, 0o755); err == nil {
		// CrowdSec reads the page as its own user: 0755 whatever the umask.
		if err := os.Chmod(dir, 0o755); err != nil {
			return csInternal("chmod "+dir, err)
		}
	} else if !os.IsExist(err) {
		return csInternal("mkdir "+dir, err)
	}
	if err := checkChallengePageDir(); err != nil {
		return csInternal("bot challenge page not written", err)
	}
	return writeAppsecFile(challengePagePath, content)
}

func installBotCollections(ctx context.Context, mode string) error {
	args := append([]string{"collections", "install"}, botCollectionsForMode(mode)...)
	if out, err := execCommandContext(ctx, "cscli", args...).CombinedOutput(); err != nil {
		return csInternal("cscli collections install (bot-challenge)",
			fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out))))
	}
	return nil
}

// enumerateBotChallengeConfigs lists the enabled appsec-CONFIG names that
// belong to the bot-challenge set. The leaf set is version-dependent, so we
// discover it from cscli rather than hardcode it (a collection NAME in the
// acquis would FATAL the engine — only leaf config names are valid).
func enumerateBotChallengeConfigs(ctx context.Context) ([]string, error) {
	out, err := execCommandContext(ctx, "cscli", "appsec-configs", "list", "-o", "json").Output()
	if err != nil {
		return nil, csInternal("cscli appsec-configs list", err)
	}
	var parsed struct {
		Configs []struct {
			Name string `json:"name"`
		} `json:"appsec-configs"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, csInternal("parse appsec-configs json", err)
	}
	var names []string
	for _, c := range parsed.Configs {
		if strings.Contains(c.Name, "bot-challenge") {
			names = append(names, c.Name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// filterThreshold drops the OTHER threshold's scoring config so switching
// balanced<->permissive can't leave both loaded (double-scoring).
func filterThreshold(leaves []string, mode string) []string {
	drop := "scoring-permissive"
	if mode == "permissive" {
		drop = "scoring-balanced"
	}
	out := make([]string, 0, len(leaves))
	for _, n := range leaves {
		if strings.Contains(n, drop) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// requireBotDetectionSupport version-gates: the challenge funcs
// (SendChallenge/ExemptFromChallenge) exist only in CrowdSec engine >= 1.8,
// and the bouncer must be >= 1.2.x to serve the challenge (challenge.lua).
func requireBotDetectionSupport(ctx context.Context) error {
	ev := crowdsecEngineVersion(ctx)
	if !versionAtLeast(ev, 1, 8) {
		return csInvalidArg(fmt.Sprintf(
			"bot detection needs CrowdSec engine >= 1.8 (have %q) — upgrade crowdsec first",
			ev))
	}
	bv := bouncerVersion(ctx)
	if !versionAtLeast(bv, 1, 2) {
		return csInvalidArg(fmt.Sprintf(
			"bot detection needs crowdsec-nginx-bouncer >= 1.2.2 (have %q) — upgrade the bouncer first",
			bv))
	}
	return nil
}

func crowdsecEngineVersion(ctx context.Context) string {
	out, err := execCommandContext(ctx, "cscli", "version").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(line), "version:") {
			return strings.TrimSpace(line[len("version:"):])
		}
	}
	return ""
}

func bouncerVersion(ctx context.Context) string {
	out, err := execCommandContext(ctx, "dpkg-query", "-W", "-f=${Version}", "crowdsec-nginx-bouncer").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// lastEngineVersion is the last engine version read that parsed. One failed
// `cscli version` must not drop challenge.template_path for a pass: that is a
// write and a reload, and another pair on the next pass to put it back.
var (
	lastEngineVersionMu sync.Mutex
	lastEngineVersion   string
)

// challengePageSupported reports whether the engine knows
// `challenge.template_path`: CrowdSec 1.8.3 or later. 1.8.0 to 1.8.2 load
// appsec-configs strictly and do not start with the key. A failed read uses
// the last version that parsed; with none, the answer is no (fail closed).
// A stale answer is still safe: the write has to pass `crowdsec -t`.
func challengePageSupported(ctx context.Context) bool {
	v := crowdsecEngineVersion(ctx)
	lastEngineVersionMu.Lock()
	defer lastEngineVersionMu.Unlock()
	if _, ok := parseVersion3(v); ok {
		lastEngineVersion = v
	}
	return versionAtLeastPatch(lastEngineVersion, 1, 8, 3)
}

// parseVersion3 reads major.minor.patch from a version string
// ("v1.8.3-debian-...", "1.8.10").
func parseVersion3(v string) ([3]int, bool) {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexByte(v, '-'); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 3 {
		return out, false
	}
	for i := range out {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// versionAtLeastPatch compares a version string to major.minor.patch.
// Unparseable, or without a patch number → false (fail-closed).
func versionAtLeastPatch(v string, major, minor, patch int) bool {
	got, ok := parseVersion3(v)
	if !ok {
		return false
	}
	for i, want := range [3]int{major, minor, patch} {
		if got[i] != want {
			return got[i] > want
		}
	}
	return true
}

// versionAtLeast compares a version string ("v1.8.0-debian-...", "1.2.2") to
// wantMajor.wantMinor. Unparseable → false (fail-closed: the gate refuses).
func versionAtLeast(v string, wantMajor, wantMinor int) bool {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexByte(v, '-'); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return false
	}
	maj, e1 := strconv.Atoi(parts[0])
	min, e2 := strconv.Atoi(parts[1])
	if e1 != nil || e2 != nil {
		return false
	}
	if maj != wantMajor {
		return maj > wantMajor
	}
	return min >= wantMinor
}

func validateCrowdsecConfig(ctx context.Context) error {
	if out, err := execCommandContext(ctx, "crowdsec", "-t").CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// restartCrowdsec is used (not reloadCrowdsec) whenever the acquisition
// changes — SIGHUP does not bind new/changed datasources.
func restartCrowdsec(ctx context.Context) error {
	if out, err := execCommandContext(ctx, "systemctl", "restart", "crowdsec").CombinedOutput(); err != nil {
		return csInternal("systemctl restart crowdsec", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out))))
	}
	return nil
}

func readFileOK(path string) ([]byte, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return b, true
}

// snapshotFile reads path for a rollback. A missing file is had=false; a file
// that exists but cannot be read is an error, so the caller stops before it
// writes: treating it as absent would let a rollback delete it or leave a
// failed render in place.
func snapshotFile(path string) (b []byte, had bool, err error) {
	b, err = os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

// writeAppsecFile wraps the shared writeFileAtomic with a csInternal error so
// a failure surfaces cleanly over the agent wire.
func writeAppsecFile(path, body string) error {
	if err := writeFileAtomic(path, []byte(body), 0o644); err != nil {
		return csInternal("write "+path, err)
	}
	return nil
}

// rollbackAppsecFiles restores the acquis + jabali-appsec to their pre-change
// bytes and removes the exemption config if it did not exist before. Called
// only on a `crowdsec -t` failure, before any restart — so the still-running
// crowdsec keeps its known-good in-memory config while the files on disk are
// returned to a state that will start cleanly. An exemption config that did
// exist goes back to its bytes too: the one just written may be the reason
// validation failed.
func rollbackAppsecFiles(prevAcquis []byte, hadAcquis bool, prevAppsec []byte, hadAppsec bool, prevExempt []byte, hadExempt bool) {
	if hadAcquis {
		_ = writeAppsecFile(appsecAcquisPath, string(prevAcquis))
	}
	if hadAppsec {
		_ = writeAppsecFile(appsecRulePath, string(prevAppsec))
	}
	restoreAppsecFile(botExemptConfigPath, prevExempt, hadExempt)
}

// restoreAppsecFile puts path back as a snapshot found it: its bytes, or absent.
func restoreAppsecFile(path string, prev []byte, had bool) {
	if had {
		_ = writeAppsecFile(path, string(prev))
		return
	}
	_ = os.Remove(path)
}
