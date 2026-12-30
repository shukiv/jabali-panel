package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Serialize discovery through nft load so an older full apply cannot undo
// a compose refresh, or restore the wrong file after a failed load.
var egressApplyMu sync.Mutex

var (
	egressDockerNetsPath = "/var/lib/jabali/egress-docker-nets.json"
	egressDockerNetsFn   = egressDockerNets
	dockerLookPath       = exec.LookPath
	dockerNetsTimeout    = 10 * time.Second
	egressRefreshTimeout = 30 * time.Second
)

type dockerNetState struct {
	V4 []string `json:"v4"`
	V6 []string `json:"v6"`
}

var dockerNetworkID = regexp.MustCompile(`^[a-zA-Z0-9]+$`)

func dockerNetworkSubnets(ctx context.Context) (v4, v6 []string, active bool, err error) {
	if _, err := dockerLookPath("docker"); err != nil {
		return nil, nil, false, nil
	}
	// Bound the whole read while holding egressApplyMu. A stalled daemon
	// must leave the caller's context available for the nft load.
	ctx, cancel := context.WithTimeout(ctx, dockerNetsTimeout)
	defer cancel()
	if err := execCommandContext(ctx, "systemctl", "is-active", "--quiet", "docker").Run(); err != nil {
		if ctx.Err() != nil {
			return nil, nil, false, fmt.Errorf("check Docker service: %w", ctx.Err())
		}
		return nil, nil, false, nil
	}

	out, err := execCommandContext(ctx, "docker", "network", "ls", "-q").Output()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, nil, true, fmt.Errorf("list Docker networks: %w", err)
	}
	listing := strings.TrimSpace(string(out))
	if listing == "" {
		return nil, nil, true, nil
	}
	ids := strings.Split(listing, "\n")
	for _, id := range ids {
		if !dockerNetworkID.MatchString(id) {
			return nil, nil, true, fmt.Errorf("invalid Docker network ID %q", id)
		}
	}
	args := []string{"network", "inspect", "--format", "{{range .IPAM.Config}}{{.Subnet}} {{end}}"}
	out, err = execCommandContext(ctx, "docker", append(args, ids...)...).Output()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, nil, true, fmt.Errorf("inspect Docker networks: %w", err)
	}
	subnets := strings.Fields(string(out))
	v4, v6 = parseDockerSubnets(subnets)
	if len(subnets) > 0 && len(v4)+len(v6) == 0 {
		return nil, nil, true, errors.New("no usable subnets in Docker network listing")
	}
	return v4, v6, true, nil
}

// Apply the same bounds to Docker and saved state. A default route or an
// unexpectedly broad prefix must never block all tenant traffic.
func parseDockerSubnets(subnets []string) (v4, v6 []string) {
	for _, raw := range subnets {
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			slog.Warn("egress: skipping invalid Docker subnet", "subnet", raw, "error", err)
			continue
		}
		is4 := p.Addr().Is4()
		if (is4 && p.Bits() < 8) || (!is4 && p.Bits() < 32) {
			slog.Warn("egress: skipping overly broad Docker subnet", "subnet", raw)
			continue
		}
		if is4 {
			v4 = append(v4, p.Masked().String())
		} else {
			v6 = append(v6, p.Masked().String())
		}
	}
	bounded := func(prefixes []string, family string) []string {
		const limit = 1024
		slices.Sort(prefixes)
		prefixes = slices.Compact(prefixes)
		if len(prefixes) > limit {
			slog.Warn("egress: limiting Docker subnets", "family", family, "count", len(prefixes), "limit", limit)
			return prefixes[:limit]
		}
		return prefixes
	}
	return bounded(v4, "IPv4"), bounded(v6, "IPv6")
}

// Docker live-restore keeps bridges and containers running across daemon
// restarts. Only a successful query of an active daemon can clear the sets.
func egressDockerNets(ctx context.Context) (v4, v6 []string) {
	v4, v6, active, err := dockerNetworkSubnets(ctx)
	if err != nil {
		slog.WarnContext(ctx, "egress: cannot read Docker networks, using saved subnets", "error", err)
	} else if active {
		if err := saveDockerNets(v4, v6); err != nil {
			slog.WarnContext(ctx, "egress: cannot save Docker subnets", "error", err)
		}
		return v4, v6
	}

	data, err := os.ReadFile(egressDockerNetsPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.WarnContext(ctx, "egress: cannot read saved Docker subnets", "error", err)
		}
		return nil, nil
	}
	var state dockerNetState
	if err := json.Unmarshal(data, &state); err != nil || (state.V4 == nil && state.V6 == nil) {
		slog.WarnContext(ctx, "egress: invalid saved Docker subnets", "error", err)
		return nil, nil
	}
	return parseDockerSubnets(append(state.V4, state.V6...))
}

func saveDockerNets(v4, v6 []string) error {
	state := dockerNetState{V4: append([]string{}, v4...), V6: append([]string{}, v6...)}
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode Docker subnet state: %w", err)
	}
	if existing, err := os.ReadFile(egressDockerNetsPath); err == nil && bytes.Equal(existing, data) {
		return nil
	}
	// The panel needs to traverse the parent to reach docker-apps.
	if err := os.MkdirAll(filepath.Dir(egressDockerNetsPath), 0755); err != nil {
		return fmt.Errorf("create Docker subnet state directory: %w", err)
	}
	if err := writeFileAtomically(egressDockerNetsPath, data, 0600); err != nil {
		return fmt.Errorf("write Docker subnet state: %w", err)
	}
	return nil
}

func refreshEgressDockerNets(ctx context.Context) {
	egressApplyMu.Lock()
	defer egressApplyMu.Unlock()

	v4, v6 := egressDockerNetsFn(ctx)
	if err := execCommandContext(ctx, "nft", "list", "set", "inet", nftEgressTableName, "docker_nets4").Run(); err != nil {
		slog.WarnContext(ctx, "egress: Docker network set unavailable", "error", err)
		return
	}
	if err := syncEgressDockerSets(ctx, v4, v6); err != nil {
		slog.WarnContext(ctx, "egress: Docker network refresh failed", "error", err)
	}
}

// Flush and repopulate both sets in one transaction, with no gap.
func syncEgressDockerSets(ctx context.Context, v4, v6 []string) error {
	const table = "inet " + nftEgressTableName + " "
	var script strings.Builder
	script.WriteString("flush set " + table + "docker_nets4\n")
	script.WriteString("flush set " + table + "docker_nets6\n")
	if len(v4) > 0 {
		fmt.Fprintf(&script, "add element "+table+"docker_nets4 { %s }\n", strings.Join(v4, ", "))
	}
	if len(v6) > 0 {
		fmt.Fprintf(&script, "add element "+table+"docker_nets6 { %s }\n", strings.Join(v6, ", "))
	}
	cmd := execCommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nft -f -: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
