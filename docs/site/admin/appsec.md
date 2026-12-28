# AppSec WAF

Security → AppSec. The Web Application Firewall layer that inspects HTTP requests for malicious payloads.

## Architecture

The CrowdSec AppSec component runs an inline filter in nginx via the `appsec-block` bouncer (`/etc/nginx/conf.d/jabali-appsec.conf`). Each request is sent to the AppSec inspector over a fast local socket; if the inspector returns "block", nginx returns `403`; otherwise the request continues.

This replaces the previously-shipped ModSecurity stack (libmodsecurity + nginx connector + OWASP CRS), which was removed entirely. The installer's `cleanup_modsecurity` step purges leftover ModSecurity packages on every install to prevent broken nginx reloads.

## Rule packs

Rule packs come from `hub.crowdsec.net/author/crowdsecurity`. The default install enables:

- `crowdsecurity/vpatch` — virtual patches for known CVEs.
- `crowdsecurity/base-config` — generic web exploit signatures.
- `crowdsecurity/appsec-virtual-patching` — common LFI / RCE / XSS patterns.

The install path is **flat** (`/etc/crowdsec/appsec-rules/`). An earlier bug used a `crowdsecurity/` subdirectory and re-purged-and-reinstalled 170 vpatch rules on every `jabali update`; that bug is fixed.

## Operator controls

- **Per-rule exception** — Security → CrowdSec → **WAF exclusions** lists recent blocks by rule and path. From there, drop one rule for a host and path prefix, optionally only for POSTs that carry a `wordpress_logged_in_*` cookie. The WAF checks only the cookie's name, which anyone can send, so this suits XSS rules (941…) but not SQL, command, PHP or generic injection rules (942…, 932…, 933…, 934…); those warn, and an IP allowlist for the editors is the safe choice ([Security](../security.md)). Command line: `jabali appsec explain`, then `jabali appsec exclusion add --host example.com --uri-prefix /path/ --rule <id>`.
  Exceptions on the same host and path (and the same WordPress-login setting) share one WAF rule that drops all their rule ids, so a code-editor endpoint that needs many ids costs one check per request. Up to 900 such host + path scopes render.

With a URI prefix narrower than `/`, an exclusion applies only when the query string has no `rest_route` parameter, unless the exclusion explicitly checks `--arg rest_route`. The WAF returns 403 for a `rest_route` in the request body on a guarded path because WordPress would serve the REST route that parameter names. For exclusions by rule name (`crowdsecurity/…`) on these paths, the rule stays active when the query includes `rest_route`, and the WAF returns 403 when the body includes it. To exclude a WordPress REST route on plain permalinks, use `--uri-prefix / --arg rest_route --arg-prefix <prefix>`.

### Narrowing an exclusion: user agent, query argument, expiry

A User-Agent condition can require a prefix or an exact header value, but it never narrows an exclusion by itself because the client chooses its own user agent. A query argument condition requires the named argument exactly once in the query string, not in the body, and can require its value to start with a prefix; argument rows are checked against PHP-style lookalike names. An optional expiry stops the exclusion at the given time; the WAF rule stops matching at expiry on its own. A date expires at 00:00 UTC the next day. `exclusion list` shows these conditions in CONDITIONS and shows `expired` in UNTIL once the expiry has passed.

These same fields are available in the admin UI under Security → CrowdSec → WAF exclusions → Add, in “Narrow it further.”

For example, narrow rule `932130` on `example.com` to requests carrying `rest_route` values beginning with `/wpvibe/v1/`, and also require the `WPVibe/` User-Agent prefix:

```sh
jabali appsec exclusion add --host example.com --uri-prefix / --user-agent "WPVibe/" --arg rest_route --arg-prefix /wpvibe/v1/ --rule 932130
```

- **Per-host detection-only** — for a site whose ordinary traffic keeps tripping rules. The CRS anomaly-score block stops for that host. The virtual-patch rules still block, and CrowdSec IP bans still apply. An admin turns it on under **Edit Domain → Security → WAF detection-only**; it covers the domain and `www.<domain>` together. It can also be set per host from the command line, where the match is exact and `www.` needs its own entry:

  ```bash
  jabali appsec host-mode set --host example.com
  jabali appsec host-mode set --host www.example.com
  ```

  `jabali appsec host-mode list` shows the stored hosts and, in a second section, the hosts an admin put in detection-only through a domain's switch. `jabali appsec host-mode clear --host example.com` undoes a stored host; a host that is only in detection-only through its domain's switch is turned off under Edit Domain → Security instead. Host-mode changes (from the CLI or the domain switch) go live within one reconcile tick (about a minute) on a panel host; `jabali appsec render-config --reconcile --reload` still applies them at once. Deleting the domain removes it, a rename moves it to the new name, and a domain added again starts without it.
  Like an exclusion, a host's detection-only mode applies only to requests that nginx serves from the site with that host name.
- **Blocked visitors** — an IP that CrowdSec banned is under Security → CrowdSec → **Active decisions** (Remove ban, or Whitelist). Addresses that must never be blocked go under **Allowlist**.

**CrowdSec off for the whole server.** Server Settings → Modules → **Security** off stops CrowdSec and its firewall bouncer and masks them, so neither a reboot, a `jabali update` nor a WAF setting change starts them again. The WAF then inspects no request and banned IPs are no longer dropped; sites keep loading. The firewall (ufw), AppArmor and AIDE stay on. WAF settings changed while it is off take effect when it is back on. Turning the switch back on unmasks, starts and enables both again. To install a server without CrowdSec, leave `security` out of `JABALI_MODULES` ([Installation](../installation.md)). The per-host options above keep everything else protected.

## Bot detection (CrowdSec 1.8)

A separate **bot-detection challenge** is available, **off by default**
(per-server). Enable it under Security → AppSec. It is layered and scoped so it
never silently challenges traffic on a domain the operator didn't choose:

- **Per-server** master switch (default OFF).
- **Per-domain opt-in** (`scope=selected`) — challenge only chosen domains.
- **Per-domain opt-out** — exclude a specific domain.
- **Per-path opt-out** — let requests to chosen paths of a domain skip the
  challenge (see below).
- **Tenant self-service** — a tenant can toggle it on their **own** domains.

Oversized request bodies are inspected up to the AppSec limit and then passed
(the `partial` body-size action) rather than dropped, so large uploads on
`/api/v1/*` are not blocked before the panel's own allowlist runs. The engine
checks up to four requests at once (one per CPU), so one slow request does not
hold up the others.

### The challenge page

While CrowdSec checks a visitor's browser, the visitor sees a short page. Jabali
replaces CrowdSec's page with its own, which carries the Jabali logo. The page
is the **Bot challenge page** in Admin → Server Settings → Branding → Page
Templates, and you can edit it there.

- The page must keep `{{.CrowdsecChallenge}}` exactly once, in the page body,
  outside `{{if}}`, `{{with}}` and `{{range}}`. It carries the check itself.
  Jabali refuses a page without it.
- `{{.Title}}`, `{{.Meta}}` and `{{.Vars.NAME}}` are also available.
- The page cannot load anything from another site, and no web fonts. Keep the
  styles, the script and the images inside the page.
- The page needs CrowdSec 1.8.3 or later. An older CrowdSec shows its own page.
- A saved page reaches CrowdSec within about a minute, while bot detection is
  on. If CrowdSec refuses the page, the previous page stays.

### Paths that skip the challenge

A client that cannot solve the challenge, such as an API client, a webhook or a
mobile app, fails on a domain where the challenge is on. Instead of exempting
the whole domain, an admin can list the paths that skip the challenge: Admin →
Domains → Edit → **Security** → *Bot detection: paths that skip the challenge*,
or from the command line:

```bash
jabali domain bot-exclusion add example.com /api/webhook --method POST --note "payment provider"
jabali domain bot-exclusion list example.com
jabali domain bot-exclusion delete example.com <id>
```

- A path matches as a prefix of the decoded request path, without the query
  string: `/api/` also covers `/api/orders?id=1`.
- Each path applies to the domain and `www.<domain>`, for the chosen methods,
  or for every method when none are chosen.
- Only the challenge is skipped. The WAF, rate limits and CrowdSec IP bans
  still apply.
- A request whose path holds `..`, or still holds `%` after decoding, gets the
  challenge, so an encoded path cannot reach another part of the site through
  a listed one.
- A domain can list up to 50 paths. A change takes effect in about a minute,
  while bot detection is on.

WAF rule exclusions do not affect the bot-detection challenge; this list does.

## Inspecting blocks

The AppSec inspector logs every blocking decision with the matched rule and the request body excerpt. Surface them in [Email Logs](./email-logs.md) under the AppSec filter, or tail directly:

```bash
journalctl -u crowdsec-appsec -f
```

## Update cadence

Rule packs auto-update via `cscli hub update && cscli hub upgrade`, run by the daily CrowdSec hub timer. The update never replaces operator exceptions; those live in panel-managed override files outside the hub-controlled tree.

## Related

- [CrowdSec Decisions](./crowdsec-decisions.md) — IP-layer; AppSec is request-content layer.
- [Removed Features](../removed-features.md) — context for the ModSecurity removal.
