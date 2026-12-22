package reconciler

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/egressops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// egressModePath is the mode file the seed step reads (a var so tests can
// point it elsewhere).
var egressModePath = egressops.DefaultModePath

// userEgressLastSeen tracks the last counter value the reconciler read
// for each user. Used to compute per-tick deltas after a `nft list
// counters` (without reset). Process-local — survives across ticks but
// not across panel-api restart. The first read of a user (after a
// restart, or for a new user) only records the baseline and reports 0:
// the counter then holds everything since the table was loaded, which
// is not one tick's worth and would trip the M14 burst source.
var (
	userEgressMu       sync.Mutex
	userEgressLastSeen = map[string]uint64{}
)

// reconcileUserEgress is the M34 per-tick pass. Reads every policy +
// dispatches user.egress.apply with the snapshot, then reads counters
// (without reset — RESET would race with a runaway-loop user dropping
// 1000s/sec) and persists per-tick delta as drop_count_24h. The column
// name is historical; the value is "drops since last tick" which is
// what the burst-source signal cares about.
func (r *Reconciler) reconcileUserEgress(ctx context.Context) ([]string, map[string]bool) {
	return r.reconcileUserEgressWith(ctx, r.loadContainTombstones(ctx))
}

// reconcileUserEgressWith is reconcileUserEgress with the pass's tombstones: a
// deleted contained account whose Linux account is not gone yet is sent as
// contained. With the tombstone list unreadable nothing is sent this pass.
func (r *Reconciler) reconcileUserEgressWith(ctx context.Context, tombs containTombstones) ([]string, map[string]bool) {
	if r.userEgressPolicies == nil {
		return nil, nil
	}
	r.seedUserEgressPolicies(ctx)
	policies, err := r.userEgressPolicies.ListAllForReconcile(ctx)
	if err != nil {
		r.log.Warn("user-egress reconcile: list policies", "error", err)
		return []string{"egress_not_applied: " + err.Error()}, nil
	}
	defaults := r.readUserEgressDefaults(ctx)
	var warnings []string
	var containedIDs map[string]bool
	if tombs.err != nil {
		// List rule: an apply built without the tombstones would lift their
		// containment, so none is sent until the list can be read.
		r.log.Warn("user-egress reconcile: apply skipped — tombstones unreadable", "error", tombs.err)
	} else {
		all := append(append([]repository.PolicyForReconcile(nil), policies...), tombs.egressPolicies(policies)...)
		if len(all) == 0 {
			warnings = r.applyUserEgress(ctx, nil, defaults, &containedIDs)
		} else {
			warnings = r.applyUserEgress(ctx, all, defaults, &containedIDs)
		}
	}
	// Build username→user_id map once from the same policies the apply
	// pass already fetched. Avoids N FindByUsername round-trips per tick.
	usernameToID := make(map[string]string, len(policies))
	for _, p := range policies {
		usernameToID[p.Username] = p.UserID
	}
	r.readUserEgressCounters(ctx, usernameToID)
	return warnings, containedIDs
}

// seedUserEgressPolicies gives every hosting user without a policy row one,
// in the state the host's mode file names (learning on a host that predated
// M34, enforced otherwise), before the same tick lists the policies. A user
// without a row is not in the egress payload at all, so this is what puts
// every tenant behind the firewall; rows used to appear only when someone
// opened the user's Egress page. A failure is logged and the tick goes on
// with the rows that exist.
func (r *Reconciler) seedUserEgressPolicies(ctx context.Context) {
	state, modeOK := egressops.SeedState(egressModePath)
	n, err := r.userEgressPolicies.SeedMissing(ctx, state, time.Now())
	if err != nil {
		r.log.Warn("user-egress: seeding policies for users without one", "error", err)
		return
	}
	if n > 0 {
		attrs := []any{"count", n, "state", state}
		if !modeOK {
			attrs = append(attrs, "detail", "mode file "+egressModePath+" missing or unknown; seeded enforced")
		}
		r.log.Info("user-egress: enrolled users that had no policy", attrs...)
	}
}

// readUserEgressDefaults loads the operator-overridden default allowlist
// from server_settings. Returns nil when ServerSettings is unavailable
// or every column is NULL — caller forwards nil to the agent which
// falls back to CanonicalDefaults().
func (r *Reconciler) readUserEgressDefaults(ctx context.Context) map[string]any {
	if r.serverSettings == nil {
		return nil
	}
	s, err := r.settingsGet(ctx)
	if err != nil || s == nil {
		return nil
	}
	out := map[string]any{}
	if s.EgressDefaultLoopbackCIDRs != nil {
		var v []string
		if err := json.Unmarshal(*s.EgressDefaultLoopbackCIDRs, &v); err == nil {
			out["loopback4"] = v
		}
	}
	if s.EgressDefaultLoopback6CIDRs != nil {
		var v []string
		if err := json.Unmarshal(*s.EgressDefaultLoopback6CIDRs, &v); err == nil {
			out["loopback6"] = v
		}
	}
	if s.EgressDefaultPortsTCP != nil {
		var v []int
		if err := json.Unmarshal(*s.EgressDefaultPortsTCP, &v); err == nil {
			out["ports_tcp"] = v
		}
	}
	if s.EgressDefaultPortsUDP != nil {
		var v []int
		if err := json.Unmarshal(*s.EgressDefaultPortsUDP, &v); err == nil {
			out["ports_udp"] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (r *Reconciler) applyUserEgress(ctx context.Context, policies []repository.PolicyForReconcile, defaults map[string]any, containedIDs *map[string]bool) []string {
	return r.applyUserEgressWithResult(ctx, policies, defaults, containedIDs)
}

// applyUserEgressWithResult is applyUserEgress that also reports each contained
// user the agent reports as fail-open (C2a).
func (r *Reconciler) applyUserEgressWithResult(ctx context.Context, policies []repository.PolicyForReconcile, defaults map[string]any, containedIDs *map[string]bool) []string {
	users := make([]map[string]any, 0, len(policies))
	containedByUser := map[string]bool{}
	containedSet := map[string]bool{}
	for _, p := range policies {
		if p.ContainedEgress {
			containedByUser[p.Username] = true
			if p.UserID != "" { // a tombstone has no user row
				containedSet[p.UserID] = true
			}
		}
		// Defence in depth: the agent rejects unknown states.
		// C2a: a contained user passes through even when its saved state is
		// unknown — containment overrides the saved state.
		if !p.ContainedEgress &&
			p.State != models.UserEgressStateOff &&
			p.State != models.UserEgressStateLearning &&
			p.State != models.UserEgressStateEnforced {
			continue
		}
		payload, cidrErr := buildEgressUserPayload(p)
		if cidrErr != nil {
			// Fail CLOSED: the SSH-out extras were dropped by the builder; the
			// user's base policy still applies. Surface why so the operator fixes
			// the corrupt column instead of wondering why SSH-out never took.
			r.log.Warn("user-egress: bad egress_ssh_out_cidrs — SSH-out NOT applied",
				"user_id", p.UserID, "error", cidrErr)
		}
		users = append(users, payload)
	}
	if containedIDs != nil {
		*containedIDs = containedSet
	}
	// The loopback app ports ride every apply. A failed read skips this tick
	// and leaves the host's ruleset as it is: an apply without them would lift
	// the protection until the next tick.
	appPorts, err := r.userEgressPolicies.ListLoopbackAppPorts(ctx)
	if err != nil {
		r.log.Warn("user-egress reconcile: list loopback app ports failed, apply skipped this tick", "error", err)
		return []string{"egress_not_applied: " + err.Error()}
	}
	dispatchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	payload := map[string]any{
		"users":              users,
		"loopback_app_ports": buildLoopbackAppPortsPayload(appPorts),
	}
	if defaults != nil {
		payload["defaults"] = defaults
	}
	raw, agentErr := r.agent.Call(dispatchCtx, "user.egress.apply", payload)
	if agentErr != nil {
		r.log.Warn("user-egress reconcile: agent apply failed", "error", agentErr,
			"user_count", len(users))
		return []string{"egress_not_applied: " + agentErr.Error()}
	}

	// C2a: parse fail-open usernames from the agent response. A fail-open
	// contained user still has the row in the DB, but the firewall isn't
	// enforcing it. Warning the operator keeps the admin from thinking the
	// account is isolated when it is not.
	var warnings []string
	if len(raw) > 0 {
		var resp struct {
			UsersFailOpen []string `json:"users_fail_open"`
		}
		if err := json.Unmarshal(raw, &resp); err == nil {
			for _, name := range resp.UsersFailOpen {
				if containedByUser[name] {
					r.log.Warn("user-egress: fail-open on a contained user", "username", name)
					warnings = append(warnings, "egress_fail_open("+name+")")
				}
			}
		} else {
			warnings = append(warnings, "egress_result_unreadable")
		}
	}
	return warnings
}

// buildLoopbackAppPortsPayload renders the loopback_app_ports list of the
// user.egress.apply payload: every loopback TCP port allocated to an app, with
// its kind and the username of its owner, or no username when no hosting
// account owns it. The agent lets only the owner's uid and system users open a
// connection to these ports, and lets only a process in the owner's slice
// answer on a Python app's port.
func buildLoopbackAppPortsPayload(ports []repository.LoopbackAppPort) []map[string]any {
	out := make([]map[string]any, 0, len(ports))
	for _, p := range ports {
		row := map[string]any{"port": p.Port, "kind": p.Kind}
		if p.Username != "" {
			row["username"] = p.Username
		}
		out = append(out, row)
	}
	return out
}

// buildEgressUserPayload renders one user's slot of the user.egress.apply
// payload from the joined policy row. Pure (no I/O) so the GH #1798 fold-in is
// unit-testable. The base allowed_extra is copied through; the per-package
// outbound-SSH allowance (GH #1798) is appended as :22 TCP extras, one per
// scoped CIDR; and allow_ping carries the per-package ICMP allowance. A NULL
// package COALESCEs to EgressSSHOut=false / EgressICMP=false upstream, so a
// missing package grants neither. On a corrupt egress_ssh_out_cidrs the SSH-out
// extras are DROPPED (fail closed) and the parse error is returned for the
// caller to log — the payload is still valid and carries the base policy.
//
// C2a containment: when ContainedEgress is set, the saved state, extras, SSH-out
// and ICMP are all ignored — the payload sends state "contained" with an empty
// allowlist and ping off.
func buildEgressUserPayload(p repository.PolicyForReconcile) (map[string]any, error) {
	if p.ContainedEgress {
		return map[string]any{
			"username":      p.Username,
			"state":         "contained",
			"allowed_extra": []map[string]any{},
			"allow_ping":    false,
		}, nil
	}

	extras := make([]map[string]any, 0, len(p.AllowedExtra))
	for _, e := range p.AllowedExtra {
		row := map[string]any{
			"cidr":     e.CIDR,
			"protocol": e.Protocol,
			"comment":  e.Comment,
		}
		if e.Port != nil {
			row["port"] = *e.Port
		}
		extras = append(extras, row)
	}
	var cidrErr error
	if p.EgressSSHOut {
		cidrs, err := models.ParseEgressSSHOutCIDRs(p.EgressSSHOutCIDRs)
		if err != nil {
			cidrErr = err // fail closed — no :22 extras appended
		} else {
			const sshPort = 22
			for _, cidr := range cidrs {
				port := sshPort
				extras = append(extras, map[string]any{
					"cidr":     cidr,
					"port":     port,
					"protocol": "tcp",
					"comment":  "package SSH-out (GH #1798)",
				})
			}
		}
	}
	return map[string]any{
		"username":      p.Username,
		"state":         p.State,
		"allowed_extra": extras,
		// GH #1798: per-package ICMP echo-request (ping) allowance.
		"allow_ping": p.EgressICMP,
	}, cidrErr
}

func (r *Reconciler) readUserEgressCounters(ctx context.Context, usernameToID map[string]string) {
	dispatchCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	raw, agentErr := r.agent.Call(dispatchCtx, "user.egress.read_counters", map[string]any{
		"reset": false,
	})
	if agentErr != nil {
		r.log.Debug("user-egress reconcile: read_counters failed", "error", agentErr)
		return
	}
	var resp struct {
		Counters []struct {
			Username string `json:"username"`
			Packets  uint64 `json:"packets"`
		} `json:"counters"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		r.log.Warn("user-egress reconcile: counter parse failed", "error", err)
		return
	}

	now := time.Now().UTC()
	userEgressMu.Lock()
	defer userEgressMu.Unlock()
	for _, c := range resp.Counters {
		prev, seen := userEgressLastSeen[c.Username]
		var delta uint64
		switch {
		case !seen:
			// First read: baseline only, delta stays 0.
		case c.Packets >= prev:
			delta = c.Packets - prev
		default:
			// nft counter wrapped (extremely unlikely) or table was
			// rebuilt — treat the new value as the delta.
			delta = c.Packets
		}
		userEgressLastSeen[c.Username] = c.Packets
		// Resolve user_id from the map built by reconcileUserEgress out
		// of the same ListAllForReconcile result the apply pass used.
		// Counter rows for a just-deleted user linger one tick — harmless.
		uid, ok := usernameToID[c.Username]
		if !ok || uid == "" {
			continue
		}
		if err := r.userEgressPolicies.SetDropCount(ctx, uid, delta, now); err != nil {
			r.log.Debug("user-egress reconcile: SetDropCount failed",
				"user", c.Username, "error", err)
		}
		// M34 deep stats — persist per-tick delta so admin Egress card
		// renders a 24h sparkline. Insert is no-op when delta == 0.
		if r.userEgressDropSamples != nil && delta > 0 {
			if err := r.userEgressDropSamples.Insert(ctx, uid, now, delta); err != nil {
				r.log.Debug("user-egress reconcile: drop-sample insert failed",
					"user", c.Username, "error", err)
			}
		}
	}

	// Prune samples older than 25h once per counter-read tick. Cheap
	// (one DELETE). 1h buffer past the 24h render window so a slow
	// tick does not drop the in-progress hour.
	if r.userEgressDropSamples != nil {
		cutoff := now.Add(-25 * time.Hour)
		if err := r.userEgressDropSamples.PruneOlderThan(ctx, cutoff); err != nil {
			r.log.Debug("user-egress reconcile: drop-sample prune failed", "error", err)
		}
	}
}
