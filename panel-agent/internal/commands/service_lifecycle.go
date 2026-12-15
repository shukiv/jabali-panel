// service_lifecycle.go — agent handlers for service.{stop, start, enable,
// disable}. The restart handler lives next door in service_restart.go for
// historical reasons; the four lifecycle verbs here share the same
// allow-list + character-validation + masked-check pattern.
//
// Security posture matches service.restart: the allow-list published by
// service.list is authoritative. A compromised panel token cannot turn
// any of these endpoints into arbitrary systemctl access. The
// panel-self-destruct guard (reject stop/disable for jabali-panel and
// jabali-agent) lives at the API layer — that's a product-UX concern,
// not a security boundary, and the agent stays obedient to whatever the
// allow-list says it can touch.

package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// serviceActionParams is the shared input shape for stop/start/enable/disable.
type serviceActionParams struct {
	Name string `json:"name"`
}

// serviceActionResponse reports the post-action state so the UI can
// re-render immediately without a second round-trip.
type serviceActionResponse struct {
	Name      string `json:"name"`
	Active    string `json:"active"`
	LoadState string `json:"load_state"`
	Enabled   string `json:"enabled"`
}

// validateServiceAction parses params, runs the allow-list + character-
// validation + masked + not-found checks, and returns the validated name
// on success. Shared by all four lifecycle handlers.
//
// `rejectMasked` controls whether a masked unit is a valid target:
//   - stop/start/restart: true (systemctl verb fails on masked)
//   - enable: true (masked units can't be enabled without unmasking)
//   - disable: true (disabling a masked unit is a no-op + warning)
//
// All four happen to reject masked, so the flag is currently redundant —
// keeping the parameter makes future "unmask" or diagnostic endpoints
// explicit about their choice.
func validateServiceAction(ctx context.Context, params json.RawMessage, rejectMasked bool) (string, *agentwire.AgentError) {
	if len(params) == 0 {
		return "", &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "params required",
		}
	}
	var p serviceActionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return "", &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: fmt.Sprintf("parse params: %v", err),
		}
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return "", &agentwire.AgentError{
			Code:    agentwire.CodeInvalidArgument,
			Message: "name required",
		}
	}
	if !isAllowedService(name) {
		return "", &agentwire.AgentError{
			Code:    agentwire.CodePermissionDenied,
			Message: fmt.Sprintf("service %q not in allow-list", name),
		}
	}
	for _, c := range name {
		if !isServiceNameChar(c) {
			return "", &agentwire.AgentError{
				Code:    agentwire.CodeInvalidArgument,
				Message: "invalid service name",
			}
		}
	}

	unit := fmt.Sprintf("%s.service", name)
	loadState, _ := systemctlRunner(ctx, "show", "-p", "LoadState", "--value", unit)
	loadState = strings.TrimSpace(loadState)

	if loadState == "not-found" {
		return "", &agentwire.AgentError{
			Code:    agentwire.CodeNotFound,
			Message: fmt.Sprintf("%s is not installed", name),
		}
	}
	if rejectMasked && loadState == "masked" {
		return "", &agentwire.AgentError{
			Code:    agentwire.CodeFailedPrecondition,
			Message: fmt.Sprintf("%s is masked; unmask via systemctl before acting on it", name),
		}
	}

	return name, nil
}

// companionUnits maps an allow-listed service to sibling systemd units that
// must move with it. A socket-activated service silently restarts on the next
// connection to its .socket unless the socket is stopped/disabled too —
// disabling Docker from the panel stopped docker.service but left docker.socket
// active, which re-triggered dockerd on the next API call, so the panel showed
// it "off" while it kept running (GH #370). Companions are full unit names
// (with suffix); the keyed service is already allow-listed, so a companion
// needs no separate allow-list entry.
//
// pdns is deliberately NOT listed: its companion pdns-recursor owns
// 127.0.0.1:53 and /etc/resolv.conf (the host's own resolver), so stopping it
// alongside the authoritative pdns server would break host DNS resolution.
// Recursor stays up by design — same rule as moduleDisableUnits (NEVER stop
// pdns-recursor from a UI toggle).
var companionUnits = map[string][]string{
	"docker": {"docker.socket"},
}

// runServiceAction applies the systemctl verb to the service and any companion
// units that exist on the host, in a single transaction, and returns the
// post-state. The verb must be a literal string the caller controls — not user
// input.
func runServiceAction(ctx context.Context, verb, name string) (any, error) {
	units := []string{fmt.Sprintf("%s.service", name)}
	// Move socket/companion units with the primary service so a stopped
	// socket-activated service can't silently re-trigger (GH #370). Skip
	// companions that aren't installed on this host. LoadState is probed via
	// systemctlRunner (the file's mockable seam), not exec, so this stays
	// consistent with the rest of the lifecycle handlers.
	for _, c := range companionUnits[name] {
		if ls, _ := systemctlRunner(ctx, "show", "-p", "LoadState", "--value", c); strings.TrimSpace(ls) == "loaded" {
			units = append(units, c)
		}
	}
	actionUnits := make([]string, 0, len(units))
	if verb == "enable" || verb == "disable" {
		for _, unit := range units {
			state, _ := systemctlRunner(ctx, "is-enabled", unit)
			state = strings.TrimSpace(state)
			if verb == "enable" && state == "enabled" {
				continue
			}
			if verb == "disable" && (state == "disabled" || state == "not-found") {
				continue
			}
			actionUnits = append(actionUnits, unit)
		}
	} else {
		actionUnits = units
	}
	if len(actionUnits) > 0 {
		args := append([]string{verb}, actionUnits...)
		if out, err := systemctlRunner(ctx, args...); err != nil {
			return nil, &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("systemctl %s %s failed: %s", verb, strings.Join(actionUnits, " "), strings.TrimSpace(out)),
			}
		}
	}
	// A unit that crashed stays "failed" after disable and keeps alerting
	// (GH #2749). Best effort, before the probe so the reply isn't a stale
	// "failed".
	if verb == "disable" {
		if out, err := systemctlRunner(ctx, append([]string{"reset-failed"}, units...)...); err != nil {
			slog.Warn("service.disable: reset-failed failed",
				"units", strings.Join(units, " "), "err", err, "output", strings.TrimSpace(out))
		}
	}
	post := probeService(ctx, name)
	return serviceActionResponse{
		Name:      post.Name,
		Active:    post.Active,
		LoadState: post.LoadState,
		Enabled:   post.Enabled,
	}, nil
}

func serviceStopHandler(ctx context.Context, params json.RawMessage) (any, error) {
	name, ae := validateServiceAction(ctx, params, true)
	if ae != nil {
		return nil, ae
	}
	return runServiceAction(ctx, "stop", name)
}

func serviceStartHandler(ctx context.Context, params json.RawMessage) (any, error) {
	name, ae := validateServiceAction(ctx, params, true)
	if ae != nil {
		return nil, ae
	}
	return runServiceAction(ctx, "start", name)
}

func serviceEnableHandler(ctx context.Context, params json.RawMessage) (any, error) {
	name, ae := validateServiceAction(ctx, params, true)
	if ae != nil {
		return nil, ae
	}
	return runServiceAction(ctx, "enable", name)
}

func serviceDisableHandler(ctx context.Context, params json.RawMessage) (any, error) {
	name, ae := validateServiceAction(ctx, params, true)
	if ae != nil {
		return nil, ae
	}
	return runServiceAction(ctx, "disable", name)
}

func init() {
	Default.Register("service.stop", serviceStopHandler)
	Default.Register("service.start", serviceStartHandler)
	Default.Register("service.enable", serviceEnableHandler)
	Default.Register("service.disable", serviceDisableHandler)
}
