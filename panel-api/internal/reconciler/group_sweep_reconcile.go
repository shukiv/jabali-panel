package reconciler

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// groupSweepInterval is how often the sweep runs after the first pass.
const groupSweepInterval = 15 * time.Minute

// reconcileGroupSweep asks the agent to keep every hosting account out of the
// shared web server group (#430), processes still holding the group included.
// The candidate list is the panel's non-admin accounts; admins have no hosting
// account. The first pass after start runs at once, then at most every
// groupSweepInterval.
func (r *Reconciler) reconcileGroupSweep(ctx context.Context) {
	if r.users == nil || r.agent == nil {
		return
	}
	now := time.Now
	if r.groupSweepNow != nil {
		now = r.groupSweepNow
	}
	if !r.lastGroupSweep.IsZero() && now().Sub(r.lastGroupSweep) < groupSweepInterval {
		return
	}
	r.lastGroupSweep = now()

	users, _, err := r.users.List(ctx, repository.ListOptions{Limit: 10000})
	if err != nil {
		r.log.Error("group sweep: list users failed", "err", err)
		return
	}
	names := make([]string, 0, len(users))
	for i := range users {
		u := &users[i]
		if u.IsAdmin || u.Username == nil || *u.Username == "" {
			continue
		}
		names = append(names, *u.Username)
	}
	if len(names) == 0 {
		return
	}
	sort.Strings(names)

	raw, err := r.agent.Call(ctx, "user.group_sweep", map[string]any{"usernames": names})
	if err != nil {
		r.log.Warn("group sweep failed (retried next interval)", "err", err)
		return
	}
	var res struct {
		Removed        []string `json:"removed"`
		RestartedUnits []string `json:"restarted_units"`
		SignalledPIDs  []int    `json:"signalled_pids"`
		Skipped        []string `json:"skipped"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return
	}
	if len(res.Removed)+len(res.RestartedUnits)+len(res.SignalledPIDs)+len(res.Skipped) > 0 {
		r.log.Info("group sweep: accounts kept out of the web server group",
			"removed", res.Removed, "restarted_units", res.RestartedUnits, "signalled_pids", res.SignalledPIDs, "skipped", res.Skipped)
	}
}
