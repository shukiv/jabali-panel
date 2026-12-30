package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Only tests that install fakeDockerNetworks should discover networks or
// access saved state, regardless of the host running the suite.
func init() {
	egressDockerNetsFn = func(context.Context) ([]string, []string) { return nil, nil }
}

func TestEgressEmptyDockerNets(t *testing.T) {
	out := RenderEgressNFT(nil, CanonicalDefaults(), nil, noneExist)
	for _, want := range []string{
		"set docker_nets4 {\n    type ipv4_addr; flags interval; auto-merge;\n  }",
		"set docker_nets6 {\n    type ipv6_addr; flags interval; auto-merge;\n  }",
		"counter docker_net_drops {}",
		"meta skuid >= 1000 ip daddr @docker_nets4 ct state new counter name docker_net_drops drop",
		"meta skuid >= 1000 ip6 daddr @docker_nets6 ct state new counter name docker_net_drops drop",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	require.NotContains(t, out, "socket cgroupv2 level 2")
	checkNoPrivateFallback(t, out)
}

func checkNoPrivateFallback(t *testing.T, out string) {
	t.Helper()
	for _, cidr := range []string{"172.16.0.0/12", "192.168.0.0/16", "10.0.0.0/8"} {
		require.NotContains(t, out, cidr)
	}
}

func TestEgressDockerNets(t *testing.T) {
	users := append(bootTestUsers(), EgressUser{Username: "dave", State: "contained", UID: 1004})
	defs := CanonicalDefaults()
	defs.DockerNets4 = []string{"172.18.0.0/16"}
	defs.DockerNets6 = []string{"fd00:1::/64"}
	live := RenderEgressNFT(users, defs, loopbackTestApps(), allExist)
	boot := RenderEgressBootNFT(users, defs, loopbackTestApps())
	for i, out := range []string{live, boot} {
		checkNoPrivateFallback(t, out)
		require.Contains(t, out, "set docker_nets4 {\n    type ipv4_addr; flags interval; auto-merge;\n    elements = { 172.18.0.0/16 }\n  }")
		require.Contains(t, out, "set docker_nets6 {\n    type ipv6_addr; flags interval; auto-merge;\n    elements = { fd00:1::/64 }\n  }")
		require.Contains(t, out, "counter docker_net_drops {}")
		floor := strings.LastIndex(out, "counter name ssrf_floor_drops drop")
		loopback := strings.Index(out, "@loopback_app_ports")
		require.Positive(t, floor)
		require.Less(t, loopback, strings.Index(out, "vmap @uid_to_chain"))
		matches := []string{"meta skuid >= 1000"}
		require.Less(t, loopback, strings.Index(out, "vmap @cgroup_to_chain"))
		if i == 0 {
			matches = append(matches, `socket cgroupv2 level 2 "jabali.slice/jabali-user.slice"`)
		} else {
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, "docker_nets") {
					require.NotContains(t, line, "socket cgroupv2")
				}
			}
		}
		require.Equal(t, len(matches)*2, strings.Count(out, "counter name docker_net_drops drop"))
		for _, match := range matches {
			for _, dest := range []string{"ip daddr @docker_nets4", "ip6 daddr @docker_nets6"} {
				pos := strings.Index(out, match+" "+dest+" ct state new counter name docker_net_drops drop")
				require.Greater(t, pos, floor)
				require.Less(t, pos, loopback)
			}
		}
	}
}

type dockerNetworkFixture struct {
	ids, subnets, fail, script string
	lists, loads               int
}

func fakeDockerNetworks(t *testing.T) *dockerNetworkFixture {
	t.Helper()
	dir := t.TempDir()
	oldExec, oldPath := execCommandContext, egressDockerNetsPath
	oldReader, oldLookup := egressDockerNetsFn, dockerLookPath
	egressDockerNetsFn = egressDockerNets
	dockerLookPath = func(name string) (string, error) {
		require.Equal(t, "docker", name)
		return "/fake/docker", nil
	}
	egressDockerNetsPath = filepath.Join(dir, "state", "nets.json")
	t.Cleanup(func() {
		execCommandContext, egressDockerNetsPath = oldExec, oldPath
		egressDockerNetsFn, dockerLookPath = oldReader, oldLookup
	})
	f := &dockerNetworkFixture{
		ids:     "aaaa\nbbbb\ncccc\ndddd\n",
		subnets: "172.18.0.1/16 fd00:1::a/64 \n\n\n\n",
		script:  filepath.Join(dir, "refresh.nft"),
	}
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		call := name + " " + strings.Join(args, " ")
		var output string
		switch call {
		case "systemctl is-active --quiet docker":
		case "docker network ls -q":
			output = f.ids
		case "docker network inspect --format {{range .IPAM.Config}}{{.Subnet}} {{end}} aaaa bbbb cccc dddd":
			output = f.subnets
		case "nft list set inet jabali_per_user docker_nets4":
			f.lists++
		case "nft -f -":
			f.loads++
			if f.fail != "nft -f" {
				return exec.CommandContext(ctx, "sh", "-c", `cat > "$1"`, "sh", f.script)
			}
		default:
			t.Fatalf("unexpected command %q", call)
		}
		if f.fail != "" && strings.HasPrefix(call, f.fail) {
			return exec.CommandContext(ctx, "false")
		}
		return exec.CommandContext(ctx, "printf", "%s", output)
	}
	return f
}

func TestDockerNetworkSubnets(t *testing.T) {
	for _, tc := range []struct {
		name, fail, subnets string
		v4, v6              []string
		inactive, wantErr   bool
	}{
		{name: "dual stack", subnets: "172.20.0.2/16 fd00:2::1/64 \n172.18.0.9/16 fd00:1::1/64 172.20.0.0/16 fd00:2::/64 \n\ngarbage\n",
			v4: []string{"172.18.0.0/16", "172.20.0.0/16"}, v6: []string{"fd00:1::/64", "fd00:2::/64"}},
		{name: "bounds", subnets: "0.0.0.0/0 10.0.0.0/7 ::/0 172.18.0.0/16\n\n\n\n", v4: []string{"172.18.0.0/16"}},
		{name: "inactive", fail: "systemctl", inactive: true},
		{name: "missing", inactive: true},
		{name: "list failure", fail: "docker network ls", wantErr: true},
		{name: "inspect failure", fail: "docker network inspect", wantErr: true},
		{name: "malformed listing", wantErr: true},
		{name: "unusable subnets", subnets: "garbage\n\n\n\n", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeDockerNetworks(t)
			f.fail, f.subnets = tc.fail, tc.subnets
			switch tc.name {
			case "missing":
				dockerLookPath = func(string) (string, error) { return "", exec.ErrNotFound }
			case "malformed listing":
				f.ids = "not network ids\n"
			}
			v4, v6, active, err := dockerNetworkSubnets(t.Context())
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, !tc.inactive, active)
			require.Equal(t, tc.v4, v4)
			require.Equal(t, tc.v6, v6)
		})
	}
}

func TestDockerNetworkSubnetCap(t *testing.T) {
	f := fakeDockerNetworks(t)
	var b strings.Builder
	for i := 0; i < 1025; i++ {
		fmt.Fprintf(&b, "172.18.%d.%d/32 fd00::%x/128 ", i/256, i%256, i)
	}
	f.subnets = b.String() + "\n\n\n\n"
	v4, v6, active, err := dockerNetworkSubnets(t.Context())
	require.NoError(t, err)
	require.True(t, active)
	require.Len(t, v4, 1024)
	require.Len(t, v6, 1024)
}

func readEgressFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func TestEgressDockerNetsLastGood(t *testing.T) {
	const stored = `{"v4":["172.18.0.0/16"]}`
	for _, tc := range []struct{ name, fail, file, want4, want6 string }{
		{"inactive", "systemctl", stored, "172.18.0.0/16", ""},
		{"inspect error", "docker network inspect", `{"v4":["172.19.1.1/16","bad"],"v6":["fd00:3::a/64"]}`, "172.19.0.0/16", "fd00:3::/64"},
		{"no file", "docker network ls", "", "", ""},
		{"invalid JSON", "systemctl", stored + "bad", "", ""},
		{"bounds", "systemctl", `{"v4":["0.0.0.0/0"],"v6":["2000::/3"]}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeDockerNetworks(t)
			f.fail = tc.fail
			if tc.file != "" {
				require.NoError(t, os.MkdirAll(filepath.Dir(egressDockerNetsPath), 0755))
				require.NoError(t, os.WriteFile(egressDockerNetsPath, []byte(tc.file), 0600))
			}
			defs := CanonicalDefaults()
			defs.DockerNets4, defs.DockerNets6 = egressDockerNets(t.Context())
			require.Equal(t, tc.want4, strings.Join(defs.DockerNets4, ","))
			require.Equal(t, tc.want6, strings.Join(defs.DockerNets6, ","))
			if tc.want4 != "" {
				require.Contains(t, RenderEgressNFT(nil, defs, nil, noneExist), "elements = { "+tc.want4+" }")
			}
			if tc.file == "" {
				require.NoFileExists(t, egressDockerNetsPath)
			} else {
				require.Equal(t, tc.file, readEgressFile(t, egressDockerNetsPath))
			}
		})
	}
}

func TestEgressDockerNetsStore(t *testing.T) {
	f := fakeDockerNetworks(t)
	egressDockerNets(t.Context())
	require.JSONEq(t, `{"v4":["172.18.0.0/16"],"v6":["fd00:1::/64"]}`, readEgressFile(t, egressDockerNetsPath))
	dir, err := os.Stat(filepath.Dir(egressDockerNetsPath))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0755), dir.Mode().Perm())
	f.subnets = "\n\n\n\n"
	egressDockerNets(t.Context())
	require.JSONEq(t, `{"v4":[],"v6":[]}`, readEgressFile(t, egressDockerNetsPath))
	info, err := os.Stat(egressDockerNetsPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
}

func TestEgressDockerNetsSkipsUnchangedWrite(t *testing.T) {
	fakeDockerNetworks(t)
	egressDockerNets(t.Context())
	// Backdate the file so even a coarse timestamp detects a rewrite.
	before := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(egressDockerNetsPath, before, before))

	egressDockerNets(t.Context())
	info, err := os.Stat(egressDockerNetsPath)
	require.NoError(t, err)
	require.Equal(t, before, info.ModTime())
}

func fakeEgressApply(t *testing.T, failFirst bool) *int {
	t.Helper()
	dir := t.TempDir()
	prev, boot, conf := nftEgressFilePath, nftEgressBootFilePath, egressVsftpdConf
	nftEgressFilePath = filepath.Join(dir, "live.nft")
	nftEgressBootFilePath = filepath.Join(dir, "boot.nft")
	egressVsftpdConf = filepath.Join(dir, "vsftpd.conf")
	t.Cleanup(func() { nftEgressFilePath, nftEgressBootFilePath, egressVsftpdConf = prev, boot, conf })
	calls := 0
	t.Cleanup(swapRunCmd(func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
		require.NoError(t, ctx.Err())
		require.Equal(t, "nft", name)
		require.Equal(t, []string{"-f", nftEgressFilePath}, args)
		calls++
		if failFirst && calls == 1 {
			return nil, nil, errors.New("load failed")
		}
		return nil, nil, nil
	}))
	return &calls
}

func TestEgressApplyWithoutDockerFixture(t *testing.T) {
	calls := fakeEgressApply(t, false)
	oldExec, oldLookup := execCommandContext, dockerLookPath
	t.Cleanup(func() { execCommandContext, dockerLookPath = oldExec, oldLookup })
	dockerLookPath = func(name string) (string, error) {
		t.Fatalf("unexpected lookup without Docker fixture: %s", name)
		return "", exec.ErrNotFound
	}
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		t.Fatalf("unexpected command without Docker fixture: %s %v", name, args)
		return nil
	}
	_, err := userEgressApplyHandler(t.Context(), []byte("{}"))
	require.NoError(t, err)
	require.Equal(t, 1, *calls)
}

func TestEgressDockerNetsTimeout(t *testing.T) {
	fakeDockerNetworks(t)
	calls := fakeEgressApply(t, false)
	const saved = `{"v4":["172.19.0.0/16"]}`
	require.NoError(t, os.MkdirAll(filepath.Dir(egressDockerNetsPath), 0755))
	require.NoError(t, os.WriteFile(egressDockerNetsPath, []byte(saved), 0600))

	oldTimeout := dockerNetsTimeout
	dockerNetsTimeout = 100 * time.Millisecond
	t.Cleanup(func() { dockerNetsTimeout = oldTimeout })
	stub := execCommandContext
	listCalls := 0
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "docker" && strings.Join(args, " ") == "network ls -q" {
			listCalls++
			return exec.CommandContext(ctx, "sleep", "5")
		}
		return stub(ctx, name, args...)
	}
	start := time.Now()
	v4, v6 := egressDockerNets(t.Context())
	require.Less(t, time.Since(start), time.Second)
	require.Equal(t, []string{"172.19.0.0/16"}, v4)
	require.Empty(t, v6)
	require.Equal(t, saved, readEgressFile(t, egressDockerNetsPath))

	_, err := userEgressApplyHandler(t.Context(), []byte("{}"))
	require.NoError(t, err)
	require.Equal(t, 2, listCalls)
	require.Equal(t, 1, *calls)
	require.Contains(t, readEgressFile(t, nftEgressFilePath), "elements = { 172.19.0.0/16 }")
	require.Equal(t, saved, readEgressFile(t, egressDockerNetsPath))
}

func TestDockerNetworkSubnetsServiceTimeout(t *testing.T) {
	fakeDockerNetworks(t)
	oldTimeout := dockerNetsTimeout
	dockerNetsTimeout = 0
	t.Cleanup(func() { dockerNetsTimeout = oldTimeout })
	_, _, _, err := dockerNetworkSubnets(t.Context())
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestEgressApplyDockerNetsFromAgentOnly(t *testing.T) {
	fakeDockerNetworks(t)
	calls := fakeEgressApply(t, false)
	_, err := userEgressApplyHandler(t.Context(), []byte(`{"defaults":{"docker_nets4":["203.0.113.0/24"],"docker_nets6":["2001:db8::/32"]}}`))
	require.NoError(t, err)
	require.Equal(t, 1, *calls)
	for _, path := range []string{nftEgressFilePath, nftEgressBootFilePath} {
		out := readEgressFile(t, path)
		require.Contains(t, out, "elements = { 172.18.0.0/16 }")
		require.Contains(t, out, "elements = { fd00:1::/64 }")
		require.NotContains(t, out, "203.0.113.0/24")
		require.NotContains(t, out, "2001:db8::/32")
	}
}

func TestEgressApplyDockerNetsSaveFailure(t *testing.T) {
	fakeDockerNetworks(t)
	calls := fakeEgressApply(t, false)
	require.NoError(t, os.WriteFile(filepath.Dir(egressDockerNetsPath), []byte("not a directory"), 0600))
	_, err := userEgressApplyHandler(t.Context(), []byte("{}"))
	require.NoError(t, err)
	require.Equal(t, 1, *calls)
	require.Contains(t, readEgressFile(t, nftEgressFilePath), "elements = { 172.18.0.0/16 }")
}

func TestEgressApplyRetriesFailedLoad(t *testing.T) {
	for _, previous := range []string{"old rules\n", ""} {
		t.Run(fmt.Sprintf("existing=%t", previous != ""), func(t *testing.T) {
			fakeDockerNetworks(t)
			calls := fakeEgressApply(t, true)
			if previous != "" {
				require.NoError(t, os.WriteFile(nftEgressFilePath, []byte(previous), 0644))
			}
			_, err := userEgressApplyHandler(t.Context(), []byte("{}"))
			require.ErrorContains(t, err, "load failed")
			if previous != "" {
				require.Equal(t, previous, readEgressFile(t, nftEgressFilePath))
			} else {
				require.NoFileExists(t, nftEgressFilePath)
			}
			_, err = userEgressApplyHandler(t.Context(), []byte("{}"))
			require.NoError(t, err)
			require.Equal(t, 2, *calls)
		})
	}
}

const dockerSetScript = `flush set inet jabali_per_user docker_nets4
flush set inet jabali_per_user docker_nets6
add element inet jabali_per_user docker_nets4 { 172.18.0.0/16 }
add element inet jabali_per_user docker_nets6 { fd00:1::/64 }
`

func TestEgressApplyUnchangedDockerSets(t *testing.T) {
	for _, tc := range []struct {
		name, fail string
		fullLoads  int
		noChange   bool
	}{
		{"sync sets", "", 0, true},
		{"reload on sync failure", "nft -f", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakeDockerNetworks(t)
			f.fail = tc.fail
			calls := fakeEgressApply(t, false)
			defs := CanonicalDefaults()
			defs.DockerNets4 = []string{"172.18.0.0/16"}
			defs.DockerNets6 = []string{"fd00:1::/64"}
			content := RenderEgressNFT(nil, defs, nil, defaultSliceExists)
			require.NoError(t, os.WriteFile(nftEgressFilePath, []byte(content), 0644))

			result, err := userEgressApplyHandler(t.Context(), []byte("{}"))
			require.NoError(t, err)
			require.Equal(t, 1, f.loads, "nft -f - calls")
			require.Equal(t, tc.fullLoads, *calls, "full ruleset loads")
			resp := result.(*userEgressApplyResponse)
			require.True(t, resp.Applied)
			require.Equal(t, tc.noChange, resp.NoChange)
			if tc.fail == "" {
				require.Equal(t, dockerSetScript, readEgressFile(t, f.script))
			}
		})
	}
}

func TestRefreshEgressDockerNets(t *testing.T) {
	f := fakeDockerNetworks(t)
	refreshEgressDockerNets(t.Context())
	require.Equal(t, 1, f.loads)
	require.Equal(t, dockerSetScript, readEgressFile(t, f.script))

	f.fail = "nft list"
	refreshEgressDockerNets(t.Context())
	require.Equal(t, 2, f.lists)
	require.Equal(t, 1, f.loads)
	f.fail = "nft -f"
	refreshEgressDockerNets(t.Context())
	require.Equal(t, 2, f.loads)

	f.fail = ""
	f.ids = ""
	refreshEgressDockerNets(t.Context())
	require.Equal(t, `flush set inet jabali_per_user docker_nets4
flush set inet jabali_per_user docker_nets6
`, readEgressFile(t, f.script))
}
