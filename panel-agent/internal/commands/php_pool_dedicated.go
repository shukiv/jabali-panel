package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/limits"
)

// Dedicated per-site PHP masters (GH #2680, phase 2). A dedicated master is a
// pool slug "<base>-s<ULID>" run through php.pool.apply. Its CPU cap is a
// systemd drop-in in its own unit dir, so it lives inside the account's slice
// and the account quota stays the ceiling.

// dedicatedMasterSlugRE is a dedicated master slug: a valid pool slug with the
// "-s<ULID>" tail that poolSlugRE accepts (decision 6: owner is checked exactly).
var dedicatedMasterSlugRE = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,79}` + agentwire.DedicatedSlugSuffixPattern + `$`)

// dedicatedSlugOwnedBy reports whether slug is a dedicated master of username.
func dedicatedSlugOwnedBy(slug, username string) bool {
	return dedicatedMasterSlugRE.MatchString(slug) && dedicatedSlugSuffixRE.MatchString(slug) &&
		usernameForSlug(slug) == username
}

// systemdRuntimeControlRoot holds the runtime drop-ins that set-property --runtime
// writes. A runtime drop-in outranks the /etc cpu.conf, so it must not outlive
// the unit it capped. Tests point it at a temp dir.
var systemdRuntimeControlRoot = func() string { return "/run/systemd/system.control" }

// revertDedicatedUnit clears a dedicated master's overrides once its unit is
// stopped: `systemctl revert` drops its /etc drop-ins, and the runtime cap goes
// with the runtime dir. Dedicated slugs only: the default pool's slice.conf is
// owned by user.slice.ensure and must survive.
func revertDedicatedUnit(ctx context.Context, slug string) {
	if !dedicatedMasterSlugRE.MatchString(slug) {
		return
	}
	unit := fmt.Sprintf("jabali-fpm@%s.service", slug)
	_ = execCommandContext(ctx, "systemctl", "revert", unit).Run()
	_ = os.RemoveAll(filepath.Join(systemdRuntimeControlRoot(), unit+".d"))
}

// phpPoolCPUParams is the input for php.pool.cpu.
type phpPoolCPUParams struct {
	Username string             `json:"username"`
	Masters  []phpPoolCPUMaster `json:"masters"`
}

type phpPoolCPUMaster struct {
	Slug            string `json:"slug"`
	CPUQuotaPercent uint32 `json:"cpu_quota_percent"`
}

// phpPoolCPUResponse reports which masters changed on disk and which were
// re-applied to a running cgroup.
type phpPoolCPUResponse struct {
	Updated []string `json:"updated"`
	Live    []string `json:"live"`
}

// phpPoolCPUHandler writes each dedicated master's CPU cap. The drop-in persists
// across restarts; systemctl set-property --runtime applies it to a running
// unit, because a daemon-reload alone does not change a running unit (GH #2680
// prototype). A cap-only change never reloads the FPM master.
func phpPoolCPUHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p phpPoolCPUParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("failed to parse params: %v", err)}
	}
	if !agentwire.IsAccountUsername(p.Username) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid username format"}
	}
	if err := refuseSystemSlug(p.Username); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, m := range p.Masters {
		if err := refuseSystemSlug(m.Slug); err != nil {
			return nil, err
		}
		if !dedicatedSlugOwnedBy(m.Slug, p.Username) {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "slug is not a dedicated master of this username"}
		}
		if m.CPUQuotaPercent < 1 || m.CPUQuotaPercent > limits.MaxCPUQuotaPercent {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("cpu_quota_percent must be 1..%d", limits.MaxCPUQuotaPercent)}
		}
		if seen[m.Slug] {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "duplicate master slug"}
		}
		seen[m.Slug] = true
	}

	resp := phpPoolCPUResponse{Updated: []string{}, Live: []string{}}
	reload := false
	skipSystemctl := os.Getenv("JABALI_PHP_POOL_SKIP_RELOAD") != ""
	// A stopped unit that still has a runtime cap would start with it, over the
	// cpu.conf written here: drop the runtime override before the start.
	for _, m := range p.Masters {
		unit := fmt.Sprintf("jabali-fpm@%s.service", m.Slug)
		rt := filepath.Join(systemdRuntimeControlRoot(), unit+".d")
		if _, err := os.Stat(rt); err != nil || skipSystemctl {
			continue
		}
		if _, _, err := runCmd(ctx, "systemctl", "is-active", "--quiet", unit); err == nil {
			continue
		}
		if err := os.RemoveAll(rt); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("clear runtime cap: %v", err)}
		}
		reload = true
	}
	for _, m := range p.Masters {
		dir := filepath.Join(systemdRoot(), fmt.Sprintf("jabali-fpm@%s.service.d", m.Slug))
		want := fmt.Sprintf("[Service]\nCPUQuota=%d%%\n", m.CPUQuotaPercent)
		path := filepath.Join(dir, "cpu.conf")
		if old, err := os.ReadFile(path); err == nil && string(old) == want {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("create drop-in dir: %v", err)}
		}
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("write cpu.conf: %v", err)}
		}
		resp.Updated = append(resp.Updated, m.Slug)
		reload = true
	}
	if reload && !skipSystemctl {
		if _, stderr, err := runCmd(ctx, "systemctl", "daemon-reload"); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("daemon-reload: %v (%s)", err, strings.TrimSpace(string(stderr)))}
		}
	}

	// Running units keep their old cap until set-property. A unit that is not
	// running has no cgroup yet, and its drop-in applies when it starts.
	for _, m := range p.Masters {
		cgroup := filepath.Join(limitsCgroupParent, agentwire.UserSliceName(p.Username), fmt.Sprintf("jabali-fpm@%s.service", m.Slug))
		data, err := os.ReadFile(filepath.Join(cgroup, "cpu.max"))
		if err != nil || cpuMaxMatches(strings.TrimSpace(string(data)), m.CPUQuotaPercent) {
			continue
		}
		if !skipSystemctl {
			unit := fmt.Sprintf("jabali-fpm@%s.service", m.Slug)
			if _, stderr, err := runCmd(ctx, "systemctl", "set-property", "--runtime", unit, fmt.Sprintf("CPUQuota=%d%%", m.CPUQuotaPercent)); err != nil {
				return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("set-property %s: %v (%s)", unit, err, strings.TrimSpace(string(stderr)))}
			}
		}
		resp.Live = append(resp.Live, m.Slug)
	}
	return resp, nil
}

// phpPoolDedicatedEntry is one dedicated master on the box.
type phpPoolDedicatedEntry struct {
	Slug     string `json:"slug"`
	Username string `json:"username"`
	// Active is whether the master's unit is running. Its socket file outlives a
	// master that systemd gave up restarting, so the socket alone proves nothing.
	Active bool `json:"active"`
}

// phpPoolDedicatedListResponse lists every dedicated master that has a pin.
type phpPoolDedicatedListResponse struct {
	Masters []phpPoolDedicatedEntry `json:"masters"`
}

// phpPoolDedicatedListHandler enumerates dedicated masters from the pin dir,
// where php.pool.apply writes one pin per slug. The reconciler uses it to find
// masters that no domain wants any more.
func phpPoolDedicatedListHandler(ctx context.Context, _ json.RawMessage) (any, error) {
	entries, err := os.ReadDir(userPhpverDir)
	if err != nil {
		if os.IsNotExist(err) {
			return phpPoolDedicatedListResponse{Masters: []phpPoolDedicatedEntry{}}, nil
		}
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: fmt.Sprintf("read %s: %v", userPhpverDir, err)}
	}
	out := []phpPoolDedicatedEntry{}
	for _, e := range entries {
		if e.IsDir() || !dedicatedSlugSuffixRE.MatchString(e.Name()) {
			continue
		}
		if owner := usernameForSlug(e.Name()); owner != e.Name() {
			unit := fmt.Sprintf("jabali-fpm@%s.service", e.Name())
			_, _, serr := runCmd(ctx, "systemctl", "is-active", "--quiet", unit)
			out = append(out, phpPoolDedicatedEntry{Slug: e.Name(), Username: owner, Active: serr == nil})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return phpPoolDedicatedListResponse{Masters: out}, nil
}

func init() {
	Default.Register("php.pool.cpu", phpPoolCPUHandler)
	Default.Register("php.pool.dedicated.list", phpPoolDedicatedListHandler)
}
