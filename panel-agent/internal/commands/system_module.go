package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// system.module.{install,status}
//
// M353 module install-on-enable. Enabling an optional module in Server
// Settings → Modules must INSTALL its packages if they're missing (and start
// the services), not just flip the DB flag. On a --minimal install the flags
// can read On while nothing is installed (the reported "DNS On / pdns
// inactive" bug). panel-api dispatches system.module.install both on a
// false→true toggle and on a convergence pass over enabled-but-missing
// modules; this handler shells to the release-bundled install.sh in its
// targeted `--install-module <key>` mode (install.sh owns the per-module
// install/idempotency + service convergence).
//
// Installs are serialized behind aptMu (shared with php-ext) so a toggle and
// the convergence pass never run apt concurrently and collide on the dpkg
// global lock (the M29 apt-lock scar).

// serverInstallerMarker is where install.sh's main() (a full install, or a
// re-run of it) keeps "<pid> <starttime>" of its shell while it runs. A var so
// tests can point it at a temp file.
var serverInstallerMarker = "/run/jabali-installer.pid"

// serverInstallerRunning reports a full install still running. The panel
// first boots in the middle of one, and its module repair would otherwise
// install mail beside install.sh's own Stalwart steps: the two applies left
// two SQL directories in Stalwart. The marker counts only while its PID is a
// process that started at the recorded tick, so a marker a crashed install
// left behind never matches a reused PID.
func serverInstallerRunning() bool {
	raw, err := os.ReadFile(serverInstallerMarker)
	if err != nil {
		return false
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 2 {
		return false
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return false
	}
	if _, err := strconv.ParseUint(fields[1], 10, 64); err != nil {
		return false
	}
	start, ok := readProcStartTime(pid)
	return ok && start == fields[1]
}

// readProcStartTime returns the start time (field 22 of /proc/<pid>/stat, in
// clock ticks since boot). The fields are counted from the last ")", since
// the command name before it may hold spaces and parentheses.
func readProcStartTime(pid int) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(procDir, strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", false
	}
	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return "", false
	}
	fields := strings.Fields(string(raw)[end+1:])
	if len(fields) < 20 {
		return "", false
	}
	return fields[19], true
}

// moduleInstallKeys is the allowlist of module keys the agent will pass to
// install.sh. Never interpolate an arbitrary string into the shell — validate
// against this set first. install.sh independently rejects keys it doesn't yet
// support at runtime (mail/security _die until their env reconstruction lands).
var moduleInstallKeys = map[string]bool{
	"dns":      true,
	"mail":     true,
	"security": true,
	"quota":    true,
	"ftp":      true, // GH #1053: vsftpd, opt-in via server_settings.ftp_enabled
}

// moduleProbe describes how to detect a module's install + active state.
type moduleProbe struct {
	bins    []string // LookPath: any present → installed
	binGlob []string // filepath.Glob: any match → installed
	service string   // systemctl is-active → active ("" → active mirrors installed)
}

// moduleDisableUnits lists the systemd units to stop+disable when a module is
// turned OFF. It stops the daemon that IS the feature — never baseline plumbing
// or network-exposure guardrails:
//   - dns keeps pdns-recursor (it owns 127.0.0.1:53 + /etc/resolv.conf — stopping
//     it would kill the host's own DNS resolution). Only the authoritative
//     pdns server stops.
//   - security keeps ufw (dropping the firewall on a toggle is fail-open),
//     AppArmor and AIDE (unloading live MAC confinement / integrity monitoring
//     from a UI switch is a posture regression with no availability benefit).
//
// Disable never purges packages or data (mailbox rows, zones, DBs are kept);
// a successful install enables again the ones it left running (enableModuleUnits).
var moduleDisableUnits = map[string][]string{
	"mail":     {"jabali-stalwart", "jabali-webmail", "jabali-mailhook"},
	"security": {"crowdsec", "crowdsec-firewall-bouncer"},
	"dns":      {"pdns"}, // NEVER pdns-recursor
	"quota":    {},       // filesystem feature — no service to stop
	"ftp":      {"vsftpd"},
}

// maskOnDisable units are masked as well as disabled when their module is
// turned off. install.sh and the agent reload or restart crowdsec in many
// places (every update, every WAF config change), so only a mask keeps
// Security off (GH #2640); install_module_security unmasks it. The firewall
// bouncer can't be masked (its unit file is in /etc/systemd/system) and needs
// crowdsec's API, so its restarts check crowdsec's mask.
var maskOnDisable = map[string]bool{"crowdsec": true}

var moduleProbes = map[string]moduleProbe{
	"dns":      {bins: []string{"pdns_server"}, binGlob: []string{"/usr/sbin/pdns_server"}, service: "pdns"},
	"mail":     {bins: []string{"stalwart"}, binGlob: []string{"/usr/local/bin/stalwart"}, service: "jabali-stalwart"}, // symlink + LookPath; filepath.Glob has no **
	"security": {bins: []string{"cscli", "crowdsec"}, service: "crowdsec"},
	"quota":    {bins: []string{"quota"}, binGlob: []string{"/usr/sbin/quota"}, service: ""}, // tooling, no service
	"ftp":      {bins: []string{"vsftpd"}, binGlob: []string{"/usr/sbin/vsftpd"}, service: "vsftpd"},
}

type moduleStatusRequest struct {
	Key string `json:"key"`
}

type moduleStatusResponse struct {
	Key       string `json:"key"`
	Installed bool   `json:"installed"`
	Active    bool   `json:"active"`
	// GH #2056: an install queued or running, and the last failed install's
	// reason, time and install log while the module is not up (see
	// system_module_record.go).
	Installing  bool   `json:"installing"`
	LastError   string `json:"last_error,omitempty"`
	LastErrorAt string `json:"last_error_at,omitempty"`
	InstallLog  string `json:"install_log,omitempty"`
}

func probeModule(ctx context.Context, key string) moduleStatusResponse {
	resp := moduleStatusResponse{Key: key}
	p := moduleProbes[key]
	for _, b := range p.bins {
		if _, err := exec.LookPath(b); err == nil {
			resp.Installed = true
			break
		}
	}
	if !resp.Installed {
		for _, g := range p.binGlob {
			if m, _ := filepath.Glob(g); len(m) > 0 {
				resp.Installed = true
				break
			}
		}
	}
	if p.service == "" {
		// Tooling module (quota): "active" has no service — mirror installed.
		resp.Active = resp.Installed
		return resp
	}
	if out, err := execCommandContext(ctx, "systemctl", "is-active", p.service).Output(); err == nil {
		resp.Active = strings.TrimSpace(string(out)) == "active"
	}
	return resp
}

func systemModuleStatusHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var req moduleStatusRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "bad payload: " + err.Error()}
		}
	}
	if !moduleInstallKeys[req.Key] {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("unknown module key %q (want: dns|mail|security|quota)", req.Key),
		}
	}
	resp := probeModule(ctx, req.Key)
	resp.Installing = moduleInstalling(ctx, req.Key)
	mergeModuleInstallRecord(&resp, readModuleInstallRecord(req.Key))
	return resp, nil
}

// systemModuleInstallHandler shells to install.sh --install-module <key>. The
// install runs inside a transient systemd unit (systemd-run --pipe) so apt +
// dpkg + postinst escape the jabali-agent.service mount namespace (PrivateTmp +
// ProtectKernel* would otherwise break apt) — identical to db.postgres.install.
// Idempotent: install.sh no-ops on an already-installed host. Full output is
// logged via CombinedOutput on error; the caller gets a status probe on success.
func systemModuleInstallHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var req moduleStatusRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "bad payload: " + err.Error()}
	}
	if !moduleInstallKeys[req.Key] {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("unknown module key %q (want: dns|mail|security|quota)", req.Key),
		}
	}
	// Before the record and the in-flight count: the running installer does
	// this install, so nothing failed and nothing is installing here.
	if serverInstallerRunning() {
		return nil, &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: agentwire.MsgServerInstallerRunning}
	}
	if _, err := os.Stat(moduleInstallScript); err != nil {
		msg := fmt.Sprintf("install.sh missing at %s", moduleInstallScript)
		recordModuleInstallFailure(req.Key, msg)
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: msg}
	}

	// GH #2056: status reports the install as running from here on, including
	// while it waits on aptMu behind another module's install.
	moduleInstallBegin(req.Key)
	defer moduleInstallEnd(req.Key)

	// Serialize installs across the agent so a toggle-triggered install and the
	// convergence pass don't run apt concurrently (dpkg global lock).
	aptMu.Lock()
	defer aptMu.Unlock()

	// A per-key transient unit name keeps concurrent (post-lock, sequential)
	// installs of different modules from colliding on the unit name.
	// JABALI_MODULE_INSTALL_BY_PANEL: the panel owns the module flag, so
	// install.sh leaves it alone; an operator's `install.sh --install-module`
	// turns the module on.
	unit := "jabali-module-install-" + req.Key
	cmd := execCommandContext(ctx, "systemd-run",
		"--pipe", "--wait", "--quiet", "--collect",
		"--unit="+unit,
		"--service-type=oneshot",
		"--setenv=JABALI_MODULE_INSTALL_BY_PANEL=1",
		"--", "bash", moduleInstallScript, "--install-module", req.Key)
	out, err := cmd.CombinedOutput()
	if err != nil {
		recordModuleInstallFailure(req.Key, string(out))
		return nil, &agentwire.AgentError{
			Code: agentwire.CodeInternal,
			Message: fmt.Sprintf("install.sh --install-module %s failed: %v: %s",
				req.Key, err, strings.TrimSpace(string(out))),
		}
	}
	writeModuleInstallRecord(req.Key, moduleInstallRecord{OK: true, FinishedAt: time.Now().UTC().Format(time.RFC3339)})
	enableModuleUnits(ctx, req.Key)
	return probeModule(ctx, req.Key), nil
}

// enableModuleUnits enables for boot the module units the install left
// running. install.sh restarts some of these units but never re-enables one
// that is already installed, so Security off then on left crowdsec running but
// disabled, and off again after a reboot (GH #2640). It starts nothing: a unit
// the install left stopped stays stopped (jabali-webmail while webmail is off
// server-wide). Best-effort per unit, as disable is.
func enableModuleUnits(ctx context.Context, key string) {
	for _, unit := range moduleDisableUnits[key] {
		if execCommandContext(ctx, "systemctl", "is-active", "--quiet", unit).Run() != nil {
			continue
		}
		if out, err := execCommandContext(ctx, "systemctl", "enable", unit).CombinedOutput(); err != nil {
			slog.Warn("system.module.install: unit enable failed",
				"module", key, "unit", unit, "err", err, "output", strings.TrimSpace(string(out)))
		}
	}
}

// systemModuleDisableHandler stops + disables a module's services when the
// operator turns the module OFF (data preserved — never purged). Best-effort per
// unit: a missing/absent unit is not an error (the module may be partially
// installed). Idempotent — disabling an already-stopped unit is a no-op. Does NOT
// touch baseline plumbing (pdns-recursor) or security guardrails (ufw/apparmor/
// aide) — see moduleDisableUnits.
func systemModuleDisableHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var req moduleStatusRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "bad payload: " + err.Error()}
	}
	if !moduleInstallKeys[req.Key] {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("unknown module key %q (want: dns|mail|security|quota)", req.Key),
		}
	}
	for _, unit := range moduleDisableUnits[req.Key] {
		// Skip units that don't exist on this host (partial install). `systemctl
		// disable --now` on a missing unit errors; a LoadState probe avoids noise.
		if !unitExists(ctx, unit) {
			continue
		}
		if out, err := execCommandContext(ctx, "systemctl", "disable", "--now", unit).CombinedOutput(); err != nil {
			// Fail-soft: log-worthy but don't abort the rest. Return a generic
			// error only if EVERY unit failed would be over-engineering — a
			// single stubborn unit shouldn't strand the others already stopped.
			slog.Warn("system.module.disable: unit stop failed",
				"module", req.Key, "unit", unit, "err", err, "output", strings.TrimSpace(string(out)))
		}
		if maskOnDisable[unit] {
			if out, err := execCommandContext(ctx, "systemctl", "mask", unit).CombinedOutput(); err != nil {
				slog.Warn("system.module.disable: unit mask failed",
					"module", req.Key, "unit", unit, "err", err, "output", strings.TrimSpace(string(out)))
			}
		}
		// A unit that crashed stays "failed" after disable, and a failed unit
		// keeps alerting for a module that is off (GH #2749).
		if out, err := execCommandContext(ctx, "systemctl", "reset-failed", unit).CombinedOutput(); err != nil {
			slog.Warn("system.module.disable: unit reset-failed failed",
				"module", req.Key, "unit", unit, "err", err, "output", strings.TrimSpace(string(out)))
		}
	}
	return probeModule(ctx, req.Key), nil
}

// unitExists reports whether systemd knows the unit (LoadState != not-found).
func unitExists(ctx context.Context, unit string) bool {
	out, err := execCommandContext(ctx, "systemctl", "show", "-p", "LoadState", "--value", unit).Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "loaded"
}

func init() {
	Default.Register("system.module.status", systemModuleStatusHandler)
	Default.Register("system.module.install", systemModuleInstallHandler)
	Default.Register("system.module.disable", systemModuleDisableHandler)
}
