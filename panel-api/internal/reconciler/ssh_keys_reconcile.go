package reconciler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

// sshKeysReDispatchInterval forces a re-dispatch even when the hash
// matches, so any out-of-band drift in `~/.ssh/authorized_keys`
// (operator hand-edit, agent restart partial state) is corrected on
// a bounded schedule.
const sshKeysReDispatchInterval = 15 * time.Minute

// desiredSSHKeysHash computes a stable hash of the desired authorized_keys
// state. Sorts lines first so the order in the DB doesn't matter; encodes
// the count separately so an empty key-list hashes distinctly from a
// hypothetical zero-length line.
func desiredSSHKeysHash(keys []string) string {
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	body := strings.Join(sorted, "\n") + "\nn=" + strconv.Itoa(len(sorted))
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// desiredSSHFullHash combines every user-state input the reconcile pass
// dispatches to the agent: keys + sshEnabled + nspawn pin + username.
// When this hash matches the cached one AND we're within
// sshKeysReDispatchInterval, we skip ALL seven per-user agent calls (set_shell,
// home_chown, join/leave sftp group, join/leave sandbox group, join/leave
// forward group, write_nspawn_pin, authorized_keys write/delete) — not just the
// keys op the v1 cache covered.
// This was the next per-tick chatter source after PR #61: even with the keys
// op gated, 3 users x 5 unconditional IPCs/tick = 15 agent round-trips/min for
// no diff. Self-heals on the next interval to catch drift (manual chsh, gpasswd).
func desiredSSHFullHash(username string, sshEnabled, forwardingEnabled bool, pin string, keys []string, linuxUID *uint32, suspended bool) string {
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	parts := []string{
		"u=" + username,
		"uid=" + linuxUIDHashValue(linuxUID),
		"ssh=" + strconv.FormatBool(sshEnabled),
		// GH #1229: the forward-group converge below is one of the gated
		// IPCs, so its input must be in the hash — otherwise flipping the
		// opt-in leaves the hash unchanged and the reconcile is skipped.
		"fwd=" + strconv.FormatBool(forwardingEnabled),
		"pin=" + pin,
		// Suspension gates sshd (jabali-ssh-deny group), so a flip must
		// force a re-apply on the next tick.
		"susp=" + strconv.FormatBool(suspended),
		"n=" + strconv.Itoa(len(sorted)),
		"k=" + strings.Join(sorted, "\n"),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

func linuxUIDHashValue(uid *uint32) string {
	if uid == nil {
		return ""
	}
	return strconv.FormatUint(uint64(*uid), 10)
}

func tenantSSHParams(user *models.User, extra map[string]any) map[string]any {
	params := map[string]any{"username": *user.Username}
	if user.LinuxUID != nil {
		params["expected_uid"] = *user.LinuxUID
	}
	for key, value := range extra {
		params[key] = value
	}
	return params
}

func isTenantAccountRefusal(err error) bool {
	var ae *agent.AgentError
	return errors.As(err, &ae) && ae.Code == agent.CodeFailedPrecondition && strings.Contains(ae.Message, "tenant account verification failed:")
}

// ReconcileSSHKeysForUser syncs the user's SSH keys to authorized_keys.
// Skips silently if user has no Linux username (admin-only or pending).
// Adds user to jabali-sftp group, then writes or deletes authorized_keys.
func (r *Reconciler) ReconcileSSHKeysForUser(ctx context.Context, userID string) error {
	// Fetch user to check for Linux username
	user, err := r.users.FindByID(ctx, userID)
	if err != nil {
		if err == repository.ErrNotFound {
			// User doesn't exist; skip silently
			return nil
		}
		return fmt.Errorf("fetch user: %w", err)
	}

	// Skip if user has no Linux username
	if user.Username == nil || *user.Username == "" || user.IsAdmin {
		r.log.DebugContext(ctx, "reconcile ssh keys: skip (no username)", "user_id", userID)
		return nil
	}
	if user.LinuxUID == nil {
		userops.BackfillLinuxUID(ctx, userops.Deps{Users: r.users, Agent: r.agent, Log: r.log}, user)
	}

	// Compute the full per-user state we'll dispatch (sshEnabled,
	// pin) and the desired key list, BEFORE any agent call. Lets us
	// hash-gate every IPC below — without this, set_shell /
	// home_chown / group_method / sandbox_group / write_nspawn_pin
	// were re-dispatched every tick even when the inputs hadn't
	// changed (3 users x 5 calls/tick = 15 no-op IPCs/min on puzzle).
	sshEnabled := false
	var pkgPin *string
	if r.packages != nil && user.PackageID != nil && *user.PackageID != "" {
		pkg, pkgErr := r.packages.FindByID(ctx, *user.PackageID)
		if pkgErr == nil && pkg != nil {
			sshEnabled = pkg.SSHEnabled
			pkgPin = pkg.NspawnImageVersion
		}
	}

	// Fetch user's SSH keys early so the hash incorporates them too.
	keysEarly, err := r.sshKeys.ListByUserID(ctx, userID)
	if err != nil {
		return fmt.Errorf("list ssh keys: %w", err)
	}
	desiredLines := make([]string, 0, len(keysEarly))
	for _, key := range keysEarly {
		desiredLines = append(desiredLines, key.PublicKey)
	}

	// Compute the pin we'd actually write so its included in the hash.
	pinPreview := ""
	if pkgPin != nil {
		pinPreview = *pkgPin
	}
	if sshEnabled && pinPreview == "" && r.serverSettings != nil {
		if sset, sErr := r.settingsGet(ctx); sErr == nil && sset != nil && sset.DefaultNspawnImageVersion != "" {
			pinPreview = sset.DefaultNspawnImageVersion
		}
	}
	if !sshEnabled {
		pinPreview = ""
	}

	fullHash := desiredSSHFullHash(*user.Username, sshEnabled, user.SSHForwardingEnabled, pinPreview, desiredLines, user.LinuxUID, user.Suspended)

	// Combined-hash gate (JAB-369 ledger). When everything matches AND this
	// process applied it within PhaseSSHKeys.AuditInterval, skip ALL six agent
	// IPCs below. Drift heals on the next audit (15 min), and Audit / Force
	// runs always apply.
	d := r.phaseDecide(ctx, PhaseSSHKeys, userID, fullHash, time.Now(), false)
	if d == decisionSkip {
		return nil
	}
	applied := false
	defer func() {
		if !applied {
			r.phaseFailed(ctx, PhaseSSHKeys)
		}
	}()
	refused := func(err error) bool {
		if !isTenantAccountRefusal(err) {
			return false
		}
		var ae *agent.AgentError
		_ = errors.As(err, &ae)
		r.log.WarnContext(ctx, "reconcile ssh keys: tenant account refused by agent; skipping user",
			"user_id", userID, "username", *user.Username, "reason", ae.Message)
		r.phaseApplied(ctx, PhaseSSHKeys, userID, fullHash, time.Now(), d)
		applied = true
		return true
	}

	// M13: ensure the wrapper is the user's login shell. Defense-in-depth
	// for SFTP users (ForceCommand internal-sftp wins) and the actual
	// sandbox entry point for SSH-shell users. Idempotent — agent skips
	// chsh when current shell matches.
	if _, err := r.agent.Call(ctx, "ssh.user.set_shell", tenantSSHParams(user, map[string]any{"shell": "/usr/local/bin/jabali-ssh-shell"})); err != nil {
		if refused(err) {
			return nil
		}
		// Don't fail the whole reconcile on shell-set failure — older
		// hosts may not have the wrapper installed yet (jabali update
		// pending). Log and continue so SFTP/auth keys still flow.
		r.log.WarnContext(ctx, "reconcile ssh keys: set_shell failed",
			"user_id", userID, "username", *user.Username, "error", err)
	}

	// Suspended users are refused by sshd through jabali-ssh-deny. This is
	// the gate, so a failure fails the pass instead of being logged.
	denyMethod := "ssh.user.leave_deny_group"
	if user.Suspended {
		denyMethod = "ssh.user.join_deny_group"
	}
	if _, err := r.agent.Call(ctx, denyMethod, tenantSSHParams(user, nil)); err != nil {
		if refused(err) {
			return nil
		}
		return fmt.Errorf("%s: %w", denyMethod, err)
	}

	// Group membership gates SSH access mode:
	//   ssh_enabled=true  -> leave jabali-sftp group -> real shell login
	//   ssh_enabled=false -> join jabali-sftp group  -> SFTP-only (Match block)
	// SSHEnabled lives on the hosting package, not the per-user overrides
	// table. Missing package (no package_id, or package fetch fails)
	// keeps the safe default (SFTP-only).
	// Order matters: when going SFTP→SSH we must restore <u>:<u> 0750 on
	// /home/<u> BEFORE leaving jabali-sftp; when going SSH→SFTP we must
	// flip to root:<u> 0751 BEFORE joining (sshd refuses to chroot into a
	// non-root path on the next connect). Calling home_chown first in both
	// paths is the safe order.
	homeMode := "sftp"
	groupMethod := "ssh.user.join_sftp_group"
	if sshEnabled {
		homeMode = "ssh"
		groupMethod = "ssh.user.leave_sftp_group"
	}
	// GH #1053: FTP/SFTP subaccounts chroot to /home/<u> via their own
	// Match User blocks, and sshd refuses a non-root-owned chroot. A
	// shell-enabled tenant with subaccounts therefore keeps the root:<u>
	// 0751 home (the M12 trade-off: top-level $HOME read-only for the
	// tenant, subdirs untouched) — otherwise this pass and the FTP pass
	// flip ownership back and forth and subaccount logins die right
	// after auth (seen live: FileZilla "remote side unexpectedly closed").
	// Group membership is unaffected: the tenant keeps their shell.
	if homeMode == "ssh" && r.ftpAccounts != nil {
		if accts, ferr := r.ftpAccounts.ListByUserID(ctx, userID); ferr == nil {
			for _, a := range accts {
				if a.IsEnabled && a.SFTPAccess {
					homeMode = "sftp"
					break
				}
			}
		}
	}
	if _, err := r.agent.Call(ctx, "ssh.user.home_chown", tenantSSHParams(user, map[string]any{"mode": homeMode})); err != nil {
		if refused(err) {
			return nil
		}
		return fmt.Errorf("ssh.user.home_chown: %w", err)
	}
	if _, err := r.agent.Call(ctx, groupMethod, tenantSSHParams(user, nil)); err != nil {
		if refused(err) {
			return nil
		}
		return fmt.Errorf("%s: %w", groupMethod, err)
	}

	// M13 sandbox group: SSH-shell users need membership in
	// jabali-ssh-sandbox so the sudoers entry permits exec'ing
	// jabali-nspawn-enter. SFTP users are removed.
	sandboxGroupMethod := "ssh.user.leave_sandbox_group"
	if sshEnabled {
		sandboxGroupMethod = "ssh.user.join_sandbox_group"
	}
	if _, err := r.agent.Call(ctx, sandboxGroupMethod, tenantSSHParams(user, nil)); err != nil {
		if refused(err) {
			return nil
		}
		// Non-fatal: bubblewrap mode (default) doesn't require this
		// group, and the wrapper falls through to nologin if nspawn
		// can't sudo. Log and continue.
		r.log.WarnContext(ctx, "reconcile ssh keys: sandbox group failed",
			"user_id", userID, "username", *user.Username, "method", sandboxGroupMethod, "error", err)
	}

	// GH #1229 forward group: converge jabali-ssh-forward membership from the
	// per-user opt-in. Membership EXCLUDES the user from the JAB-352 forwarding
	// lockdown Match block and into the relaxed (loopback-only) one, so VS Code
	// Remote-SSH can forward to its own VS Code Server. Only meaningful for an
	// SSH-shell user; an SFTP-only user is always removed. Reconciling from the
	// DB flag here is what makes the opt-in durable across reprovision.
	forwardGroupMethod := "ssh.user.leave_forward_group"
	if sshEnabled && user.SSHForwardingEnabled {
		forwardGroupMethod = "ssh.user.join_forward_group"
	}
	if _, err := r.agent.Call(ctx, forwardGroupMethod, tenantSSHParams(user, nil)); err != nil {
		if refused(err) {
			return nil
		}
		// Non-fatal, like the sandbox group: an older host without the
		// forward group (jabali update pending) just stays in the lockdown.
		r.log.WarnContext(ctx, "reconcile ssh keys: forward group failed",
			"user_id", userID, "username", *user.Username, "method", forwardGroupMethod, "error", err)
	}

	// M13 nspawn pin (pre-computed as pinPreview above; reuse so the
	// hash and the agent call agree on the exact value).
	if _, err := r.agent.Call(ctx, "ssh.user.write_nspawn_pin", tenantSSHParams(user, map[string]any{"image": pinPreview})); err != nil {
		if refused(err) {
			return nil
		}
		r.log.WarnContext(ctx, "reconcile ssh keys: write_nspawn_pin failed",
			"user_id", userID, "username", *user.Username, "error", err)
	}

	keys := keysEarly // alias to original name so the rest of the fn unchanged

	if len(keys) > 0 {
		if _, err := r.agent.Call(ctx, "ssh.authorized_keys.write", tenantSSHParams(user, map[string]any{"keys": desiredLines})); err != nil {
			if refused(err) {
				return nil
			}
			return fmt.Errorf("write authorized_keys: %w", err)
		}
		// Demoted to Debug: this fires every reconcile tick (~60s) for
		// every user with keys, regardless of whether the agent
		// actually rewrote the file. Operators don't need to see a
		// per-tick scroll at INFO; debug surfaces it when investigating.
		r.log.DebugContext(ctx, "reconcile ssh keys: wrote authorized_keys",
			"user_id", userID, "username", *user.Username, "key_count", len(keys))
	} else {
		if _, err := r.agent.Call(ctx, "ssh.authorized_keys.delete", tenantSSHParams(user, nil)); err != nil {
			if refused(err) {
				return nil
			}
			return fmt.Errorf("delete authorized_keys: %w", err)
		}
		// Demoted to Debug AND reworded. Agent ssh.authorized_keys.delete
		// is the strip-managed-block path (PR #19) — it removes ONLY
		// the jabali marker block, preserving any operator keys
		// outside it (or removes the file if jabali was the sole
		// content). The old "deleted authorized_keys" message at INFO
		// scrolled every ~60s per keyless user and read as if jabali
		// were nuking operator SSH access on every tick — exactly the
		// scar PR #19 fixed in the agent, but the log line never
		// caught up. See [[project_ssh_authorized_keys_destruction]].
		r.log.DebugContext(ctx, "reconcile ssh keys: synced empty key set (jabali managed block cleared; operator keys preserved)",
			"user_id", userID, "username", *user.Username)
	}
	// Record the successful dispatch so the next tick can short-circuit.
	applied = true
	r.phaseApplied(ctx, PhaseSSHKeys, userID, fullHash, time.Now(), d)

	return nil
}

// reconcileSSHKeysForAllUsers iterates all users with a username and reconciles their SSH keys.
func (r *Reconciler) reconcileSSHKeysForAllUsers(ctx context.Context) {
	// Skip if SSH keys repository is not initialized
	if r.sshKeys == nil {
		return
	}

	users, _, err := r.users.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.WarnContext(ctx, "reconcile ssh keys for all users: list users", "error", err)
		return
	}

	for i := range users {
		user := &users[i]
		if user.Username == nil || *user.Username == "" || user.IsAdmin {
			continue // Skip users without a Linux username
		}

		userCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := r.ReconcileSSHKeysForUser(userCtx, user.ID)
		cancel()

		r.logSSHKeysUserError(ctx, user.ID, *user.Username, err)
	}
}

// isAuthorizedKeysRefusal reports an agent refusal to read a tenant's
// authorized_keys because it is oversize or not a regular file.
func isAuthorizedKeysRefusal(err error) bool {
	var ae *agent.AgentError
	return errors.As(err, &ae) && ae.Code == agent.CodeFailedPrecondition && strings.Contains(ae.Message, "authorized_keys")
}

// logSSHKeysUserError warns about a per-user reconcile error. An authorized_keys
// refusal repeats on every tick until the tenant fixes the file, so it is logged
// once per user (again only if the message changes); other errors log each time.
func (r *Reconciler) logSSHKeysUserError(ctx context.Context, userID, username string, err error) {
	if err == nil {
		r.sshKeysRefusal.Delete(userID)
		return
	}
	if isAuthorizedKeysRefusal(err) {
		if prev, ok := r.sshKeysRefusal.Load(userID); ok && prev == err.Error() {
			return
		}
		r.sshKeysRefusal.Store(userID, err.Error())
	}
	r.log.WarnContext(ctx, "reconcile ssh keys: per-user error",
		"user_id", userID, "username", username, "error", err)
}
