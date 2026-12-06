package commands

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// Node.js majors other than the system's 22 (ADR-0182) live under
// nodeRuntimeRoot, root-owned and readable by everyone:
//
//	<root>/<major>/<version>/  one release, e.g. 24/24.23.0
//	<root>/<major>/current     -> <version>, flipped atomically
//
// An app on that major runs <root>/<major>/current/bin/node, so a patch
// release reaches it with a restart and nothing else. Vars so tests can move
// them.
var (
	nodeRuntimeRoot    = "/opt/jabali/node"
	nodeRuntimeUnitDir = pythonAppUnitDir
	nodeRuntimeGOARCH  = runtime.GOARCH
)

// nodeRuntimeMajors are the majors an admin can install. 22 is the system's
// NodeSource build, which apt keeps patched.
var nodeRuntimeMajors = agentwire.NodeRuntimeMajors

// nodeReleaseTrust is the keyring and the pinned fingerprints a release's
// SHASUMS256.txt is checked against. A var so tests can sign their own
// releases.
var nodeReleaseTrust = func() ([]byte, []string, error) {
	ring, err := nodeReleaseKeyring()
	return ring, nodeReleaseFingerprints, err
}

// nodeRuntimeOpUnit runs an install or update the admin UI started.
const nodeRuntimeOpUnit = "jabali-node-runtime-op.service"

// nodeRuntimeTimerUnit is the daily update's unit (install/systemd).
const nodeRuntimeTimerUnit = "jabali-node-runtime.service"

func nodeRuntimeBusyErr() error {
	return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: agentwire.MsgNodeRuntimeBusy}
}

// nodeUnitState is a unit's ActiveState ("active", "activating", ...).
func nodeUnitState(ctx context.Context, unit string) string {
	out, _ := execCommandContext(ctx, "systemctl", "is-active", unit).Output()
	return strings.TrimSpace(string(out))
}

func nodeUnitRunning(state string) bool { return state == "active" || state == "activating" }

// jabaliCLI is the panel's CLI, which the op unit runs.
const jabaliCLI = "/usr/local/bin/jabali"

func nodeRuntimeAllowed(major string) bool {
	for _, m := range nodeRuntimeMajors {
		if m == major {
			return true
		}
	}
	return false
}

// nodeRuntimeArch is the release-file arch for this host.
func nodeRuntimeArch() (string, error) {
	switch nodeRuntimeGOARCH {
	case "amd64":
		return "x64", nil
	case "arm64":
		return "arm64", nil
	}
	return "", fmt.Errorf("Node.js releases are installed on x64 and arm64 only, not %s", nodeRuntimeGOARCH)
}

// nodeRuntimeBin is the node binary of a major's current release.
func nodeRuntimeBin(major string) string {
	return filepath.Join(nodeRuntimeRoot, major, "current", "bin", "node")
}

// nodeRuntimeCurrent is the version a major's current link points at, or "".
func nodeRuntimeCurrent(major string) string {
	v, err := os.Readlink(filepath.Join(nodeRuntimeRoot, major, "current"))
	if err != nil || !nodeVersionRe.MatchString(v) || !strings.HasPrefix(v, major+".") {
		return ""
	}
	if fi, err := os.Lstat(filepath.Join(nodeRuntimeRoot, major, v)); err != nil || !fi.IsDir() {
		return ""
	}
	return v
}

// nodeRuntimeVersions are the release directories a major holds, oldest
// first.
func nodeRuntimeVersions(major string) []string {
	entries, _ := os.ReadDir(filepath.Join(nodeRuntimeRoot, major))
	var vs []string
	for _, e := range entries {
		if e.IsDir() && nodeVersionRe.MatchString(e.Name()) && strings.HasPrefix(e.Name(), major+".") {
			vs = append(vs, e.Name())
		}
	}
	sort.Slice(vs, func(i, j int) bool { return compareNodeVersions(vs[i], vs[j]) < 0 })
	return vs
}

// lockNodeRuntime serialises install, update and remove.
func lockNodeRuntime() (func(), error) {
	if err := os.MkdirAll(nodeRuntimeRoot, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(nodeRuntimeRoot, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nodeRuntimeBusyErr()
		}
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

// The last failure per major, for the admin's list: <root>/.errors/<major>.json.
type nodeRuntimeFailure struct {
	Error string `json:"error"`
	At    string `json:"at"`
}

func nodeRuntimeErrorPath(major string) string {
	return filepath.Join(nodeRuntimeRoot, ".errors", major+".json")
}

func recordNodeRuntimeError(major string, err error) {
	if mkErr := os.MkdirAll(filepath.Dir(nodeRuntimeErrorPath(major)), 0o700); mkErr != nil {
		return
	}
	b, _ := json.Marshal(nodeRuntimeFailure{Error: err.Error(), At: time.Now().UTC().Format(time.RFC3339)})
	_ = os.WriteFile(nodeRuntimeErrorPath(major), b, 0o600)
}

func readNodeRuntimeError(major string) nodeRuntimeFailure {
	var f nodeRuntimeFailure
	if b, err := os.ReadFile(nodeRuntimeErrorPath(major)); err == nil {
		_ = json.Unmarshal(b, &f)
	}
	return f
}

type nodeRuntimeResult struct {
	Major    string `json:"major"`
	Version  string `json:"version"`
	Previous string `json:"previous,omitempty"`
	Changed  bool   `json:"changed"`
	// Restarted are the app units an update restarted (try-restart: a
	// stopped app stays stopped).
	Restarted []string `json:"restarted,omitempty"`
}

func nodeRuntimeBad(msg string) error {
	return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: msg}
}

// validateNodeRuntimeRequest checks a major, and a version if one is given.
func validateNodeRuntimeRequest(major, version string) error {
	if !nodeRuntimeAllowed(major) {
		return nodeRuntimeBad(fmt.Sprintf("Node.js %q can't be installed; the majors are %s (22 is the system's)", major, strings.Join(nodeRuntimeMajors, ", ")))
	}
	if version != "" && (!nodeVersionRe.MatchString(version) || !strings.HasPrefix(version, major+".")) {
		return nodeRuntimeBad(fmt.Sprintf("version %q is not a Node.js %s release (like %s.1.0)", version, major, major))
	}
	return nil
}

// installNodeRuntime installs the latest release of major, or the given
// version. It never downgrades and never crosses a major: a release equal
// to the installed one changes nothing, an older one is refused. On any
// failure nothing changes: the download and the half-made tree are removed
// and current still points where it did.
func installNodeRuntime(ctx context.Context, major, version string) (nodeRuntimeResult, error) {
	if err := validateNodeRuntimeRequest(major, version); err != nil {
		return nodeRuntimeResult{Major: major}, err
	}
	unlock, err := lockNodeRuntime()
	if err != nil {
		return nodeRuntimeResult{Major: major}, err
	}
	defer unlock()
	return installNodeRuntimeLocked(ctx, major, version)
}

// clearNodeRuntimeLeftovers removes what a run cut short (the agent restarted
// mid-download, say) left behind: its download, half-made tree and link.
// Only a lock holder writes these, so under the lock they are stale.
func clearNodeRuntimeLeftovers(major string) {
	_ = os.RemoveAll(filepath.Join(nodeRuntimeRoot, ".staging"))
	for _, pat := range []string{".tmp-*", ".current.*"} {
		stale, _ := filepath.Glob(filepath.Join(nodeRuntimeRoot, major, pat))
		for _, s := range stale {
			_ = os.RemoveAll(s)
		}
	}
}

// installNodeRuntimeLocked is installNodeRuntime for a caller that holds the
// lock.
func installNodeRuntimeLocked(ctx context.Context, major, version string) (res nodeRuntimeResult, err error) {
	res.Major = major
	clearNodeRuntimeLeftovers(major)
	defer func() {
		if err != nil {
			recordNodeRuntimeError(major, err)
		} else {
			_ = os.Remove(nodeRuntimeErrorPath(major))
		}
	}()

	cur := nodeRuntimeCurrent(major)
	res.Version, res.Previous = cur, cur
	if version != "" && cur != "" {
		switch c := compareNodeVersions(version, cur); {
		case c == 0:
			return res, nil
		case c < 0:
			return res, nodeRuntimeBad(fmt.Sprintf("Node.js %s is installed; an install never goes back to %s", cur, version))
		}
	}
	arch, err := nodeRuntimeArch()
	if err != nil {
		return res, err
	}
	dir := "latest-v" + major + ".x/"
	if version != "" {
		dir = "v" + version + "/"
	}
	shasums, err := fetchNodeDistSmall(ctx, dir+"SHASUMS256.txt")
	if err != nil {
		return res, err
	}
	sig, err := fetchNodeDistSmall(ctx, dir+"SHASUMS256.txt.sig")
	if err != nil {
		return res, err
	}
	ring, pins, err := nodeReleaseTrust()
	if err != nil {
		return res, err
	}
	if err := verifyNodeShasums(ctx, shasums, sig, ring, pins); err != nil {
		return res, err
	}
	rel, err := pickNodeRelease(shasums, major, arch, version)
	if err != nil {
		return res, err
	}
	if cur != "" {
		switch c := compareNodeVersions(rel.Version, cur); {
		case c == 0:
			return res, nil
		case c < 0:
			return res, fmt.Errorf("the latest Node.js %s release (%s) is older than the installed %s; nothing changed", major, rel.Version, cur)
		}
	}

	// Download beside the tree, on the same filesystem.
	staging := filepath.Join(nodeRuntimeRoot, ".staging")
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return res, err
	}
	tarball := filepath.Join(staging, randomSuffix(rel.File))
	defer os.Remove(tarball)
	if err := fetchNodeTarball(ctx, dir+rel.File, tarball, rel.SHA256); err != nil {
		return res, err
	}

	majorDir := filepath.Join(nodeRuntimeRoot, major)
	if err := os.MkdirAll(majorDir, 0o755); err != nil {
		return res, err
	}
	tmp := filepath.Join(majorDir, ".tmp-"+rel.Version)
	_ = os.RemoveAll(tmp)
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return res, err
	}
	defer os.RemoveAll(tmp) // a no-op once it has been renamed
	if err := extractNodeRuntime(tarball, tmp, strings.TrimSuffix(rel.File, ".tar.gz")); err != nil {
		return res, fmt.Errorf("unpack %s: %w", rel.File, err)
	}
	if fi, err := os.Lstat(filepath.Join(tmp, "bin", "node")); err != nil || !fi.Mode().IsRegular() {
		return res, fmt.Errorf("%s has no bin/node", rel.File)
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return res, err
	}
	final := filepath.Join(majorDir, rel.Version)
	_ = os.RemoveAll(final) // left by a run that stopped before the flip
	if err := os.Rename(tmp, final); err != nil {
		return res, err
	}
	link := filepath.Join(majorDir, randomSuffix(".current"))
	if err := os.Symlink(rel.Version, link); err != nil {
		return res, err
	}
	if err := os.Rename(link, filepath.Join(majorDir, "current")); err != nil {
		_ = os.Remove(link)
		return res, err
	}
	// Keep the new release and the one before it; drop older ones.
	for _, v := range nodeRuntimeVersions(major) {
		if v != rel.Version && v != cur {
			_ = os.RemoveAll(filepath.Join(majorDir, v))
		}
	}
	res.Version, res.Changed = rel.Version, true
	return res, nil
}

func randomSuffix(name string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return name + "." + hex.EncodeToString(b)
}

// installedNodeRuntimes are the allowlisted majors that have a current
// release.
func installedNodeRuntimes() []string {
	var out []string
	for _, m := range nodeRuntimeMajors {
		if nodeRuntimeCurrent(m) != "" {
			out = append(out, m)
		}
	}
	return out
}

// nodeRuntimeUnitsUsing are the app units that run a major's Node.js.
func nodeRuntimeUnitsUsing(major string) ([]string, error) {
	entries, err := os.ReadDir(nodeRuntimeUnitDir)
	if err != nil {
		return nil, err
	}
	needle := filepath.Join(nodeRuntimeRoot, major) + "/"
	var units []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "jabali-app-") || !strings.HasSuffix(name, ".service") || !e.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(nodeRuntimeUnitDir, name))
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(b), needle) {
			units = append(units, name)
		}
	}
	return units, nil
}

// updateNodeRuntimes installs the newest patch of every installed major and
// restarts the apps on a major that changed. With no major installed it does
// nothing and makes no network call.
func updateNodeRuntimes(ctx context.Context) ([]nodeRuntimeResult, error) {
	if len(installedNodeRuntimes()) == 0 {
		return nil, nil
	}
	// One lock for the whole run: a busy refusal comes back as it is, not
	// as one failure per major.
	unlock, err := lockNodeRuntime()
	if err != nil {
		return nil, err
	}
	defer unlock()
	var results []nodeRuntimeResult
	var errs []error
	for _, major := range installedNodeRuntimes() {
		res, err := installNodeRuntimeLocked(ctx, major, "")
		if err != nil {
			errs = append(errs, fmt.Errorf("Node.js %s: %w", major, err))
			continue
		}
		if res.Changed {
			units, err := nodeRuntimeUnitsUsing(major)
			if err != nil {
				errs = append(errs, fmt.Errorf("Node.js %s: list its apps: %w", major, err))
			}
			if len(units) > 0 {
				// try-restart: an app that is stopped (by its owner, or by
				// a suspension) stays stopped.
				args := append([]string{"try-restart"}, units...)
				if out, err := execCommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil {
					errs = append(errs, fmt.Errorf("Node.js %s: restart its apps: %v: %s", major, err, strings.TrimSpace(string(out))))
				}
				res.Restarted = units
			}
		}
		results = append(results, res)
	}
	return results, errors.Join(errs...)
}

// removeNodeRuntime removes a major; never 22, never while an app uses it.
func removeNodeRuntime(major string) error {
	if !nodeRuntimeAllowed(major) {
		return nodeRuntimeBad(fmt.Sprintf("Node.js %q can't be removed", major))
	}
	unlock, err := lockNodeRuntime()
	if err != nil {
		return err
	}
	defer unlock()
	units, err := nodeRuntimeUnitsUsing(major)
	if err != nil {
		return err
	}
	if len(units) > 0 {
		return &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: fmt.Sprintf("Node.js %s is used by %d app(s) (%s); move them to another version first", major, len(units), strings.Join(units, ", "))}
	}
	if err := os.RemoveAll(filepath.Join(nodeRuntimeRoot, major)); err != nil {
		return err
	}
	_ = os.Remove(nodeRuntimeErrorPath(major))
	return nil
}

type nodeRuntimeEntry struct {
	Major       string   `json:"major"`
	System      bool     `json:"system,omitempty"`
	Installed   bool     `json:"installed"`
	Version     string   `json:"version,omitempty"`
	Versions    []string `json:"versions,omitempty"`
	LastError   string   `json:"last_error,omitempty"`
	LastErrorAt string   `json:"last_error_at,omitempty"`
}

type nodeRuntimeListResponse struct {
	Arch   string             `json:"arch,omitempty"`
	Majors []nodeRuntimeEntry `json:"majors"`
	// OpState and OpResult are the admin-started install or update's unit:
	// active while it runs, failed once one failed.
	OpState  string `json:"op_state,omitempty"`
	OpResult string `json:"op_result,omitempty"`
}

func listNodeRuntimes(ctx context.Context) nodeRuntimeListResponse {
	var resp nodeRuntimeListResponse
	resp.Arch, _ = nodeRuntimeArch()
	sys := nodeRuntimeEntry{Major: nodeAppVersion, System: true, Installed: fileExists(nodeBin)}
	if sys.Installed {
		if out, err := execCommandContext(ctx, nodeBin, "--version").Output(); err == nil {
			sys.Version = strings.TrimPrefix(strings.TrimSpace(string(out)), "v")
		}
	}
	resp.Majors = append(resp.Majors, sys)
	for _, m := range nodeRuntimeMajors {
		e := nodeRuntimeEntry{Major: m, Version: nodeRuntimeCurrent(m), Versions: nodeRuntimeVersions(m)}
		e.Installed = e.Version != ""
		f := readNodeRuntimeError(m)
		e.LastError, e.LastErrorAt = f.Error, f.At
		resp.Majors = append(resp.Majors, e)
	}
	if out, err := execCommandContext(ctx, "systemctl", "show", "--property=ActiveState,Result", "--value", nodeRuntimeOpUnit).Output(); err == nil {
		lines := strings.Fields(string(out))
		if len(lines) == 2 {
			resp.OpState, resp.OpResult = lines[0], lines[1]
		}
	}
	// The daily update runs in its own unit: show it as running too.
	if !nodeUnitRunning(resp.OpState) {
		if st := nodeUnitState(ctx, nodeRuntimeTimerUnit); nodeUnitRunning(st) {
			resp.OpState, resp.OpResult = st, ""
		}
	}
	return resp
}

type nodeRuntimeParams struct {
	Major   string `json:"major"`
	Version string `json:"version,omitempty"`
	Action  string `json:"action,omitempty"`
}

func decodeNodeRuntimeParams(raw json.RawMessage) (nodeRuntimeParams, error) {
	var p nodeRuntimeParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return p, nodeRuntimeBad(fmt.Sprintf("parse params: %v", err))
		}
	}
	return p, nil
}

func nodeRuntimeListHandler(ctx context.Context, _ json.RawMessage) (any, error) {
	return listNodeRuntimes(ctx), nil
}

func nodeRuntimeInstallHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeNodeRuntimeParams(raw)
	if err != nil {
		return nil, err
	}
	return installNodeRuntime(ctx, p.Major, p.Version)
}

func nodeRuntimeUpdateHandler(ctx context.Context, _ json.RawMessage) (any, error) {
	results, err := updateNodeRuntimes(ctx)
	if ae, ok := err.(*agentwire.AgentError); ok { // the lock is busy
		return nil, ae
	}
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	return map[string]any{"results": results}, nil
}

func nodeRuntimeRemoveHandler(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeNodeRuntimeParams(raw)
	if err != nil {
		return nil, err
	}
	if err := removeNodeRuntime(p.Major); err != nil {
		return nil, err
	}
	return map[string]any{"removed": p.Major}, nil
}

// nodeRuntimeStartOpHandler starts an install or update in its own unit and
// returns at once: a download can outlast the panel's request timeout. The
// admin's list shows the unit's state and the last error.
func nodeRuntimeStartOpHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decodeNodeRuntimeParams(raw)
	if err != nil {
		return nil, err
	}
	args := []string{"node", "version"}
	switch p.Action {
	case "install":
		if err := validateNodeRuntimeRequest(p.Major, ""); err != nil {
			return nil, err
		}
		args = append(args, "install", p.Major)
	case "update":
		args = append(args, "update")
	default:
		return nil, nodeRuntimeBad("action must be install or update")
	}
	for _, u := range []string{nodeRuntimeOpUnit, nodeRuntimeTimerUnit} {
		if nodeUnitRunning(nodeUnitState(ctx, u)) {
			return nil, nodeRuntimeBusyErr()
		}
	}
	_ = execCommandContext(ctx, "systemctl", "reset-failed", nodeRuntimeOpUnit).Run()
	full := append([]string{"--unit=" + nodeRuntimeOpUnit, "--no-block", "--description=Jabali Node.js " + p.Action, jabaliCLI}, args...)
	if out, err := execCommandContext(ctx, "systemd-run", full...).CombinedOutput(); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("systemd-run: %v: %s", err, strings.TrimSpace(string(out)))}
	}
	return map[string]any{"unit": nodeRuntimeOpUnit}, nil
}

func init() {
	Default.Register("node.runtime.list", nodeRuntimeListHandler)
	Default.Register("node.runtime.install", nodeRuntimeInstallHandler)
	Default.Register("node.runtime.update", nodeRuntimeUpdateHandler)
	Default.Register("node.runtime.remove", nodeRuntimeRemoveHandler)
	Default.Register("node.runtime.start_op", nodeRuntimeStartOpHandler)
}
