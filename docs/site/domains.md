# Domains

A **Domain** is a hosted vhost owned by exactly one user. Each domain row in the panel DB drives a real nginx vhost — the reconciler converges them on every tick.

## Per-domain settings

Edit a domain via `/jabali-admin/domains/edit/:id` (admin) or `/jabali-panel/domains/edit/:id` (owner).

| Setting | What it does |
|---|---|
| **Domain name** | The vhost server_name, set at create time. **Rename** (experimental; the owner or an admin) renames the domain in place: its files, mailboxes and DKIM move to the new name, and a WordPress site URL is rewritten where possible. |
| **PHP version** | Which Sury PHP-FPM pool the vhost passes `.php` to. Selected from the versions enabled on the host. |
| **PHP settings** | Per-user (not per-domain) overrides; see PHP Settings. |
| **SSL** | Enable Let's Encrypt for this domain (HTTP-01). Reconciler issues within ≤60 s and reloads nginx. |
| **DNSSEC** | Enable DNSSEC signing for the zone. Generates KSK + ZSK; displays the DS record to publish at the parent registrar. |
| **Listen IP** | Pick from the admin's managed IP pool. Default: server's primary IP. Apex DNS records auto-update. |
| **Redirects** | HTTP → HTTPS (always emitted when SSL is on); per-path redirects (planned). |
| **Aliases** | Additional `server_name` values that resolve to the same vhost + same docroot. |
| **www** | Whether `www.<domain>` is in the certificate (the vhost answers on www either way). At create it is on for a main domain (`example.com`, `example.co.il`) and off for a subdomain, unless the admin's Add Domain form or the API (`create_www`) says otherwise. Later: owner or admin, on the domain's Overview (admins: Edit Domain), or `jabali domain set <domain> --www on\|off`. On also adds a `www` CNAME to a zone hosted here that has none. Picked up by the hourly certificate pass once www resolves to this server; a DNS-01 certificate includes www either way. |
| **Redirect www** | Off by default. When on, `www.<domain>` answers a permanent 301 to `<domain>` with the same scheme, path and query string, so search engines index one name. Owner or admin, on the domain's Overview (admins: Edit Domain), or the API (`redirect_www`). A whole-domain redirect wins over it, and a page redirect requested on www lands on the main name first. Certificates are unaffected: a Let's Encrypt check on www follows the redirect to the same site. A domain whose own name starts with `www.` has no such option. |
| **Block xmlrpc.php** | Admin only, on the domain's Security tab or `jabali domain xmlrpc <domain> on\|off` (no on/off shows the state). On answers every request for `/xmlrpc.php` with 403 at nginx, so brute-force and pingback traffic never reaches PHP. Off by default: only a WordPress install through the panel turns it on, and an import never does. Turn it on only for a site that doesn't use XML-RPC; the WordPress mobile app, Jetpack and some remote publishing tools need it. |
| **WAF detection-only** | Admin only, on the domain's Security tab, or per host with `jabali appsec host-mode set`. Requests that match the WAF's general rules (OWASP CRS) are not blocked for the domain and `www.<domain>`; virtual patches still block, and CrowdSec IP bans still apply. Off by default. Deleting the domain removes it, a rename moves it to the new name, and a domain added again starts without it. |
| **Cache** | Per-domain opt-in FastCGI micro-cache, with a safe-bypass for cart / admin / authenticated cookies and a manual purge. Default off. |
| **Document root** | Set the docroot when adding the domain, confined to the owner's home tree. |
| **Environment variables** | Per-domain env vars passed to the FPM pool. |
| **Web / Mail / DNS** | Each service is an **independent per-domain flag** — a domain can run any combination. Turning **Mail** on adds DKIM keys + MX hint + Stalwart Domain entry; **DNS** on manages the zone in PowerDNS; **Web** on builds the nginx vhost. |
| **Statistics** | Requests and bandwidth per day and visitors by country for the last 7, 30 or 90 days, from the nightly access-log count (country only on hosts with CrowdSec's GeoLite2 database). Same tab for the admin (Edit Domain) and the tenant (Web Domain page); see [Domains (User) → Statistics](user/domains.md#statistics). |
| **Reverse proxy** | Instead of serving files, proxy the domain to a local app on a chosen loopback port. Tenants pick the port through an SSRF-safe validator with an agent-side bind check; ports come from a shared loopback-port allocator so two tenants can't collide. The port can be changed later: **Change port** on the domain's Overview (admins: on the domain's page), or `jabali domain proxy-port <domain> <port>`. The new port goes through the same checks. |

If a rename or an owner change fails after the site's files were moved, the panel moves the files back, so the domain keeps working under its old name or owner; a rename is not stopped half way when the browser tab is closed. If moving the files back fails too, the error names where the files are.

**Keep a reverse-proxied app running.** The panel allocates the port and nginx
proxies the domain to it, but the process listening on the port is the
account's own. Only that account can open the port; another account's
connections are dropped. While the process is stopped, though, the port is
free, and any process that starts listening on it receives the domain's
requests. Run the app so that it is restarted as soon as it exits, rather
than once from a shell, with `nohup` or from an `@reboot` cron job. Python
apps and Docker apps are started and restarted by the panel.

## Domain lifecycle

```
create  → DB row inserted → reconciler builds vhost, requests cert if SSL=on
disable → is_enabled=0      → reconciler serves the shared "Site Disabled" page
delete  → DB row removed    → reconciler tears down vhost, revokes cert, drops Stalwart domain
```

A deleted domain's name can be added again once its removal finishes, usually within a few minutes.

A disabled domain's vhost serves one page shared by every disabled domain
(Admin → Server Settings → Branding → Page Templates → **Disabled site**) instead of the
docroot; its mail keeps working. A bandwidth suspension disables the domain
the same way (see [Resource limits](resource-limits.md#bandwidth-limit)).

The same list (Admin → Server Settings → Branding → Page Templates) holds the
**Bot challenge page**. Visitors see it while CrowdSec checks their browser,
when [bot detection](admin/appsec.md#bot-detection-crowdsec-18) is on. The page
must keep `{{.CrowdsecChallenge}}`, and it needs CrowdSec 1.8.3 or later.

The reconciler is the only thing that re-applies vhosts; never edit nginx site files by hand — they'll be overwritten on the next tick.

**Delete also removes files (opt-in).** Domain delete keeps the document root by
default; tick **also delete files** (default off) to remove the docroot
tree at the same time.

**Change owner.** An admin can reassign a domain to a different user;
the vhost, DNS, and mail follow the new owner on the next reconcile. The
domain's Python apps, Git repository settings and Composer project folder
setting belong to the old owner and are deleted; the new owner sets them up
again. The site's files are kept and move with the domain: the whole
`~/domains/<domain>` folder, not just the document root, goes to the new
owner and is re-owned to them. It is refused while one of the old owner's
FTP/SFTP accounts has its home inside that folder. A Docker app of the
old owner is unlinked from the domain and keeps running with its data; a
server-level Docker app stays linked. The domain's website-mail login is
renewed for the new owner.

Folder aliases must stay inside the tenant's home. When the domain changes hands, aliases to folders inside the domain's directory follow the move. The panel removes and lists any aliases outside the new owner's home and any proxy rules that point to another account's local port.

## What lives outside the vhost

- **DNS records** are managed under DNS (PowerDNS auth backend, MariaDB-backed).
- **Mailboxes** for this domain live under Mail.
- **Databases** belong to the user, not the domain.

## CLI

```bash
jabali domain list                 # all domains
jabali domain create <name> --user <id> --web-enabled --manage-dns --mail
jabali domain enable <name|id>
jabali domain disable <name|id>
jabali domain delete <name|id>
```

`jabali domain create` takes `--web-enabled`, `--manage-dns`, and `--mail` to set
the independent Web / Mail / DNS service flags at create time.

See [platform/cli-reference.md](./platform/cli-reference.md) for the full,
generated flag reference.
