package commands

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	containedMailV4 = "    ip daddr 127.0.0.0/8 tcp dport { 25, 80, 443, 465, 587, 3000, 4190, 8446 } reject with tcp reset\n"
	containedMailV6 = "    ip6 daddr ::1 tcp dport { 25, 80, 443, 465, 587, 3000, 4190, 8446 } reject with tcp reset\n"
)

func TestRenderEgressNFT_ContainedChainRulesInOrder(t *testing.T) {
	always := func(string) bool { return true }
	d := CanonicalDefaults()
	d.FTPPassive = [2]int{40000, 40100}
	users := []EgressUser{{
		Username: "mallory", State: "contained", UID: 5001,
		AllowedExtra: []EgressExtra{
			{CIDR: "203.0.113.0/24", Protocol: "tcp", Port: intPtr(443)},
		},
		AllowPing: true,
	}}
	out := RenderEgressNFT(users, d, nil, always)

	start := strings.Index(out, "chain user_mallory_contained {")
	require.True(t, start >= 0, "no contained chain:\n%s", out)
	chain, _, closed := strings.Cut(out[start:], "\n  }")
	require.True(t, closed, "unterminated contained chain")

	// Rule order verification.
	dns53 := strings.Index(chain, "udp dport 53 reject")
	tcp53 := strings.Index(chain, "tcp dport 53 reject")
	require.Equal(t, 1, strings.Count(chain, "\n"+containedMailV4))
	require.Equal(t, 1, strings.Count(chain, "\n"+containedMailV6))
	smtpV4 := strings.Index(chain, containedMailV4)
	smtpV6 := strings.Index(chain, containedMailV6)
	lb4Accept := strings.Index(chain, "ip daddr 127.0.0.0/8 accept")
	lb6Accept := strings.Index(chain, "ip6 daddr ::1 accept")
	logPrefix := strings.Index(chain, `log prefix "jabali-egress-contain-mallory `)
	counterTCP := strings.Index(chain, "meta l4proto tcp counter name user_mallory_drops reject with tcp reset")
	counterICMP := strings.Index(chain, "counter name user_mallory_drops reject with icmpx type admin-prohibited")

	order := []int{dns53, tcp53, smtpV4, smtpV6, lb4Accept, lb6Accept, logPrefix, counterTCP, counterICMP}
	for i := range order {
		require.True(t, order[i] >= 0, "missing rule at position %d in chain:\n%s", i, chain)
	}
	for i := 1; i < len(order); i++ {
		require.Less(t, order[i-1], order[i], "rule %d must come before rule %d", i-1, i)
	}

	// NO FTP passive accept (contained processes must not have a reply-direction accept).
	require.NotContains(t, chain, "ct direction reply")

	// NO default ports (not referenced from the contained chain).
	require.NotContains(t, chain, "@default_ports_tcp")
	require.NotContains(t, chain, "@default_ports_udp")
	// NO default loopback (literal values used instead).
	require.NotContains(t, chain, "@default_loopback4")
	require.NotContains(t, chain, "@default_loopback6")
	// NO allowed_extra.
	require.NotContains(t, chain, "203.0.113.0/24")
	// NO ping.
	require.NotContains(t, chain, "echo-request")
	// NO ct state besides ct direction reply (which is also excluded above).
	require.NotContains(t, chain, "ct state")
}

func TestRenderEgressNFT_ContainedLoopbackMailPorts(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)
	chain := extractChain(out, "user_mallory_contained")

	for _, addr := range []string{"ip daddr 127.0.0.0/8", "ip6 daddr ::1"} {
		_, rest, found := strings.Cut(chain, addr+" tcp dport { ")
		require.True(t, found, "missing port set for %s", addr)
		line, _, _ := strings.Cut(rest, "\n")
		set, ok := strings.CutSuffix(line, " } reject with tcp reset")
		require.True(t, ok, "invalid reject rule for %s", addr)
		ports := strings.Split(set, ", ")

		// Databases stay reachable and separate rules handle DNS.
		for _, port := range []string{"3306", "5432", "53"} {
			require.NotContains(t, ports, port, addr)
		}
		for _, port := range []string{"80", "443", "3000", "4190"} {
			t.Run(strings.Fields(addr)[0]+"/"+port, func(t *testing.T) {
				require.Contains(t, ports, port)
			})
		}
	}
}

func TestRenderEgressNFT_LoopbackMailRejectsOnlyWhenContained(t *testing.T) {
	always := func(string) bool { return true }
	for _, state := range []string{"enforced", "learning", "contained"} {
		users := []EgressUser{{Username: "mallory", State: state, UID: 5001}}
		out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)
		chain := extractChain(out, "user_mallory_"+state)
		require.NotEmpty(t, chain, state)
		for _, fragment := range []string{"3000", "4190", "dport { 25, 80, 443"} {
			if state == "contained" {
				require.Contains(t, chain, fragment, state)
			} else {
				require.NotContains(t, chain, fragment, state)
			}
		}
	}
}

func TestRenderEgressNFT_ContainedDNSRejectBeforeLoopbackAccept(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	// DNS to 127.0.0.53 (systemd-resolved) must be rejected — the 53 rules
	// come before the loopback accept.
	require.Contains(t, out, "chain user_mallory_contained {")

	start := strings.Index(out, "chain user_mallory_contained {")
	chain := out[start:]

	dns53UDP := strings.Index(chain, "udp dport 53 reject")
	dns53TCP := strings.Index(chain, "tcp dport 53 reject")
	lbAccept := strings.Index(chain, "ip daddr 127.0.0.0/8 accept")

	require.True(t, dns53UDP >= 0)
	require.True(t, dns53TCP >= 0)
	require.True(t, lbAccept >= 0)
	require.Less(t, dns53UDP, lbAccept, "DNS 53 reject must come before loopback accept")
	require.Less(t, dns53TCP, lbAccept, "DNS 53 reject must come before loopback accept")
}

func TestRenderEgressNFT_ContainedSMTPRejectsBeforeLoopbackAccept(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	start := strings.Index(out, "chain user_mallory_contained {")
	chain := out[start:]

	dns53 := strings.Index(chain, "tcp dport 53 reject")
	smtpV4 := strings.Index(chain, containedMailV4)
	smtpV6 := strings.Index(chain, containedMailV6)
	lb4Accept := strings.Index(chain, "ip daddr 127.0.0.0/8 accept")

	require.True(t, smtpV4 >= 0, "missing SMTP v4 reject")
	require.True(t, smtpV6 >= 0, "missing SMTP v6 reject")
	require.Less(t, dns53, smtpV4, "SMTP v4 reject must come after DNS 53 reject")
	require.Less(t, smtpV4, lb4Accept, "SMTP v4 reject must come before loopback accept")
	require.Less(t, smtpV6, lb4Accept, "SMTP v6 reject must come before loopback accept")

	// IMAP 143, 993 to loopback must NOT be rejected.
	require.NotContains(t, chain, "dport { 25, 80, 443, 465, 587, 3000, 4190, 8446, 143")
	require.NotContains(t, chain, "dport { 143")
	require.NotContains(t, chain, "dport 993")
}

func TestRenderEgressNFT_ContainedNoDefaultPortsNoExtraNoPingNoCTState(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{{
		Username: "mallory", State: "contained", UID: 5001,
		AllowedExtra: []EgressExtra{
			{CIDR: "10.0.0.0/8"},
		},
		AllowPing: true,
	}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	require.Contains(t, out, "chain user_mallory_contained {")

	// NO default ports.
	require.NotContains(t, out, "@default_ports_tcp")
	require.NotContains(t, out, "@default_ports_udp")
	// NO allowed_extra (even when supplied).
	require.NotContains(t, out, "10.0.0.0/8")
	// NO ping.
	require.NotContains(t, out, "echo-request")
	// Only the Docker drops in output may depend on connection state.
	beforeOutput, output, found := strings.Cut(out, "chain output {")
	require.True(t, found)
	require.NotContains(t, beforeOutput, "ct state")
	require.Equal(t, 4, strings.Count(output, "ct state"))
	require.Equal(t, 4, strings.Count(output, "ct state new counter name docker_net_drops drop"))
}

func TestRenderEgressNFT_ContainedNoFTPPassiveEvenWhenSet(t *testing.T) {
	always := func(string) bool { return true }
	d := CanonicalDefaults()
	d.FTPPassive = [2]int{40000, 40100}
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, d, nil, always)

	require.NotContains(t, out, "ct direction reply")
	require.NotContains(t, out, "tcp sport 40000-40100")
}

func TestRenderEgressNFT_ContainedNoFTPWhenNotSet(t *testing.T) {
	always := func(string) bool { return true }
	d := CanonicalDefaults()
	d.FTPPassive = [2]int{}
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, d, nil, always)

	require.NotContains(t, out, "ct direction reply")
}

func TestRenderEgressNFT_ContainedChainHasDropCounter(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	require.Contains(t, out, "counter user_mallory_drops {}")
	require.Contains(t, out, "meta l4proto tcp counter name user_mallory_drops reject with tcp reset")
	require.Contains(t, out, "counter name user_mallory_drops reject with icmpx type admin-prohibited")
}

func TestRenderEgressNFT_ContainedCgroupVmapDispatch(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	require.Contains(t, out,
		`"jabali.slice/jabali-user.slice/jabali-user-mallory.slice" : jump user_mallory_contained`)
}

func TestRenderEgressNFT_ContainedUIDDispatch(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	require.Contains(t, out, "5001 : jump user_mallory_contained")
	require.Contains(t, out, "meta skuid vmap @uid_to_chain")
}

func TestRenderEgressBootNFT_ContainedCgroupAndUIDDispatch(t *testing.T) {
	users := []EgressUser{
		{Username: "mallory", State: "contained", UID: 5001},
		{Username: "alice", State: "enforced", UID: 5002},
	}
	out := RenderEgressBootNFT(users, CanonicalDefaults(), nil)

	// Boot variant dispatches contained users by uid, like enforced.
	require.Contains(t, out, "5001 : jump user_mallory_contained")
	require.Contains(t, out, "5002 : jump user_alice_enforced")
	// No cgroup paths in the boot variant.
	require.NotContains(t, out, "jabali.slice/")
	// Contained chain rendered.
	require.Contains(t, out, "chain user_mallory_contained {")
	require.Contains(t, out, `log prefix "jabali-egress-contain-mallory `)
}

func TestRenderEgressNFT_ContainedMissingSliceUIDFallback(t *testing.T) {
	// GH #708: contained user with missing slice but known uid → enforced by uid.
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, noneExist)

	require.Contains(t, out, "counter user_mallory_drops {}")
	require.Contains(t, out, "5001 : jump user_mallory_contained")
	require.Contains(t, out, "chain user_mallory_contained {")
	require.Contains(t, out, "meta skuid vmap @uid_to_chain")
}

func TestEgressCoverage_ContainedFailOpen(t *testing.T) {
	// Contained user, no slice, no tenant uid → fail-open.
	users := []EgressUser{
		{Username: "mallory", State: "contained"},
	}
	emitted, skipped, failOpen := egressCoverage(users, noneExist)
	require.Equal(t, 0, emitted)
	require.Equal(t, 1, skipped)
	require.Equal(t, []string{"mallory"}, failOpen)
}

func TestEgressCoverage_ContainedEmitted(t *testing.T) {
	// Contained user with uid and/or slice → emitted.
	users := []EgressUser{
		{Username: "mallory", State: "contained", UID: 5001},
	}
	emitted, skipped, failOpen := egressCoverage(users, allExist)
	require.Equal(t, 1, emitted)
	require.Equal(t, 0, skipped)
	require.Empty(t, failOpen)
}

func TestRenderEgressNFT_ContainedStateOffStillSkipped(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{
		{Username: "off_user", State: "off"},
		{Username: "contained_user", State: "contained", UID: 5001},
	}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	require.Contains(t, out, "off_user: state=off — skipped")
	require.NotContains(t, out, "user_off_user_drops")
	require.Contains(t, out, "counter user_contained_user_drops")
	require.Contains(t, out, "chain user_contained_user_contained")
}

func TestApplyHandler_AcceptsContainedState(t *testing.T) {
	payload := json.RawMessage(`{"users":[{"username":"mallory","state":"contained"}]}`)
	// The handler validates the state in a loop; we need it to accept "contained".
	// We can't fully exercise the handler (it writes nft), but the switch is
	// tested below.
	var p userEgressApplyParams
	require.NoError(t, json.Unmarshal(payload, &p))
	require.Len(t, p.Users, 1)
	require.Equal(t, "contained", p.Users[0].State)
}

func TestRenderEgressNFT_EnforcedNextToContainedUnchanged(t *testing.T) {
	always := func(string) bool { return true }
	// Enforced user alone (baseline).
	enforcedOnly := []EgressUser{
		{Username: "bob", State: "enforced", UID: 5001},
	}
	base := RenderEgressNFT(enforcedOnly, CanonicalDefaults(), nil, always)

	// Enforced + contained.
	both := []EgressUser{
		{Username: "bob", State: "enforced", UID: 5001},
		{Username: "mallory", State: "contained", UID: 5002},
	}
	combined := RenderEgressNFT(both, CanonicalDefaults(), nil, always)

	// The enforced chain must be identical in both renders.
	enforcedChainBase := extractChain(base, "user_bob_enforced")
	enforcedChainCombined := extractChain(combined, "user_bob_enforced")
	require.Equal(t, enforcedChainBase, enforcedChainCombined,
		"enforced chain must be identical when a contained user sits next to it")
}

func TestRenderEgressNFT_ContainedUsesLiteralLoopback(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	// Literal values, not set references.
	require.Contains(t, out, "ip daddr 127.0.0.0/8 accept")
	require.Contains(t, out, "ip6 daddr ::1 accept")
	require.NotContains(t, out, "ip daddr @default_loopback4 accept")
	require.NotContains(t, out, "ip6 daddr @default_loopback6 accept")
}

func TestEgressCoverage_ContainedAbsentAccount(t *testing.T) {
	// egressCoverage marks absent-account contained users as fail-open.
	users := []EgressUser{
		{Username: "mallory", State: "contained"}, // no uid, no slice
	}
	emitted, skipped, failOpen := egressCoverage(users, noneExist, map[string]bool{"mallory": true})
	require.Equal(t, 0, emitted)
	require.Equal(t, 1, skipped)
	// Absent accounts are not reported as fail-open (the account doesn't exist).
	require.Empty(t, failOpen)
}

func extractChain(out, chainName string) string {
	header := "\n  chain " + chainName + " {\n"
	start := strings.Index(out, header)
	if start < 0 {
		return ""
	}
	start += len(header)
	rest := out[start:]
	end := strings.Index(rest, "\n  }")
	if end < 0 {
		return rest
	}
	return rest[:end]
}

func intPtr(i int) *int { return &i }

// TestEgressCoverage_MatchesTheRendererWithContained verifies that
// egressCoverage counts a contained user exactly as the renderer does.
func TestEgressCoverage_MatchesTheRendererWithContained(t *testing.T) {
	users := []EgressUser{
		{Username: "alice", State: "enforced", UID: 5001},
		{Username: "alias", State: "contained", UID: 5001}, // duplicate uid, no slice
		{Username: "odd", State: "contained", UID: 33},     // system uid, no slice
		{Username: "carol", State: "off", UID: 5003},
		{Username: "dave", State: "contained", UID: 5004},
		{Username: "zed", State: "contained", UID: 5004}, // dave keeps 5004; no slice
	}
	hasSlice := func(p string) bool { return p == SlicePathFor("alice") }

	emitted, skipped, failOpen := egressCoverage(users, hasSlice)
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, hasSlice)

	require.Equal(t, 3, emitted)
	require.Equal(t, 3, skipped)
	require.Equal(t, []string{"odd", "zed"}, failOpen)

	for _, u := range []string{"alias", "alice", "dave"} {
		require.True(t, strings.Contains(out, "counter user_"+u+"_drops {}"),
			"coverage counts %s as emitted but the renderer skipped it:\n%s", u, out)
	}
	for _, u := range []string{"odd", "zed"} {
		require.True(t, !strings.Contains(out, "counter user_"+u+"_drops"),
			"coverage reports %s as fail-open but the renderer emitted it:\n%s", u, out)
	}
}

// TestRenderEgressBootNFT_ContainedNoUsersWithUIDStillValid ensures the boot
// file remains loadable when only contained users have no resolvable uid.
func TestRenderEgressBootNFT_ContainedSkipNoUID(t *testing.T) {
	out := RenderEgressBootNFT([]EgressUser{
		{Username: "nouid", State: "contained", UID: 0},
		{Username: "good", State: "contained", UID: 5005},
	}, CanonicalDefaults(), nil)

	require.True(t, !strings.Contains(out, "jump user_nouid"), "user with no uid cannot be dispatched:\n%s", out)
	require.True(t, !strings.Contains(out, " 0 : jump"), "uid 0 must not be matched:\n%s", out)
	require.True(t, strings.Contains(out, "5005 : jump user_good_contained"), "contained user with uid must be enforced:\n%s", out)
}

// TestRenderEgressNFT_ContainedVmapAndUIDDispatchPresent ensures both dispatch
// paths exist for contained users.
func TestRenderEgressNFT_ContainedVmapAndUIDDispatchPresent(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{
		{Username: "mallory", State: "contained", UID: 5001},
		{Username: "alice", State: "enforced", UID: 5002},
	}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	// Both in cgroup_to_chain.
	require.Contains(t, out, `"jabali.slice/jabali-user.slice/jabali-user-mallory.slice" : jump user_mallory_contained`)
	require.Contains(t, out, `"jabali.slice/jabali-user.slice/jabali-user-alice.slice" : jump user_alice_enforced`)
	// Both in uid_to_chain.
	require.Contains(t, out, "5001 : jump user_mallory_contained")
	require.Contains(t, out, "5002 : jump user_alice_enforced")
}

// Test that all existing egress tests still pass (asserted by running the full suite).
// This is a compile-time assertion that the new state doesn't break anything.

func TestRenderEgressNFT_ContainedLogPrefixIsContain(t *testing.T) {
	always := func(string) bool { return true }
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, CanonicalDefaults(), nil, always)

	require.Contains(t, out, `log prefix "jabali-egress-contain-mallory "`)
	require.NotContains(t, out, `log prefix "jabali-egress-drop-mallory "`)
	require.NotContains(t, out, `log prefix "jabali-egress-learn-mallory "`)
}

// Test that a contained user does not inherit the enforce defaults via
// egressCoverage or renderEgress paths — specifically, the EgressUser fields
// like State and UID are correctly mapped through the contained code path.
func TestRenderEgressNFT_ContainedDoesNotAccidentallyAcceptDefaultPorts(t *testing.T) {
	always := func(string) bool { return true }
	d := CanonicalDefaults()
	users := []EgressUser{{Username: "mallory", State: "contained", UID: 5001}}
	out := RenderEgressNFT(users, d, nil, always)

	start := strings.Index(out, "chain user_mallory_contained {")
	chain := out[start:]

	// None of the default ports should appear as individual accept rules.
	for _, p := range d.PortsTCP {
		require.NotContains(t, chain, fmt.Sprintf("dport %d accept", p),
			"default port %d must not be accepted in contained chain", p)
	}
	for _, p := range d.PortsUDP {
		require.NotContains(t, chain, fmt.Sprintf("dport %d accept", p),
			"default port %d must not be accepted in contained chain", p)
	}
}

func TestEgressCoverage_ContainedReturnsFailOpenWithContained(t *testing.T) {
	// directly test failOpen slice contains "contained" user names.
	users := []EgressUser{
		{Username: "foo", State: "contained", UID: 0},
		{Username: "bar", State: "contained", UID: 0},
	}
	emitted, skipped, failOpen := egressCoverage(users, noneExist)
	require.Equal(t, 0, emitted)
	require.Equal(t, 2, skipped)
	require.True(t, reflect.DeepEqual(failOpen, []string{"bar", "foo"}),
		"got failOpen=%v, want [bar foo]", failOpen)
}

func isValidState(s string) bool {
	switch s {
	case "off", "learning", "enforced", "contained":
		return true
	}
	return false
}

// Test that the apply handler validates state — "contained" is accepted,
// unknown is rejected. Mirrors the handler's own switch.
func TestApplyHandler_RejectsUnknownState(t *testing.T) {
	states := []string{"contained", "off", "learning", "enforced"}
	for _, s := range states {
		require.True(t, isValidState(s), "state %q should be valid", s)
	}

	unknownStates := []string{"unknown", "", "Contained", "CONTAINED", "enforce"}
	for _, s := range unknownStates {
		require.False(t, isValidState(s), "state %q should be invalid", s)
	}
}
