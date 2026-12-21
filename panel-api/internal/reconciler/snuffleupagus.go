// Package reconciler — Snuffleupagus active.rules renderer (M41, ADR-0088).
//
// Reads:  snuffleupagus_state.mode + snuffleupagus_rule_overrides
// Writes: /etc/jabali/snuffleupagus/active.rules (atomic temp-file rename)
// Calls:  agent snuffleupagus.reload (graceful FPM pool reload) on change.
//
// Triggered:
//   - on every panel boot (idempotent — no-op if file SHA matches DB sha)
//   - whenever an admin POSTs /admin/security/snuffleupagus/mode or
//     toggles a rule
package reconciler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

var simulationRe = regexp.MustCompile(`\.drop\(\)(?:\.simulation\(\))?;`)

var trialEvalBlacklistRe = regexp.MustCompile(`^sp\.eval_blacklist\.list\("(?:[^"\\]|\\.)*"\);$`)

// sp.upload_validation has no .drop(): its script's verdict is enforced unless
// the rule carries .simulation(). The capture is the script path.
var uploadValidationRe = regexp.MustCompile(`^\s*sp\.upload_validation\.script\("([^"]+)"\)`)

// snufScriptUsable reports whether every tenant can run the upload script. With
// the script missing Snuffleupagus rejects the whole rules file and PHP runs
// with no rules at all (0.14, checked on the test box); a script PHP cannot
// exec rejects every upload.
var snufScriptUsable = func(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o005 == 0o005
}

const snufActiveRulesPath = "/etc/jabali/snuffleupagus/active.rules"

// Variables so tests can render from the repo bundle.
var (
	snufBundleDir      = "/usr/share/jabali/snuffleupagus/rules"
	snufFallbackBundle = "/opt/jabali-panel/install/snuffleupagus/rules"
)

// SnuffleupagusReconciler renders the active.rules file from DB state.
type SnuffleupagusReconciler struct {
	Repo      repository.SnuffleupagusRepository
	Agent     agent.AgentInterface
	BundleDir string // empty uses the installed bundle paths
}

// Reconcile renders the active rules file based on state + overrides.
// No-op if the rendered SHA matches last_applied_sha256.
func (r *SnuffleupagusReconciler) Reconcile(ctx context.Context) error {
	state, err := r.Repo.GetState(ctx)
	if err != nil {
		return fmt.Errorf("get state: %w", err)
	}
	overrides, err := r.Repo.ListOverrides(ctx)
	if err != nil {
		return fmt.Errorf("list overrides: %w", err)
	}

	rendered, err := r.renderActiveRules(state.Mode, overrides)
	if err != nil {
		return fmt.Errorf("render: %w", err)
	}
	sum := sha256.Sum256(rendered)
	sha := hex.EncodeToString(sum[:])

	if state.LastAppliedSha256 != nil && *state.LastAppliedSha256 == sha {
		// DB says already applied — but verify the file on disk still matches.
		// If someone edited active.rules manually (or the file is missing),
		// we must re-apply regardless of the DB SHA.
		if diskSHAMatches(snufActiveRulesPath, sha) {
			return nil
		}
	}

	// panel-api is ProtectSystem=strict (M25); /etc is read-only here.
	// Delegate the write + FPM reload to the agent — same trust boundary
	// as every other privileged config write (nft, audit rules, ...).
	if r.Agent == nil {
		return fmt.Errorf("agent not configured; cannot apply rules")
	}
	actx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := r.Agent.Call(actx, "snuffleupagus.apply_rules", map[string]any{
		"body": string(rendered),
	}); err != nil {
		return fmt.Errorf("agent apply_rules: %w", err)
	}

	now := time.Now().UTC()
	if err := r.Repo.UpdateState(ctx, state.Mode, &now, &sha); err != nil {
		return fmt.Errorf("update state: %w", err)
	}
	return nil
}

// diskSHAMatches returns true if the file at path exists and its SHA256
// hex matches expected. Any read error (missing file, permission denied)
// returns false so the caller re-renders.
func diskSHAMatches(path, expected string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == expected
}

// renderActiveRules composes the bundle for the given mode. The upload scan
// is enforced in every mode, with other active rules simulated in simulation
// mode and enforced in enforce mode. Both modes append log-only trial rules
// after the active rules. Operator overrides comment out individual rules.
func (r *SnuffleupagusReconciler) renderActiveRules(mode models.SnuffleupagusMode, overrides []models.SnuffleupagusRuleOverride) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("# Jabali Snuffleupagus active rules -- RENDERED, do not edit.\n")
	buf.WriteString(fmt.Sprintf("# mode=%s rendered_at=%s\n\n", mode, time.Now().UTC().Format(time.RFC3339)))

	// Snuffleupagus v0.13 has NO master switch: `sp.global.enable(0)` is not
	// a valid directive — it fatals "Unexpected keyword 'enable'", which
	// crashes PHP-FPM and 500s every site on the pool (GH #718). "Off" loads
	// no rule but the upload scan. The `# mode=off` header written above is
	// the marker the agent status handler reads to report the mode.
	off := mode == models.SnuffleupagusModeOff

	// Concat bundle files in numeric prefix order.
	bundleDir := r.BundleDir
	if bundleDir == "" {
		bundleDir = snufBundleDir
		if _, err := os.Stat(bundleDir); err != nil {
			bundleDir = snufFallbackBundle
		}
	}
	// Top-level files supply the active rules. Pending files are handled below.
	files, err := filepath.Glob(filepath.Join(bundleDir, "*.rules"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	// RuleName starts with <file>#<line> for active rules or
	// trial:<file>#<line> for trial rules, followed by a display name.
	disabledLines := map[string]bool{}
	for _, ov := range overrides {
		if !ov.Enabled {
			key := ov.RuleName
			if sp := strings.IndexByte(key, ' '); sp > 0 {
				key = key[:sp]
			}
			disabledLines[key] = true
		}
	}
	activeEvalBlacklist := false
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", f, err)
		}
		base := filepath.Base(f)
		buf.WriteString(fmt.Sprintf("\n# --- %s ---\n", base))
		for i, line := range strings.Split(string(data), "\n") {
			m := uploadValidationRe.FindStringSubmatch(line)
			if off && m == nil {
				continue
			}
			if disabledLines[base+"#"+strconv.Itoa(i+1)] {
				buf.WriteString("# DISABLED by operator: " + line + "\n")
				continue
			}
			if m != nil && !snufScriptUsable(m[1]) {
				buf.WriteString("# SKIPPED, script not installed: " + line + "\n")
				continue
			}
			if mode == models.SnuffleupagusModeSimulation {
				line = string(simulationRe.ReplaceAll([]byte(line), []byte(".drop().simulation();")))
			}
			if strings.HasPrefix(strings.TrimSpace(line), "sp.eval_blacklist") {
				activeEvalBlacklist = true
			}
			buf.WriteString(line + "\n")
		}
	}

	if !off {
		if err := renderTrialRules(&buf, bundleDir, disabledLines, activeEvalBlacklist); err != nil {
			return nil, err
		}
	}

	// Record the disabled rules and reasons for operators auditing the file.
	if len(overrides) > 0 {
		buf.WriteString("\n# --- operator overrides ---\n")
		for _, ov := range overrides {
			if !ov.Enabled {
				reason := ""
				if ov.Reason != nil {
					reason = strings.ReplaceAll(*ov.Reason, "\n", " ")
				}
				// %+q escapes non-ASCII: Snuffleupagus up to v0.13 stops
				// parsing at the first byte > 0x7f, comments included.
				buf.WriteString(fmt.Sprintf("# DISABLED rule=%+q reason=%+q at=%s\n",
					ov.RuleName, reason, ov.SetAt.UTC().Format(time.RFC3339)))
			}
		}
	}

	return buf.Bytes(), nil
}

// SnuffleupagusTrialRuleKey identifies a trial line in rule names and log aliases.
func SnuffleupagusTrialRuleKey(file string, line int) string {
	return "trial:" + filepath.Base(file) + "#" + strconv.Itoa(line)
}

func renderTrialRules(buf *bytes.Buffer, bundleDir string, disabledLines map[string]bool, activeEvalBlacklist bool) error {
	files, err := filepath.Glob(filepath.Join(bundleDir, "pending", "*.rules"))
	if err != nil {
		return fmt.Errorf("find trial rules: %w", err)
	}
	if len(files) == 0 {
		return nil
	}

	// An allow ends evaluation. Keep these after the active rules and before
	// the trial drops so CMS exceptions can scope the latter.
	var allows, rules strings.Builder
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("read trial rules %s: %w", file, err)
		}
		source := "pending/" + filepath.Base(file)
		fmt.Fprintf(&rules, "\n# --- trial: %s ---\n", source)
		lines := strings.Split(string(data), "\n")
		for i, raw := range lines {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key := SnuffleupagusTrialRuleKey(file, i+1)
			functionRule := strings.HasPrefix(line, "sp.disable_function.")
			dropSuffix := ".drop();"
			if strings.HasSuffix(line, ".drop().simulation();") {
				dropSuffix = ".drop().simulation();"
			}
			switch {
			case i > 0 && strings.TrimSpace(lines[i-1]) == "# trial: no":
				line = "# SKIPPED trial (trial: no): " + line
			case disabledLines[key]:
				line = "# DISABLED by operator: " + line
			case functionRule && strings.HasSuffix(line, ".allow();"):
				allows.WriteString(raw + "\n")
				continue
			case functionRule && strings.HasSuffix(line, dropSuffix):
				if strings.Contains(line, ".alias(") {
					line = "# SKIPPED trial (has alias): " + line
				} else {
					line = strings.TrimSuffix(line, dropSuffix) + fmt.Sprintf(".alias(%+q).drop().simulation();", key)
				}
			case trialEvalBlacklistRe.MatchString(line):
				if activeEvalBlacklist {
					line = "# SKIPPED trial (active eval_blacklist): " + line
				} else {
					line = strings.TrimSuffix(line, ";") + ".simulation();"
				}
			default:
				line = "# SKIPPED trial (not a function rule): " + line
			}
			rules.WriteString(line + "\n")
		}
	}
	buf.WriteString("\n# --- trial rules: log only ---\n")
	buf.WriteString(allows.String())
	buf.WriteString(rules.String())
	return nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".active.rules.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
