# DNS Records

`/jabali-panel/dns/<id>`. The records inside a single DNS zone you own. Open it from **DNS → Zones** by clicking the domain's name. DNS records are managed only here, not from the Web Domain page; the old `/jabali-panel/domains/<id>/dns` address redirects here.

## Record types you can add

- **A** — IPv4 address.
- **AAAA** — IPv6 address.
- **CNAME** — alias to another DNS name.
- **MX** — mail exchanger; preference plus the target host.
- **TXT** — free-text record (SPF, DMARC, MTA-STS policy descriptor, domain verification tokens for third-party services).
- **SRV** — service location record (autodiscover, SIP, XMPP).
- **CAA** — Certification Authority Authorization; restricts which CAs may issue certs for the domain.
- **NS** — delegation to other nameservers (only for subdomains within the zone).

`SOA` is generated and managed by the panel; you do not edit it directly.

## Adding a record

Click **Add record** → pick a type → fill in fields. Validation enforces type-correct content (an A record requires a valid IPv4, a CAA record requires a recognised tag).

On save, the agent:

1. Inserts the record into the PowerDNS MariaDB backend.
2. Issues `pdns_control purge <zone>$` so subsequent lookups bypass any stale cache (PowerDNS caches answers for 60 seconds by default).
3. Bumps the zone serial automatically.

Convergence is sub-second.

## Editing and deleting

Same actions, same cache purge. The zone's NS records show **Managed** with a lock: they are zone infrastructure and can't be edited or deleted. Other records the panel adds for you (the apex A and AAAA, the DKIM TXT records when mail is enabled) can be edited. An edited record becomes your own, and the panel stops changing it. If you delete a record a feature needs (for example a mail record while mail is on), the panel adds it back on its next sync.

## Dynamic DNS (DDNS)

A router or a DDNS client (ddclient, inadyn) can keep an A or AAAA record pointed at an address that changes. It calls:

```
https://<panel address>/nic/update?hostname=<name>&myip=<ip>
```

with HTTP Basic auth: any username, and an API token as the password. Create the token under **API Tokens**; the **Dynamic DNS** tab there builds the URL and a ddclient config for you. A token limited to scopes needs `ddns` or `write:dns`. Without `myip`, the panel uses the address the request comes from. The record must already exist: an update changes its address and never adds a record.

The reply is one line:

| Reply | Meaning |
|---|---|
| `good <ip>` | The record now points at `<ip>`. |
| `nochg <ip>` | The record already pointed at `<ip>`; nothing changed. |
| `badauth` | The token is missing, wrong or expired, or it lacks the `ddns` or `write:dns` scope. |
| `abuse` | The account is suspended. |
| `nohost` | You have no record with that name and type, the token is limited to other records, your administrator doesn't allow editing that record type, or the panel doesn't publish this domain's DNS. |
| `notfqdn` | The hostname or the IP address isn't valid. |
| `911` | DNS is turned off on this server, or it is a standby, or the server hit an error. Try later. |

An update follows the same rules as an edit on this page. An update to a record the panel manages (for example the apex A record) turns it into your own record, as an edit here does: the panel stops changing it.

## DNSSEC

If DNSSEC is enabled for the zone (see [DNSSEC](./dnssec.md)), records are signed on the fly. Adding or removing a record does not require a key roll; the zone signer re-signs the affected RRset.

## Common record patterns

- **Email**: MX 10 mail.example.com (if mail is enabled, the panel adds this automatically), TXT `"v=spf1 include:_spf.<panel-hostname> -all"`, TXT `_dmarc "v=DMARC1; p=quarantine; sp=quarantine; adkim=r; aspf=r; rua=mailto:postmaster@example.com"` (the panel adds this one too).
- **Domain verification**: TXT records of the form `google-site-verification=...`, `apple-domain-verification=...`. Paste exactly as the third party requests.
- **Static IP**: A `@ -> <ip>`, AAAA `@ -> <ipv6>`, CNAME `www -> @`.

## Why no zone-file import

The current page is record-oriented. Zone-file import (BIND-style) is available via the migration pipelines ([cPanel](../admin/cpanel-migration.md), [DirectAdmin](../admin/directadmin-migration.md), [Hestia](../admin/hestiacp-migration.md)) but not on this page. Paste records one by one for ad-hoc additions.
