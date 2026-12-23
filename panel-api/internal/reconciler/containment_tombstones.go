package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// containTombstones is the containment a deleted user left on its teardown
// tombstone (C2b-1): the account stays contained until its Linux account is
// gone. It is listed once per containment pass and shared by the egress, the
// resolver and the mail list. err set means the list is unknown: none of the
// three lists is sent this pass (a list known to be incomplete is never sent).
type containTombstones struct {
	rows []models.UserTeardown
	err  error
}

// loadContainTombstones lists the teardown tombstones that carry containment.
// A reconciler without the repository has none.
func (r *Reconciler) loadContainTombstones(ctx context.Context) containTombstones {
	if r.userTeardowns == nil {
		return containTombstones{}
	}
	all, err := r.userTeardowns.List(ctx)
	if err != nil {
		r.log.Warn("containment: list teardown tombstones failed", "error", err)
		return containTombstones{err: err}
	}
	var t containTombstones
	for _, row := range all {
		if row.ContainEgress || len(row.ContainMailDomains) > 0 {
			t.rows = append(t.rows, row)
		}
	}
	return t
}

func (t containTombstones) warning() string {
	if t.err == nil {
		return ""
	}
	return "containment_tombstones_unreadable: " + t.err.Error()
}

func (t containTombstones) hasEgress() bool {
	for _, row := range t.rows {
		if row.ContainEgress {
			return true
		}
	}
	return false
}

func (t containTombstones) hasMail() bool {
	for _, row := range t.rows {
		if len(row.ContainMailDomains) > 0 {
			return true
		}
	}
	return false
}

// egressPolicies renders the tombstones that held egress as contained policy
// rows for the egress payload. A live policy row with the same username or uid
// wins: the name was given to a new account, which a dead account's tombstone
// must not contain.
func (t containTombstones) egressPolicies(live []repository.PolicyForReconcile) []repository.PolicyForReconcile {
	names := map[string]bool{}
	uids := map[uint32]bool{}
	for _, p := range live {
		names[p.Username] = true
		if p.UID != nil {
			uids[uint32(*p.UID)] = true
		}
	}
	var out []repository.PolicyForReconcile
	for _, row := range t.rows {
		if !row.ContainEgress || names[row.Username] || uids[row.LinuxUID] {
			continue
		}
		names[row.Username] = true
		uid := uint(row.LinuxUID)
		out = append(out, repository.PolicyForReconcile{Username: row.Username, UID: &uid, ContainedEgress: true})
	}
	return out
}

// resolverUsers returns the tombstones to add to the resolver list after the
// live entries in have. The agent refuses the WHOLE list when one entry fails
// its ownership check, so each tombstone is checked first with user.inspect:
// an account that is gone is left out; one that now has another uid is left
// out with a warning; any other answer blocks the sync (blocked is set).
func (r *Reconciler) resolverTombstoneUsers(ctx context.Context, t containTombstones, have []map[string]any) (add []map[string]any, warnings []string, blocked error) {
	names := map[string]bool{}
	uids := map[uint32]bool{}
	for _, u := range have {
		if n, ok := u["username"].(string); ok {
			names[n] = true
		}
		if id, ok := u["uid"].(uint32); ok {
			uids[id] = true
		}
	}
	for _, row := range t.rows {
		if !row.ContainEgress || names[row.Username] || uids[row.LinuxUID] {
			continue
		}
		live, lErr := r.tombstoneUsernameIsLive(ctx, row.Username)
		if lErr != nil {
			return nil, warnings, lErr
		}
		if live {
			r.log.Info("containment: tombstone username is live again — left out", "username", row.Username)
			continue
		}
		inspectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		raw, err := r.agent.Call(inspectCtx, "user.inspect", map[string]string{"username": row.Username})
		cancel()
		var ae *agentwire.AgentError
		if err != nil {
			if errors.As(err, &ae) && ae.Code == agentwire.CodeNotFound {
				r.log.Info("containment: tombstone account is gone — nothing to contain", "username", row.Username)
				continue
			}
			r.log.Warn("containment: tombstone account check failed", "username", row.Username, "error", err)
			return nil, warnings, fmt.Errorf("inspect %s: %w", row.Username, err)
		}
		var info struct {
			UID uint32 `json:"uid"`
		}
		if jerr := json.Unmarshal(raw, &info); jerr != nil || len(raw) == 0 {
			return nil, warnings, fmt.Errorf("inspect %s: unreadable agent response", row.Username)
		}
		if info.UID != row.LinuxUID {
			r.log.Warn("containment: tombstone account has another uid — left out", "username", row.Username)
			warnings = append(warnings, "containment_tombstone_uid_mismatch: "+row.Username)
			continue
		}
		names[row.Username] = true
		uids[row.LinuxUID] = true
		add = append(add, map[string]any{"uid": row.LinuxUID, "username": row.Username})
	}
	return add, warnings, nil
}

// mailTombstoneNames returns the mail names the tombstones hold, checked with
// the same name check as the live list. A name with a live domains row is left
// out: only the deleted account owned it, so a live row means another tenant
// registered it again, and holding it would block that tenant's mail. A lookup
// error returns an error, so the caller sends no list this pass.
func (r *Reconciler) mailTombstoneNames(ctx context.Context, t containTombstones) (names, leftOut []string, err error) {
	seen := map[string]bool{}
	for _, row := range t.rows {
		if len(row.ContainMailDomains) == 0 {
			continue
		}
		live, lErr := r.tombstoneUsernameIsLive(ctx, row.Username)
		if lErr != nil {
			return nil, leftOut, lErr
		}
		if live {
			r.log.Info("containment: tombstone username is live again — mail names left out", "username", row.Username)
			continue
		}
		for _, raw := range row.ContainMailDomains {
			name, refusal := containops.CheckMailName(raw)
			if refusal != "" {
				leftOut = append(leftOut, refusal)
				continue
			}
			if seen[name] {
				continue
			}
			seen[name] = true
			if r.domains == nil {
				return nil, leftOut, errors.New("domain repository not wired")
			}
			live, lErr := r.tombstoneNameHasLiveOwner(ctx, name)
			if lErr != nil {
				return nil, leftOut, lErr
			}
			if live {
				r.log.Info("containment: tombstone mail domain has a live owner — left out", "name", name)
				delete(seen, name)
			}
		}
	}
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, leftOut, nil
}

// tombstoneNameHasLiveOwner reports whether a live domain row or a live alias
// holds the name. The deleted account's own rows are gone, so a live one is
// another tenant's.
func (r *Reconciler) tombstoneNameHasLiveOwner(ctx context.Context, name string) (bool, error) {
	if _, err := r.domains.FindByName(ctx, name); err == nil {
		return true, nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return false, fmt.Errorf("look up tombstone domain %s: %w", name, err)
	}
	if r.webDomainAliases == nil {
		return false, nil
	}
	if _, err := r.webDomainAliases.FindByHostname(ctx, name); err == nil {
		return true, nil
	} else if !errors.Is(err, repository.ErrNotFound) {
		return false, fmt.Errorf("look up tombstone alias %s: %w", name, err)
	}
	return false, nil
}

// tombstoneUsernameIsLive reports whether a live panel user holds the
// tombstone's username again. processUserTeardowns drops such a tombstone only
// after its retry delay, so until then the new account must not inherit the
// dead one's containment. Any answer but found/not found blocks the list.
func (r *Reconciler) tombstoneUsernameIsLive(ctx context.Context, username string) (bool, error) {
	if r.users == nil {
		return false, errors.New("users repository not wired")
	}
	u, err := r.users.FindByUsername(ctx, username)
	if err == nil && u != nil {
		return true, nil
	}
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return false, fmt.Errorf("look up tombstone user %s: %w", username, err)
	}
	return false, nil
}
