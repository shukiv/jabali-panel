package commands

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"
)

// EgressUser is one user-policy snapshot consumed by the renderer.
// Username drives the slice path AND the chain/counter names; State
// selects which chain (enforced/learning) is jumped to from the vmap.
// Off-state users get NO entry — the slice falls through to default
// accept outside this table.
//
// AllowedExtra entries are pre-validated by the panel-api layer; we
// emit them verbatim into the chain. The agent does not re-validate
// CIDRs or ports here — defence-in-depth lives in the API handler.
type EgressUser struct {
	Username string
	State    string // "off" | "learning" | "enforced" | "contained"
	// UID is the OS uid. The output chain dispatches the user by `meta skuid`
	// as well as by cgroup, so a tenant process OUTSIDE its slice — an SSH
	// shell, which logind places in user-<uid>.slice/session-N.scope — still
	// goes through the user's chain and the SSRF floor. It is also what keeps
	// a user whose slice is missing enforced (GH #708). 0 = unknown; a uid
	// below minTenantUID is never matched (see tenantUID).
	UID          int
	AllowedExtra []EgressExtra
	// AllowPing (GH #1798) allows outbound ICMP/ICMPv6 echo-request (ping)
	// from this user's chain. Scoped to echo-request only — not the whole
	// ICMP protocol — so error/redirect messages stay blocked.
	AllowPing bool
}

// EgressExtra is one allowed-destination override for a user. Port +
// Protocol are optional. Comment is for the human auditor only and is
// emitted as an `# inline comment` on the rule.
type EgressExtra struct {
	CIDR     string
	Port     *int
	Protocol string // "tcp" or "udp"; "" defaults to "tcp"
	Comment  string
}

// EgressDefaults captures the global default allowlist (M34 Step 6 will
// surface this as server_settings columns; Step 2 hard-codes the
// canonical set in the renderer call site).
type EgressDefaults struct {
	Loopback4 []string // CIDRs
	Loopback6 []string // CIDRs
	PortsTCP  []int
	PortsUDP  []int
	// FTPPassive is vsftpd's passive data port range ({0, 0}: none). A
	// vsftpd session runs as the FTP user, so its passive data socket is the
	// user's: the listing and file data it sends back to the client's
	// ephemeral port passed through the user's chain and were dropped
	// (GH #2650). Only reply-direction packets from this range are accepted,
	// never a connection the user opens.
	FTPPassive [2]int
	// The agent discovers these on the host. No panel default can set them.
	DockerNets4, DockerNets6 []string
}

// CanonicalDefaults returns the safe-by-default allowlist. Removing any
// of these would silently break the typical LAMP workload (memory pin
// in plans/m34: loopback for MariaDB/Redis socket DSN drift, :443 for
// wp-cron/Composer/apt, :587/:465/:25 for mail() submission, and
// :993/:995/:143/:110 for apps that FETCH external mailboxes over IMAP/POP
// (e.g. ITFlow's mail parser — GH #336).
func CanonicalDefaults() EgressDefaults {
	// GH #702: TRUE loopback ONLY. RFC1918 (10/8, 172.16/12, 192.168/16) and
	// IPv6 ULA/link-local (fc00::/7, fe80::/10) were previously accepted here to
	// ALL ports, which let a compromised tenant reach the host LAN + other
	// tenants' docker networks + internal services on any port (lateral
	// movement / SSRF). MariaDB/Redis are unix sockets (not egress-controlled),
	// so loopback covers the LAMP DSN case; web/mail/dns to private hosts still
	// works via the port allowlist below. Private-net access on other ports is
	// now an explicit per-user allowlist entry, not a blanket default.
	return EgressDefaults{
		Loopback4: []string{"127.0.0.0/8"},
		Loopback6: []string{"::1/128"},
		PortsTCP:  []int{53, 80, 443, 587, 465, 25, 993, 995, 143, 110},
		PortsUDP:  []int{53},
	}
}

// RenderEgressNFT produces the deterministic /etc/nftables.d/jabali-per-user-egress.nft
// content from the in-memory snapshot. Output is sorted by username so
// the file is reproducible across reconciler ticks (idempotent file-
// hash check by callers).
//
// Cgroup path matches the M18 slice topology (verified on test VM
// 2026-04-29): jabali.slice/jabali-user.slice/jabali-user-<USERNAME>.slice
// at depth 3 of /sys/fs/cgroup. nftables `socket cgroupv2 level 3` is
// the matcher, with vmap dispatch keyed on the full cgroup path.
//
// Users whose slice does not exist on disk (existsFn returns false) are
// skipped with a comment marker; nft would otherwise reject the file
// at parse time because the kernel verifies cgroupv2 paths exist on
// the host before accepting the element.
func RenderEgressNFT(users []EgressUser, defaults EgressDefaults, apps []LoopbackAppPort, existsFn func(slicePath string) bool) string {
	return renderEgress(users, defaults, apps, existsFn, false)
}

// RenderEgressBootNFT produces a variant containing no cgroupv2 path
// references at all, for the boot unit to load before any tenant process has
// started.
//
// The boot unit used to replay the main file, which cannot work on a host that
// has tenants. nftables resolves a cgroupv2 path to an inode when the rule is
// loaded, and at boot jabali.slice/jabali-user.slice does not exist yet — no
// tenant process has run. `nft -f` applies a file as one transaction, so a
// single unresolvable path discards the ENTIRE ruleset, not just that line.
// Verified on a live host: a probe file with one good rule and one bad cgroup
// path left the table non-existent afterwards.
//
// The result was that the unit written to close the no-filter window between
// boot and the first reconciler tick instead guaranteed the window stayed
// open, on every reboot, for every enforced user — the opposite of its stated
// purpose, and silent apart from one failed unit.
//
// Passing an always-false existsFn is what makes this work rather than a
// separate code path: every user is then dispatched by uid only (`meta skuid`),
// which is exactly the dispatch that does not need a slice.
//
// Coverage note: the SSRF floor here is scoped by uid instead of by the tenant
// parent slice, so it covers every user in the payload rather than literally
// every tenant process. That is narrower than the steady-state floor and
// strictly wider than what the boot unit achieved before, which was nothing.
func RenderEgressBootNFT(users []EgressUser, defaults EgressDefaults, apps []LoopbackAppPort) string {
	return renderEgress(users, defaults, apps, func(string) bool { return false }, true)
}

// LoopbackAppPort is one loopback TCP port allocated to an app (a Python app,
// a Docker app's published port or a reverse-proxy target). UID is the owning
// account's uid, or 0 when no hosting account owns the port (an admin Docker
// app).
//
// Slice is set for a Python app only: the owner's slice, in which the app's
// unit always runs. SliceIno is the inode of that slice's cgroup directory,
// written into the file next to the rule so a recreated slice changes the
// content and the next apply reloads the rule.
type LoopbackAppPort struct {
	Port     int
	UID      int
	Slice    string
	SliceIno uint64
}

// loopbackAppSets returns the elements of the loopback_app_ports and
// loopback_app_owners sets: the distinct ports, sorted, and the distinct
// "uid . port" pairs of tenant owners, sorted. A duplicate element would make
// nft reject the whole file.
func loopbackAppSets(apps []LoopbackAppPort) (ports []int, owners []string) {
	seenPort := map[int]bool{}
	type pair struct{ uid, port int }
	seenPair := map[pair]bool{}
	var pairs []pair
	for _, a := range apps {
		if a.Port < 1 || a.Port > 65535 {
			continue
		}
		if !seenPort[a.Port] {
			seenPort[a.Port] = true
			ports = append(ports, a.Port)
		}
		pr := pair{a.UID, a.Port}
		if tenantUID(a.UID) && !seenPair[pr] {
			seenPair[pr] = true
			pairs = append(pairs, pr)
		}
	}
	sort.Ints(ports)
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].uid != pairs[j].uid {
			return pairs[i].uid < pairs[j].uid
		}
		return pairs[i].port < pairs[j].port
	})
	for _, pr := range pairs {
		owners = append(owners, fmt.Sprintf("%d . %d", pr.uid, pr.port))
	}
	return ports, owners
}

func renderEgress(users []EgressUser, defaults EgressDefaults, apps []LoopbackAppPort, existsFn func(slicePath string) bool, bootSafe bool) string {
	if existsFn == nil {
		existsFn = defaultSliceExists
	}

	sorted := make([]EgressUser, len(users))
	copy(sorted, users)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Username < sorted[j].Username })

	var b strings.Builder
	b.WriteString("# Generated by jabali (panel-agent) — do not edit.\n")
	b.WriteString("# Source of truth: user_egress_policies. Reload via:\n")
	if bootSafe {
		b.WriteString("#   nft -f " + nftEgressBootFilePath + "\n")
		b.WriteString("# Boot-time variant: dispatches by uid, never by cgroup path, because\n")
		b.WriteString("# no tenant slice exists yet at boot and nft rejects the whole file if\n")
		b.WriteString("# it names a cgroup path that is not present. Replaced by the cgroup\n")
		b.WriteString("# ruleset on the first reconciler tick.\n\n")
	} else {
		b.WriteString("#   nft -f " + nftEgressFilePath + "\n\n")
	}

	// Atomic replace: `add` makes the table exist so the `delete` never
	// errors on first load, then `delete` removes the prior definition, all
	// in the SAME `nft -f` transaction. Without this, re-loading the file
	// (every reconcile tick) APPENDS the chain's rules instead of replacing
	// them — chain `output` accumulated a duplicate `vmap` line on every
	// reload (latent since M34), which silently reordered the GH #401 SSRF
	// floor after the per-user dispatch.
	b.WriteString("add table inet jabali_per_user\n")
	b.WriteString("delete table inet jabali_per_user\n\n")

	b.WriteString("table inet jabali_per_user {\n")

	// Default sets — referenced from every per-user chain.
	if len(defaults.Loopback4) > 0 {
		b.WriteString("  set default_loopback4 {\n")
		b.WriteString("    type ipv4_addr; flags interval;\n")
		fmt.Fprintf(&b, "    elements = { %s }\n", strings.Join(defaults.Loopback4, ", "))
		b.WriteString("  }\n")
	}
	if len(defaults.Loopback6) > 0 {
		b.WriteString("  set default_loopback6 {\n")
		b.WriteString("    type ipv6_addr; flags interval;\n")
		fmt.Fprintf(&b, "    elements = { %s }\n", strings.Join(defaults.Loopback6, ", "))
		b.WriteString("  }\n")
	}
	if len(defaults.PortsTCP) > 0 {
		b.WriteString("  set default_ports_tcp {\n")
		b.WriteString("    type inet_service;\n")
		fmt.Fprintf(&b, "    elements = { %s }\n", joinInts(defaults.PortsTCP, ", "))
		b.WriteString("  }\n")
	}
	if len(defaults.PortsUDP) > 0 {
		b.WriteString("  set default_ports_udp {\n")
		b.WriteString("    type inet_service;\n")
		fmt.Fprintf(&b, "    elements = { %s }\n", joinInts(defaults.PortsUDP, ", "))
		b.WriteString("  }\n")
	}

	// Declare even empty sets so compose can refresh them in place.
	for _, set := range []struct {
		name, addrType string
		nets           []string
	}{
		{"docker_nets4", "ipv4_addr", defaults.DockerNets4},
		{"docker_nets6", "ipv6_addr", defaults.DockerNets6},
	} {
		fmt.Fprintf(&b, "  set %s {\n    type %s; flags interval; auto-merge;\n", set.name, set.addrType)
		if len(set.nets) > 0 {
			fmt.Fprintf(&b, "    elements = { %s }\n", strings.Join(set.nets, ", "))
		}
		b.WriteString("  }\n")
	}
	b.WriteString("\n  counter docker_net_drops {}\n")

	// The SSRF floor is also scoped by uid, for every user including
	// state=off: the floor holds regardless of egress enrollment (GH #401),
	// as the slice-scoped floor already does. Collected up front because the
	// counter declaration below has to agree with what the output chain will
	// reference.
	floorUIDs := tenantUIDs(sorted)
	hasTenantSlice := !bootSafe && existsFn(tenantParentSlice)

	// Always-on SSRF floor counter (GH #401). Declared only when the floor
	// rules themselves will be emitted, so the counter is never referenced
	// without being declared (and never declared without being referenced,
	// which would show up as a permanently-zero counter).
	if len(floorUIDs) > 0 || hasTenantSlice {
		b.WriteString("\n  counter ssrf_floor_drops {}\n")
	}

	// Per-user counters + chains. Skip off-state and missing-slice users.
	type rendered struct {
		username string
		state    string
	}
	var emitted []rendered
	type uidRendered struct {
		username, state string
		uid             int
	}
	var byUID []uidRendered
	seenUID := map[int]string{}

	for _, u := range sorted {
		if u.State == "off" {
			fmt.Fprintf(&b, "\n  # %s: state=off — skipped (falls through to default accept)\n", u.Username)
			continue
		}
		slicePath := SlicePathFor(u.Username)
		sliceMissing := !existsFn(slicePath)
		// Two users resolving to one uid would put a duplicate key in
		// uid_to_chain, and nft rejects the whole file for it — egress
		// enforcement gone box-wide. The first user (by name) keeps the uid.
		uidOK := tenantUID(u.UID) && seenUID[u.UID] == ""
		if tenantUID(u.UID) && !uidOK {
			fmt.Fprintf(&b, "\n  # %s: uid %d already dispatched to %s — not matched by uid\n", u.Username, u.UID, seenUID[u.UID])
		}
		if sliceMissing && !uidOK {
			// Can't cgroup-match (no slice) AND can't match by uid.
			// Surfaced by the apply handler's users_fail_open; skip here.
			fmt.Fprintf(&b, "\n  # %s: slice %s missing + no uid — skipped\n", u.Username, slicePath)
			continue
		}
		fmt.Fprintf(&b, "\n  counter user_%s_drops {}\n", u.Username)
		writeUserChain(&b, u, defaults)
		if sliceMissing {
			// GH #708: a missing cgroup slice no longer means their traffic
			// falls through to accept; the uid dispatch below still catches it.
			fmt.Fprintf(&b, "  # %s: slice missing — enforcing by uid %d only (GH #708)\n", u.Username, u.UID)
		} else {
			emitted = append(emitted, rendered{u.Username, u.State})
		}
		if uidOK {
			// Every user is dispatched by uid too, not only on a missing
			// slice: an SSH shell runs outside the slice and would otherwise
			// fall through to the policy accept. The chain is identical; only
			// the dispatch differs (skuid vs cgroup).
			seenUID[u.UID] = u.Username
			byUID = append(byUID, uidRendered{u.Username, u.State, u.UID})
		}
	}

	// vmap dispatch by cgroup path (level 3). Empty if no users emitted —
	// then the chain still exists but matches nothing, falling through
	// to the policy accept.
	b.WriteString("\n  map cgroup_to_chain {\n")
	b.WriteString("    type cgroupsv2 : verdict\n")
	if len(emitted) > 0 {
		b.WriteString("    elements = {\n")
		for i, r := range emitted {
			sep := ","
			if i == len(emitted)-1 {
				sep = ""
			}
			fmt.Fprintf(&b, "      \"%s\" : jump user_%s_%s%s\n",
				SlicePathFor(r.username), r.username, r.state, sep)
		}
		b.WriteString("    }\n")
	}
	b.WriteString("  }\n")

	// uid dispatch, keyed on the socket owner. A map, like cgroup_to_chain:
	// every packet that no slice matched — root, nginx, MariaDB — takes one
	// lookup here instead of walking one rule per tenant.
	if len(byUID) > 0 {
		b.WriteString("\n  map uid_to_chain {\n")
		b.WriteString("    type uid : verdict\n")
		b.WriteString("    elements = {\n")
		for i, r := range byUID {
			sep := ","
			if i == len(byUID)-1 {
				sep = ""
			}
			fmt.Fprintf(&b, "      %d : jump user_%s_%s%s\n", r.uid, r.username, r.state, sep)
		}
		b.WriteString("    }\n")
		b.WriteString("  }\n")
	}
	if len(floorUIDs) > 0 {
		b.WriteString("\n  set tenant_uids {\n")
		b.WriteString("    type uid\n")
		fmt.Fprintf(&b, "    elements = { %s }\n", joinInts(floorUIDs, ", "))
		b.WriteString("  }\n")
	}

	// Loopback app ports: only the owning account (and system users such as
	// nginx, the panel and root) may open a connection to an app's port on
	// 127.0.0.1 / ::1. Another account reaching it directly would bypass
	// nginx: the WAF, password protection and IP rules. The ports are the
	// allocated ones, not the whole pools, so a service an account runs on
	// its own unallocated port is left alone.
	appPorts, appOwners := loopbackAppSets(apps)
	if len(appPorts) > 0 {
		b.WriteString("\n  counter loopback_app_drops {}\n")
		b.WriteString("\n  set loopback_app_ports {\n")
		b.WriteString("    type inet_service\n")
		fmt.Fprintf(&b, "    elements = { %s }\n", joinInts(appPorts, ", "))
		b.WriteString("  }\n")
		b.WriteString("\n  set loopback_app_owners {\n")
		b.WriteString("    typeof meta skuid . tcp dport\n")
		if len(appOwners) > 0 {
			fmt.Fprintf(&b, "    elements = { %s }\n", strings.Join(appOwners, ", "))
		}
		b.WriteString("  }\n")
	}

	b.WriteString("\n  chain output {\n")
	b.WriteString("    type filter hook output priority 0; policy accept;\n")
	// GH #401 SSRF floor: no tenant process may reach link-local /
	// cloud-metadata (169.254.0.0/16 incl. 169.254.169.254, fe80::/10),
	// regardless of per-user egress enrollment. Runs BEFORE the per-user
	// dispatch so it is absolute. The slice-scoped floor is emitted only when
	// the tenant parent slice exists on the host (nft verifies cgroupv2 paths
	// at load time); the uid-scoped one covers tenant processes outside any
	// slice (SSH shells) and the boot window, when no slice exists yet.
	if hasTenantSlice {
		fmt.Fprintf(&b, "    socket cgroupv2 level 2 \"%s\" ip daddr 169.254.0.0/16 counter name ssrf_floor_drops drop\n", tenantParentSlice)
		fmt.Fprintf(&b, "    socket cgroupv2 level 2 \"%s\" ip6 daddr fe80::/10 counter name ssrf_floor_drops drop\n", tenantParentSlice)
	}
	if len(floorUIDs) > 0 {
		b.WriteString("    meta skuid @tenant_uids ip daddr 169.254.0.0/16 counter name ssrf_floor_drops drop\n")
		b.WriteString("    meta skuid @tenant_uids ip6 daddr fe80::/10 counter name ssrf_floor_drops drop\n")
	}
	// Even the owner reaches a Docker app through its domain. Only block
	// new connections so replies to a container stay possible.
	if hasTenantSlice {
		fmt.Fprintf(&b, "    socket cgroupv2 level 2 %q ip daddr @docker_nets4 ct state new counter name docker_net_drops drop\n", tenantParentSlice)
		fmt.Fprintf(&b, "    socket cgroupv2 level 2 %q ip6 daddr @docker_nets6 ct state new counter name docker_net_drops drop\n", tenantParentSlice)
	}
	fmt.Fprintf(&b, "    meta skuid >= %d ip daddr @docker_nets4 ct state new counter name docker_net_drops drop\n", minTenantUID)
	fmt.Fprintf(&b, "    meta skuid >= %d ip6 daddr @docker_nets6 ct state new counter name docker_net_drops drop\n", minTenantUID)

	// Before the per-user dispatch, whose chains end in a verdict, and by uid,
	// so it covers every account whatever its egress state, SSH shells and
	// cron jobs included. Only the opening SYN is matched: an app's replies go
	// to the client's ephemeral port, and the ephemeral range (32768-60999)
	// overlaps the app pools.
	if len(appPorts) > 0 {
		fmt.Fprintf(&b, "    meta skuid >= %d ip daddr 127.0.0.0/8 tcp dport @loopback_app_ports tcp flags & (syn | ack) == syn meta skuid . tcp dport != @loopback_app_owners counter name loopback_app_drops drop\n", minTenantUID)
		fmt.Fprintf(&b, "    meta skuid >= %d ip6 daddr ::1 tcp dport @loopback_app_ports tcp flags & (syn | ack) == syn meta skuid . tcp dport != @loopback_app_owners counter name loopback_app_drops drop\n", minTenantUID)
	}
	// A process in a tenant slice is matched here; every user chain ends in
	// a verdict, so it never reaches the uid dispatch below.
	b.WriteString("    socket cgroupv2 level 3 vmap @cgroup_to_chain\n")
	if len(byUID) > 0 {
		b.WriteString("    meta skuid vmap @uid_to_chain\n")
	}
	b.WriteString("  }\n")

	// Only the app answers on a Python app's port: an opening SYN to it is
	// dropped unless the listening socket is in the owner's slice, where the
	// app's unit runs. Another process that takes the port while the app is
	// stopped never gets nginx's connections. No listener: the rule does not
	// match and the client gets a reset as before. The boot file has no
	// cgroup paths, so it carries no such rule.
	if !bootSafe {
		var owned []LoopbackAppPort
		for _, a := range apps {
			if a.Slice != "" && a.Port >= 1 && a.Port <= 65535 && tenantUID(a.UID) && existsFn(a.Slice) {
				owned = append(owned, a)
			}
		}
		sort.Slice(owned, func(i, j int) bool { return owned[i].Port < owned[j].Port })
		if len(owned) > 0 {
			b.WriteString("\n  counter loopback_app_squat_drops {}\n")
			b.WriteString("\n  chain input {\n")
			b.WriteString("    type filter hook input priority 0; policy accept;\n")
			for _, a := range owned {
				fmt.Fprintf(&b, "    # %s inode %d\n", a.Slice, a.SliceIno)
				fmt.Fprintf(&b, "    ip daddr 127.0.0.0/8 tcp dport %d tcp flags & (syn | ack) == syn socket cgroupv2 level 3 != \"%s\" counter name loopback_app_squat_drops drop\n", a.Port, a.Slice)
			}
			b.WriteString("  }\n")
		}
	}
	b.WriteString("}\n")

	return b.String()
}

// egressCoverage counts what renderEgress will do with users: emitted
// (dispatched by cgroup, by uid, or both), skipped (state=off, or no way to
// match), and failOpen — the non-off users skipped because they have neither
// a slice nor a matchable uid. It walks users in the renderer's order with
// the renderer's duplicate-uid rule, so the counts cannot drift from the file.
func egressCoverage(users []EgressUser, existsFn func(slicePath string) bool, absentAccounts ...map[string]bool) (emitted, skipped int, failOpen []string) {
	absent := map[string]bool{}
	if len(absentAccounts) > 0 && absentAccounts[0] != nil {
		absent = absentAccounts[0]
	}
	sorted := make([]EgressUser, len(users))
	copy(sorted, users)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Username < sorted[j].Username })
	seenUID := map[int]bool{}
	for _, u := range sorted {
		if u.State == "off" {
			skipped++
			continue
		}
		uidOK := tenantUID(u.UID) && !seenUID[u.UID]
		if uidOK {
			seenUID[u.UID] = true
		}
		if !uidOK && !existsFn(SlicePathFor(u.Username)) {
			skipped++
			if !absent[u.Username] {
				failOpen = append(failOpen, u.Username)
			}
			continue
		}
		emitted++
	}
	return emitted, skipped, failOpen
}

// tenantUID reports whether a uid may be matched by `meta skuid`. Below
// minTenantUID are system accounts (www-data, the mail and database daemons);
// a panel username that resolved to one of those must never put that
// daemon's traffic through a tenant chain.
func tenantUID(uid int) bool { return uid >= minTenantUID }

// tenantUIDs returns the distinct tenant uids of users, in first-seen order,
// for the uid-scoped SSRF floor. A duplicate element would make nft reject
// the whole file.
func tenantUIDs(users []EgressUser) []int {
	var out []int
	seen := map[int]bool{}
	for _, u := range users {
		if tenantUID(u.UID) && !seen[u.UID] {
			seen[u.UID] = true
			out = append(out, u.UID)
		}
	}
	return out
}

// SlicePathFor returns the full cgroup path under /sys/fs/cgroup that
// nftables type=cgroupsv2 expects for one user. Mirrors the M18 slice
// hierarchy exactly.
// tenantParentSlice is the cgroupv2 path (level 2) that parents every
// per-user slice. Matching here scopes a rule to ANY tenant process,
// enrolled in a per-user egress policy or not — used for the GH #401
// always-on cloud-metadata / link-local SSRF floor.
const tenantParentSlice = "jabali.slice/jabali-user.slice"

func SlicePathFor(username string) string {
	return "jabali.slice/jabali-user.slice/" + agentwire.UserSliceName(username)
}

func writeUserChain(b *strings.Builder, u EgressUser, d EgressDefaults) {
	chainName := fmt.Sprintf("user_%s_%s", u.Username, u.State)
	fmt.Fprintf(b, "\n  chain %s {\n", chainName)

	if u.State == "contained" {
		b.WriteString("    udp dport 53 reject\n")
		b.WriteString("    tcp dport 53 reject\n")
		// Keep the account's programs from sending mail through local proxies
		// (the web server's mail paths on 80/443), the webmail backend or
		// ManageSieve. We accept that the site's loopback calls to itself
		// over HTTP and HTTPS will fail during containment.
		b.WriteString("    ip daddr 127.0.0.0/8 tcp dport { 25, 80, 443, 465, 587, 3000, 4190, 8446 } reject with tcp reset\n")
		b.WriteString("    ip6 daddr ::1 tcp dport { 25, 80, 443, 465, 587, 3000, 4190, 8446 } reject with tcp reset\n")
		b.WriteString("    ip daddr 127.0.0.0/8 accept\n")
		b.WriteString("    ip6 daddr ::1 accept\n")
		// No FTP passive accept: a contained process could listen on a free
		// port in the passive range, and a reply-direction accept would let
		// an attacker's connection in — a bind shell / C2 channel. Plain FTP
		// data stops while contained; SFTP and SSH keep working.
		fmt.Fprintf(b, "    limit rate 5/minute log prefix \"jabali-egress-contain-%s \" group 0\n", u.Username)
		fmt.Fprintf(b, "    meta l4proto tcp counter name user_%s_drops reject with tcp reset\n", u.Username)
		fmt.Fprintf(b, "    counter name user_%s_drops reject with icmpx type admin-prohibited\n", u.Username)
		b.WriteString("  }\n")
		return
	}

	if len(d.Loopback4) > 0 {
		b.WriteString("    ip daddr @default_loopback4 accept\n")
	}
	if len(d.Loopback6) > 0 {
		b.WriteString("    ip6 daddr @default_loopback6 accept\n")
	}
	if len(d.PortsTCP) > 0 {
		b.WriteString("    tcp dport @default_ports_tcp accept\n")
	}
	if len(d.PortsUDP) > 0 {
		b.WriteString("    udp dport @default_ports_udp accept\n")
	}
	if d.FTPPassive[0] > 0 {
		fmt.Fprintf(b, "    tcp sport %d-%d ct direction reply accept\n", d.FTPPassive[0], d.FTPPassive[1])
	}

	for _, ex := range u.AllowedExtra {
		writeExtra(b, ex)
	}

	// GH #1798: per-package ICMP allowance — echo-request (ping) only, v4 + v6.
	if u.AllowPing {
		b.WriteString("    icmp type echo-request accept\n")
		b.WriteString("    icmpv6 type echo-request accept\n")
	}

	switch u.State {
	case "enforced":
		// GH #638: log the blocked flow (rate-limited, same shape as learn mode)
		// BEFORE dropping, so an operator sees WHICH daddr:dport a tenant app is
		// blocked from — `journalctl -k | grep jabali-egress-drop-<user>` — instead
		// of a silent SYN-drop that surfaces only as a generic 10s connect timeout
		// in the app's DB driver. Counter still bumps every drop (M14 burst rate).
		fmt.Fprintf(b, "    limit rate 5/minute log prefix \"jabali-egress-drop-%s \" group 0\n", u.Username)
		fmt.Fprintf(b, "    counter name user_%s_drops drop\n", u.Username)
	case "learning":
		// Learning lets every packet through. A connection it already let
		// through is accepted before the log and the counter (GH #2224), so
		// both see each new connection enforcement would block once — what
		// the M14 burst source and the drops list report — not every packet
		// of a long-lived connection. Rate-limit the dmesg log so a runaway
		// loop doesn't drown the kernel ring buffer.
		b.WriteString("    ct state != new accept\n")
		fmt.Fprintf(b, "    limit rate 5/minute log prefix \"jabali-egress-learn-%s \" group 0\n", u.Username)
		fmt.Fprintf(b, "    counter name user_%s_drops accept\n", u.Username)
	}

	b.WriteString("  }\n")
}

func writeExtra(b *strings.Builder, ex EgressExtra) {
	proto := ex.Protocol
	if proto == "" {
		proto = "tcp"
	}
	family := "ip"
	if strings.Contains(ex.CIDR, ":") {
		family = "ip6"
	}
	var rule string
	if ex.Port != nil {
		rule = fmt.Sprintf("    %s daddr %s %s dport %d accept", family, ex.CIDR, proto, *ex.Port)
	} else {
		rule = fmt.Sprintf("    %s daddr %s accept", family, ex.CIDR)
	}
	if c := sanitiseEgressComment(ex.Comment); c != "" {
		rule += fmt.Sprintf(" comment \"%s\"", c)
	}
	b.WriteString(rule + "\n")
}

// sanitiseEgressComment makes a panel-supplied comment safe to embed in the
// nftables file this package renders. panel-api rejects newlines and control
// characters at its own boundary, but the agent writes a file that `nft -f`
// loads as root, so it does not take that on trust (the same mirror-the-
// validation rule CONVENTIONS.md sets out for M14).
//
// A newline here would inject arbitrary nftables lines; any unparseable byte
// fails the whole ruleset to load, which silently drops per-user egress
// enforcement box-wide. Quotes become apostrophes (they would close the comment
// string), newlines and control characters become spaces, and the result is
// capped at the same 200 chars the API enforces.
func sanitiseEgressComment(in string) string {
	if in == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range in {
		switch {
		case r == '"':
			b.WriteRune('\'')
		case r == '\\':
			b.WriteRune('/')
		case r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r):
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > 200 {
		out = textcut.Bytes(out, 200)
	}
	return out
}

func joinInts(in []int, sep string) string {
	parts := make([]string, len(in))
	for i, v := range in {
		parts[i] = fmt.Sprintf("%d", v)
	}
	return strings.Join(parts, sep)
}
