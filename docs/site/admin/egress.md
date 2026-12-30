# Per-User Egress Firewall

Security → Egress. nftables + cgroup v2 vmap rules that restrict each user's outbound traffic.

## Why per-user egress matters

A compromised tenant whose PHP scripts can call any external host becomes an excellent platform for outbound abuse (command-and-control, credential stuffing, spam-relay). Restricting outbound at the per-user cgroup level bounds the damage even when the host application is owned.

## Default policy

Per-user, the nftables ruleset:

- **Allows** loopback (`127.0.0.0/8` and `::1`) to any port.
- **Allows** TCP ports `25, 53, 80, 110, 143, 443, 465, 587, 993, 995` and UDP port `53` to any destination.
- **Drops** everything else in an enforced policy. A learning policy allows and logs it.

Each user has one of three states: **off** (no filter), **learning** (log only) or **enforced** (drop).

## Per-user overrides

Under **Security → Egress (per-user)**, **Edit policy** on a user's row sets that user's state (**Off (no filter)**, **Learning (log only)** or **Enforced (drop)**). The same drawer adds allowed destinations, up to 50. Each one has:

- **CIDR** (required), for example `203.0.113.0/24`.
- **Port** (optional, 1 to 65535).
- **Protocol**, TCP or UDP.
- **Comment** (optional).

Each rule is namespaced per-user; no rule from one user can affect another. At most 50 extra destinations can be set for one user. Link-local IPv4 (`169.254.0.0/16`) and IPv6 (`fe80::/10`) are always blocked, regardless of the user's policy.

Tenant processes can't open connections to addresses on the server's Docker networks, whatever the account's egress state. Tenants reach Docker apps through their domain, even for apps they own. The firewall tracks the server's Docker networks and refreshes the address list when an app starts or stops. This rule covers every Linux user with a UID of 1000 or higher, including an administrator's own login on the server.

## Implementation

- Each user runs in their own systemd slice (`jabali.slice/jabali-user.slice/jabali-user-<username>.slice`).
- nftables uses a `meta cgroupv2` match against the slice id.
- A vmap maps `cgroupv2-id → ruleset` for O(1) classification.
- The reconciler converges the ruleset on each tick.


## Per-page surface

- **Per-user table** — each user's egress state, drops at the last check, drops in the last 24 h, and an **Edit policy** button.
- **Pending requests** — requests tenants submitted from the panel for outbound destinations. Admins see the queue under **Security → Egress (per-user)** and can approve or deny each request.

## Learning mode, the drops list and alerts

A user in **learning** is not blocked. Each new connection outside the allowlist is allowed, logged and counted once; packets of a connection already allowed are not counted again. An **enforced** user's packets outside the allowlist are dropped, logged and counted.

Click a user's drop count under Security → Egress to see the recent flows. Each row says **Blocked** (enforced) or **Allowed (learning)**, with an **Allow** button that adds the destination to the user's allowlist. During the learning soak, use it to allow what the user's apps need before the policy is enforced. The list comes from the kernel log: at most 5 lines per user per minute, and it rotates with journald.

The **Outbound traffic outside the allowlist (burst)** alert (`egress.drop.burst`) fires when a user's count passes the threshold (default 50) between two checks, about a minute apart. Its text names the user and says whether the traffic was blocked or, in learning mode, allowed. It fires at most once per user every 15 minutes.

A **dead letter** tag on an alert under Notifications → History is about delivery, not egress: the alert could not reach one of its channels after the retries. Notifications → Dead Letter lists those alerts.

## Notes

- nftables rules are stateless at the layer the panel manages; established connections are not interrupted when a rule changes.
- A user's per-user PHP-FPM pool inherits the slice automatically — no extra wiring per pool.
- The egress firewall does not interpose between the user and inbound traffic; inbound firewalling is [UFW](./ufw-baseline.md) plus [CrowdSec Decisions](./crowdsec-decisions.md).
- An app's loopback port (Python or Node.js app, Docker app, reverse-proxy domain) can be opened only by the account that owns the app and by system users such as nginx. Other accounts are dropped, whatever their egress state; see [Security](../security.md#per-user-egress-firewall).

## CLI

```bash
jabali per-user-egress summary                  # policy state counts and pending requests
jabali per-user-egress get <email-or-id>        # one user's policy
jabali per-user-egress set-policy <email-or-id> --state enforced --allow 140.82.112.0/20,443,tcp
jabali per-user-egress requests                 # requests tenants sent from the panel
jabali per-user-egress approve <request-id>
jabali per-user-egress deny <request-id>
```

`set-policy` replaces the user's whole allow list. `--state` is `off`, `learning` or `enforced`, and each `--allow` is `CIDR[,PORT[,PROTO]]`.
