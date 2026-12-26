// Package commands — security_snuffleupagus.go (M41, ADR-0088)
//
// Agent-side handlers for the Snuffleupagus PHP-hardening module.
// snuffleupagus.status — reports loaded .so per PHP minor + active rule SHA.
// snuffleupagus.reload — graceful-reload every per-PHP-version FPM unit after
// the panel reconciler rewrites active.rules.
// snuffleupagus.apply_rules — loads the new rules with every installed PHP
// minor first, and publishes them only if each one accepts them.
//
// The journalctl-tail incident ingest pipeline lives in a sibling
// long-running goroutine (snuffleupagus_ingest.go); it pushes rows back
// to panel-api via the internal /admin/security/snuffleupagus/_ingest
// endpoint so panel-api owns persistence.
package commands

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

var (
	snuffleupagusActiveRulesPath = "/etc/jabali/snuffleupagus/active.rules"
	snuffleupagusActiveRulesDir  = "/etc/jabali/snuffleupagus"
	snuffleupagusPHPBinPrefix    = "/usr/bin/php"
)

var phpMinorDirRe = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)

type snufMinor struct {
	minor string
	bin   string
	so    string
}

func snuffleupagusPHPMinors() []snufMinor {
	entries, err := os.ReadDir(phpEtcRoot)
	if err != nil {
		return nil
	}
	var minors []snufMinor
	for _, entry := range entries {
		minor := entry.Name()
		if !entry.IsDir() || !phpMinorDirRe.MatchString(minor) {
			continue
		}
		// Package removal can leave /etc/php/<minor> behind.
		bin := snuffleupagusPHPBinPrefix + minor
		if _, err := os.Stat(bin); err != nil {
			continue
		}
		so := filepath.Join(snuffleupagusLibRoot, minor, "snuffleupagus.so")
		minors = append(minors, snufMinor{minor: minor, bin: bin, so: so})
	}
	return minors
}

func installedSnuffleupagusMinors() []snufMinor {
	minors := snuffleupagusPHPMinors()
	installed := minors[:0]
	for _, minor := range minors {
		if _, err := os.Stat(minor.so); err == nil {
			installed = append(installed, minor)
		}
	}
	return installed
}

func validateSnuffleupagusRules(ctx context.Context, path string) error {
	for _, minor := range installedSnuffleupagusMinors() {
		checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		out, err := execCommandContext(checkCtx, minor.bin, "-n",
			"-d", "extension="+minor.so, "-d", "sp.configuration_file="+path,
			"-r", "exit(0);").CombinedOutput()
		if ctxErr := checkCtx.Err(); ctxErr != nil {
			err = ctxErr
		}
		cancel()
		if err == nil {
			continue
		}

		prefix := fmt.Sprintf("PHP %s rejects the PHP Defense rules: ", minor.minor)
		var details []string
		for line := range strings.SplitSeq(string(out), "\n") {
			if !strings.Contains(line, "[config]") {
				continue
			}
			details = append(details, strings.Map(func(r rune) rune {
				if unicode.IsControl(r) {
					return -1
				}
				return r
			}, line))
			if len(details) == 3 {
				break
			}
		}
		if len(details) == 0 {
			return fmt.Errorf("%s%w", prefix, err)
		}
		return fmt.Errorf("%s", clipBytes(prefix+strings.Join(details, "\n"), 1024))
	}
	return nil
}

type snuffleupagusStatusResponse struct {
	Enabled           bool                          `json:"enabled"`
	Mode              string                        `json:"mode"`
	ActiveRulesSha256 string                        `json:"active_rules_sha256,omitempty"`
	PhpVersionsLoaded []snuffleupagusPhpVersionStat `json:"php_versions_loaded"`
}

type snuffleupagusPhpVersionStat struct {
	Minor       string `json:"minor"`
	ExtensionSO string `json:"extension_so"`
	Loaded      bool   `json:"loaded"`
}

func snuffleupagusStatusHandler(ctx context.Context, _ json.RawMessage) (any, error) {
	resp := snuffleupagusStatusResponse{
		PhpVersionsLoaded: []snuffleupagusPhpVersionStat{},
	}

	// Active rules SHA for change-detection vs DB.
	if data, err := os.ReadFile(snuffleupagusActiveRulesPath); err == nil {
		sum := sha256.Sum256(data)
		resp.ActiveRulesSha256 = hex.EncodeToString(sum[:])
		// Mode read: off is a comment-only (empty) ruleset carrying the
		// `# mode=off` header (GH #718 — `sp.global.enable(0);` fatals FPM and
		// is no longer emitted). The legacy `sp.global.enable(0);` marker is
		// still recognised so a host mid-update reports off correctly.
		switch m := phpDefenseModeRE.FindSubmatch(data); {
		case m != nil:
			resp.Mode = string(m[1])
		case bytes.Contains(data, []byte("# mode=off")) || bytes.Contains(data, []byte("sp.global.enable(0);")):
			resp.Mode = "off"
		case bytes.Contains(data, []byte(".simulation();")):
			resp.Mode = "simulation"
		default:
			resp.Mode = "enforce"
		}
		resp.Enabled = resp.Mode != "off"
	}

	hasExtension := map[string]bool{}
	for _, minor := range installedSnuffleupagusMinors() {
		hasExtension[minor.minor] = true
	}
	// Report PHP versions without the extension too. GH #677: A version
	// counts as loaded only if its FPM drop-in is present.
	for _, minor := range snuffleupagusPHPMinors() {
		loaded := false
		if hasExtension[minor.minor] {
			fpmDrop := filepath.Join(phpEtcRoot, minor.minor, "fpm/conf.d/30-jabali-snuffleupagus.ini")
			_, err := os.Stat(fpmDrop)
			loaded = err == nil
		}
		resp.PhpVersionsLoaded = append(resp.PhpVersionsLoaded, snuffleupagusPhpVersionStat{
			Minor:       minor.minor,
			ExtensionSO: minor.so,
			Loaded:      loaded,
		})
	}

	return resp, nil
}

type snuffleupagusReloadResponse struct {
	Pools []snuffleupagusPoolReloadResult `json:"pools"`
	// Failed counts the pools whose gate or reload failed.
	Failed int `json:"failed"`
}

// snuffleupagusPoolsFailedError is the reload handler's error when some pools
// failed; the response lists them. The rules apply does not return it: the
// rules file is written, and the panel records the pools that stayed on the old
// rules.
type snuffleupagusPoolsFailedError struct{ msg string }

func (e *snuffleupagusPoolsFailedError) Error() string { return e.msg }

type snuffleupagusPoolReloadResult struct {
	Unit   string `json:"unit"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// snuffleupagusReloadHandler issues `systemctl reload-or-restart` against
// every active per-user FPM unit (jabali-fpm@<user>.service, M9.6/M25
// per-user pools — system phpX.Y-fpm is masked). Reload is graceful: in-
// flight requests finish before workers respawn with the new active.rules.
func snuffleupagusReloadHandler(ctx context.Context, _ json.RawMessage) (any, error) {
	resp := snuffleupagusReloadResponse{Pools: []snuffleupagusPoolReloadResult{}}

	listCmd := execCommandContext(ctx,
		"systemctl", "list-units", "jabali-fpm@*.service",
		"--no-legend", "--no-pager", "--state=loaded",
	)
	out, err := listCmd.Output()
	if err != nil {
		return resp, nil
	}
	var units []string
	for _, line := range bytes.Split(out, []byte("\n")) {
		fields := bytes.Fields(line)
		if len(fields) == 0 {
			continue
		}
		// First field can be a UTF-8 bullet ("●"); take the first token
		// that ends with .service.
		for _, f := range fields {
			if bytes.HasSuffix(f, []byte(".service")) {
				units = append(units, string(f))
				break
			}
		}
	}
	sort.Strings(units)

	var failed []string
	for _, unit := range units {
		if gerr := gateFPMStart(ctx, strings.TrimSuffix(strings.TrimPrefix(unit, "jabali-fpm@"), ".service")); gerr != nil {
			resp.Pools = append(resp.Pools, snuffleupagusPoolReloadResult{Unit: unit, OK: false, Detail: gerr.Error()})
			failed = append(failed, unit)
			continue
		}
		cmd := execCommandContext(ctx, "systemctl", "reload-or-restart", unit)
		rOut, err := cmd.CombinedOutput()
		if err != nil {
			resp.Pools = append(resp.Pools, snuffleupagusPoolReloadResult{
				Unit:   unit,
				OK:     false,
				Detail: fmt.Sprintf("%v: %s", err, string(rOut)),
			})
			failed = append(failed, unit)
			continue
		}
		resp.Pools = append(resp.Pools, snuffleupagusPoolReloadResult{Unit: unit, OK: true})
	}

	// GH #707: a failed FPM reload means those pools keep serving with STALE
	// Snuffleupagus rules (or PHP Defense effectively off) while the DB/UI would
	// otherwise report the new policy as applied. Surface it as an error so the
	// apply is not marked successful on a partial reload.
	if len(failed) > 0 {
		resp.Failed = len(failed)
		return resp, &snuffleupagusPoolsFailedError{msg: fmt.Sprintf("%d of %d PHP-FPM pool reload(s) failed — PHP Defense may be stale on: %s", len(failed), len(units), strings.Join(failed, ", "))}
	}
	return resp, nil
}

type snuffleupagusApplyParams struct {
	// Body is the full text of the rendered active.rules file. The
	// panel-api's reconciler computes the SHA, diffs vs DB state, and
	// only invokes apply when a write is actually needed — so this
	// handler doesn't dedupe.
	Body string `json:"body"`
}

type snuffleupagusApplyResponse struct {
	Sha256 string `json:"sha256"`
	// Failed counts the pools that stayed on the old rules.
	Failed int                             `json:"failed"`
	Pools  []snuffleupagusPoolReloadResult `json:"pools"`
}

// snuffleupagusApplyHandler atomically writes the panel-rendered rules
// to /etc/jabali/snuffleupagus/active.rules, then reload-or-restarts
// every per-user FPM unit. The panel-api process is read-only on /etc
// (M25 ProtectSystem=strict) — this delegation keeps the privileged
// write inside the agent profile boundary.
func snuffleupagusApplyHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var p snuffleupagusApplyParams
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	if p.Body == "" {
		return nil, fmt.Errorf("body required")
	}
	if err := os.MkdirAll(snuffleupagusActiveRulesDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir: %w", err)
	}
	tmp, err := os.CreateTemp(snuffleupagusActiveRulesDir, ".active.rules.*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create temp: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write([]byte(p.Body)); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("write: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("chmod: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := validateSnuffleupagusRules(ctx, tmpName); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpName, snuffleupagusActiveRulesPath); err != nil {
		return nil, fmt.Errorf("rename: %w", err)
	}
	sum := sha256.Sum256([]byte(p.Body))
	resp := snuffleupagusApplyResponse{
		Sha256: hex.EncodeToString(sum[:]),
	}
	// GH #1701: pools whose package lifts the exec bans run their own copy of
	// the rules. Rebuild those from the new body before the reload, so a mode or
	// rule change reaches them too. A copy that could not be rebuilt is stale,
	// so the apply must not report success (same reasoning as GH #707 below).
	regenErr := regeneratePoolPHPDefenseRules()
	// GH #707: a pool that did not reload serves STALE rules. The response says
	// which (Failed, Pools); the panel marks those pools, so the DB/UI do not
	// claim a policy that is not live.
	reload, reloadErr := snuffleupagusReloadHandler(ctx, nil)
	if r, ok := reload.(snuffleupagusReloadResponse); ok {
		resp.Pools, resp.Failed = r.Pools, r.Failed
	}
	// The rules file is written: pools that failed their gate or reload are in
	// the response, not an error, so the panel records the new SHA and does not
	// push to every pool again. Anything else stays an error.
	var poolsFailed *snuffleupagusPoolsFailedError
	if errors.As(reloadErr, &poolsFailed) {
		reloadErr = nil
	}
	return resp, snuffleupagusApplyErr(reloadErr, regenErr)
}

// snuffleupagusApplyErr reports both failures of a rules apply. A pool whose
// unit fails to reload is a standing condition on some boxes, so returning
// only the reload error would hide every pool-copy rebuild failure behind it,
// and a stale copy keeps the old mode for that pool.
func snuffleupagusApplyErr(reloadErr, regenErr error) error {
	switch {
	case reloadErr != nil && regenErr != nil:
		return fmt.Errorf("%w; %w", reloadErr, regenErr)
	case reloadErr != nil:
		return reloadErr
	default:
		return regenErr
	}
}

func init() {
	Default.Register("snuffleupagus.status", snuffleupagusStatusHandler)
	Default.Register("snuffleupagus.reload", snuffleupagusReloadHandler)
	Default.Register("snuffleupagus.apply_rules", snuffleupagusApplyHandler)
}
