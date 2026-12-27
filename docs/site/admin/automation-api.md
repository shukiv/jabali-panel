# Automation API

`/jabali-admin/automation`. Tokens for the server-wide Automation API.

The Automation API (`/api/v1/automation/`) is for systems that manage the whole
server: a billing panel that creates and suspends hosting accounts, or a fleet
manager that watches health and mail. It is not the per-user API. A user's own
scripts use **API Tokens** in their shell, which act as that user and see only
what the user owns. An automation token is server-wide, and its **scopes** limit
it instead.

The API answers on the panel's `:8443` port. Some billing hosts cannot reach
`:8443` because their outbound firewall blocks it (CSF's default `TCP_OUT`, for
example). For them, turn on **Also serve the API on port 443** on this page. It
serves only the signed `/api/v1/automation/` routes on `:443`; everything else
stays on `:8443`.

From the command line: `jabali settings set automation_api_public_enabled=true` (or `false`); the panel applies it within a minute.

## Minting a token

Click **Create token**, give it a name, pick its scopes, and click **Generate**.
The secret is shown once, as a 64-character hex string. Copy it: the panel keeps
it encrypted and never shows it again.

From the command line:

```sh
jabali automation-token mint billing --scope read:users --scope write:users
jabali automation-token list
jabali automation-token revoke billing
```

A revoked token keeps its name, so a new token needs a different name.

## Scopes

Grant only what the caller needs. A read scope never implies a write scope, and
a write scope never implies a delete scope.

| Scope | Allows |
|---|---|
| `read:domains` | list domains |
| `read:ssl` | certificate status, including pending SANs |
| `read:users` | list and look up accounts; disk and bandwidth usage |
| `read:applications` | list installed applications |
| `read:packages` | list hosting packages |
| `read:mail` | mailboxes, mail domains, forwarders, groups, autoresponder status, totals |
| `read:status` | panel health and raw host metrics (`/automation/status`) |
| `read:metrics` | normalised host metrics for a fleet monitor (`/automation/server-status`) |
| `read:*` | every read scope (cannot be combined with individual read scopes) |
| `write:users` | create accounts, set passwords, assign packages, suspend and unsuspend, mint one-time login links |
| `write:ssl` | issue and renew certificates |
| `write:domains` | suspend and unsuspend domains; add domains to existing accounts or create a primary domain with a new account |
| `write:cache` | purge the web cache |
| `write:backups` | start a server backup |
| `write:services` | restart a panel service on the allow-list |
| `write:*` | every write scope |
| `delete:users` | delete an account and everything it owns |
| `delete:*` | every delete scope |
| `assert:domain_ownership` | a domain the token creates (for example with a new account from a billing system) is verified at once instead of waiting for its owner's DNS proof. The billing system vouches that its customer owns the name. It is its own scope family: `write:*` does not include it, so grant it only to a billing system you trust. |

**Writes enabled** is a switch on each write-scoped token. Turn it off to pause a
token's writes without revoking it.

## Signing a request

Every request carries an `Authorization` header signed with the secret:

```
Authorization: Jabali-HMAC kid=<token id>, ts=<unix seconds>, sig=<hex>
```

`sig` is the hex HMAC-SHA256, keyed with the secret exactly as shown at mint,
over four lines joined by `\n`:

1. the method, e.g. `GET`
2. the full request URI, path and query, e.g. `/api/v1/automation/users?email=alice%40example.com`
3. `ts`
4. the hex SHA-256 of the request body (of the empty string when there is none)

`ts` must be within 5 minutes of the panel's clock, and no more than 30 seconds
ahead. Each signature is accepted once, so a captured request cannot be
replayed. Bodies are limited to 1 MiB.

```sh
KID=01K...                      # token id
SECRET=...                      # the 64-character secret
URI='/api/v1/automation/capabilities'
BODY=''
TS=$(date +%s)
BODY_HASH=$(printf '%s' "$BODY" | sha256sum | cut -d' ' -f1)
SIG=$(printf 'GET\n%s\n%s\n%s' "$URI" "$TS" "$BODY_HASH" \
  | openssl dgst -sha256 -hmac "$SECRET" -hex | awk '{print $NF}')
curl -s "https://panel.example.com:8443$URI" \
  -H "Authorization: Jabali-HMAC kid=$KID, ts=$TS, sig=$SIG"
```

A bad header, timestamp, token or signature answers `401`. A token without the
route's scope answers `403`.

## Endpoints

Every route, with its scope, body and responses, is in the panel's API docs, which also open as a page at `/jabali-admin/api-docs` (the page is described in [API Docs](../user/api-docs.md)):
**Personal API Tokens → Automation API**, also at `/api/v1/_meta/openapi.json`.
Pick **Automation** in the list of sections on the left, or type a path or a
word in **Search all endpoints** to search every section at once. The API's
introduction is folded to its title; open it for the authentication and error
formats. The address keeps the section you picked (`#tag-automation`), so you
can link to it. Start
with `GET /api/v1/automation/capabilities`: any valid token may call it, and it
lists the write and billing actions this panel serves.

Behaviour worth knowing before you build on it:

- **Writes are rate-limited** to 30 a minute per token, with bursts of up to 10.
- **Every write is audited** under the token's id, and creating, suspending or
  deleting an account raises a panel notification.
- **Account creation only creates.** A username, or a domain, that already
  exists is `409 conflict`, even when the email matches: the call never returns
  an existing account.
- **An email lookup can be refused.** `GET /automation/users?email=` answers
  `409 email_ambiguous` when more than one account has that address. Integrations
  must handle this: look the account up by username instead
  (`GET /automation/users?username=`).
- **Deleting an account** needs `confirm: true`. Send `dry_run: true` first to
  see what would be deleted.
- **Admin accounts are out of reach.** The API never creates one, and refuses
  to delete, suspend, change the password of, or mint a login link for one.
- **Backups are asynchronous.** `POST /automation/backups` answers `202` with an
  operation id; poll `GET /automation/operations/{id}`. Send an
  `Idempotency-Key` header so a retry does not start a second backup.
- **Some lists are capped** at 200 rows: domains, users and applications.

## Add a domain to an existing account

`POST /api/v1/automation/users/{id}/domains` needs `write:domains` and
**Writes enabled**. Sign a body containing only the name:

```json
{"name":"sub.example.com"}
```

- **201 created:** `{ok:true, domain_id, status:"created", message, ownership}`;
  the domain is added to the account and the reconciler bootstraps its certificate.
- **200 exists:** `{ok:true, domain_id, status:"exists", message, ownership}`;
  this account already owns that name, so a retry returns the same domain ID.
- **409 conflict:** the name exists on another account, a collision rule rejects
  it, or the package's domain limit is reached. Another owner's details are not
  returned.
- **Validation or lookup failure:** `400 validation` for an invalid name,
  `404 not_found` for an unknown account; errors use
  `{ok:false, error, message}`. Shared domain-create failures retain their HTTP
  status and explain the rejection in `message`.

Subdomains are domains: `sub.example.com` is added the same way and the usual
ownership/collision rules apply. The package's domain limit applies. A token
with `assert:domain_ownership` vouches for ownership, just as on account
creation; `write:*` alone does not grant that assertion.

`ownership.status` says whether the name is live. A subdomain under a domain
the same account already has verified is `verified` at once. Otherwise it is
`pending`: the name serves no DNS, site, mail or CA certificate until the TXT
record `ownership.challenge_name` = `ownership.challenge_value` (for example
`_jabali-challenge.example.com` = `jabali-verify=…`) is published at the
domain's current DNS provider. The panel re-checks on its own, and
`last_result` shows the latest check. A domain whose nameservers already point
at this server can't prove itself this way (`last_result` `ns_points_here`); an
administrator approves it instead. `GET /domains` carries the same `ownership`
object on each row, so a caller can poll it.

## DNS records

DNS automation uses the same record validation, repository writes and reconciler
as the panel's DNS page. These are server-wide admin tokens: the token's scopes
apply across every domain. The routes use the same HMAC signing on `:8443` and,
when enabled, public `:443`. They appear in capabilities only when DNS is wired.

A token holding `write:*` now also gets `write:dns`, and `read:*` gets `read:dns`.
**`delete:dns` is never covered by `write:*`**: grant it explicitly or through
`delete:*`. The token's **Writes enabled** switch must be on for add, edit and
delete, and those requests share the per-token write rate limit.

All paths below start with `/api/v1/automation`:

| Method and path | Scope | Body | Success |
|---|---|---|---|
| `GET /domains/{id}/dns/records` | `read:dns` | none | `200 {"ok":true,"records":[...]}` |
| `POST /domains/{id}/dns/records` | `write:dns` | `name`, `type`, `content`; optional `ttl`, `priority`, `is_enabled` | `201` with `status:"created"`, or `200` with `status:"exists"`; both include `ok:true` and `record` |
| `PATCH /domains/{id}/dns/records/{recordId}` | `write:dns` | any of `name`, `type`, `content`, `ttl`, `priority`, `is_enabled` | `200 {"ok":true,"status":"updated","record":...}` |
| `DELETE /domains/{id}/dns/records/{recordId}` | `delete:dns` | `dry_run:true` to preview, or `confirm:true` to delete | `200` with `status:"dry_run"` and `record`, or `status:"deleted"` and `message` |

For example, add a TXT record with a signed body:

```json
{"name":"_verification","type":"TXT","content":"verification-value","ttl":300,"is_enabled":true}
```

Omitting TTL uses the server's default DNS TTL; priority defaults to `0` and
`is_enabled` to `true`. A POST matching an existing record's name, type, content
and priority returns that row with `status:"exists"` and changes nothing, even
if the requested TTL or enabled state differs. Use PATCH to change those fields.
SRV content may be `"weight port target"` plus a separate `priority`, or the
full `"priority weight port target"` form; the shared panel operation normalizes it.
SOA and NS records stay panel-owned; managed infrastructure records cannot be
edited or deleted. Editing another managed content record makes it operator-owned,
so the reconciler preserves the edit.

Preview deletion first with `{"dry_run":true}`: the row is returned without
being deleted, and this preview takes precedence over `confirm`. Then send
`{"confirm":true}` to delete it. Omitting confirmation returns
`422 {"ok":false,"error":"unsupported","message":"confirm:true required for delete"}`.
Requests that pass the scope and rate-limit checks are audited, including previews,
idempotent creates and refusals.

An unknown domain or a record outside the requested domain returns `404 not_found`.
An unprovisioned zone returns `409 conflict`. Creates and edits are also refused
when DNS is hosted elsewhere or the zone is disabled. Invalid records return
`400 validation`; record conflicts return `409 conflict`. Errors use the automation
`{ok:false,error,message}` envelope, with the panel error code and detail in
`message` for record-operation failures. Successful record objects have the same
JSON fields as the panel's DNS page; GET returns an empty array when there are no rows.

## SSL certificates

SSL automation uses the same certificate operations and reconciler as the panel's
SSL buttons. These HMAC routes use server-wide admin tokens and are available on
public `:443` when automation ingress is enabled. `write:*` now also grants
`write:ssl`, and `read:*` grants `read:ssl`; `write:ssl` does not grant reads.

All paths below are relative to `/api/v1/automation`:

| Method | Route | Scope | Result |
|---|---|---|---|
| GET | `/domains/:id/ssl` | `read:ssl` | `200 {ok:true,ssl:…}` with certificate status and `pending_sans` when present |
| POST | `/domains/:id/ssl/issue` | `write:ssl` | `202 {ok:true,status:"pending",ssl:…}` when queued |
| POST | `/domains/:id/ssl/renew` | `write:ssl` | `202 {ok:true,status:"renewing",ssl:…}` when queued |

POST bodies are optional; an empty body or `{}` is sufficient. Both POST routes
require writes enabled, share the write rate limit, and audit each admitted
request, including failures. The issue route sets SSL mode to `le`; a failed or
ACME-retry certificate receives a fresh retry budget. The server's admin email
must be configured for ACME issuance (`400 validation`, `missing_admin_email`).

Issuing an already issued certificate with more than 30 days left returns
`200 {ok:true,status:"issued",ssl:…}` without writing or scheduling. Issuing for
`custom` or `shared` mode returns
`200 {ok:true,status:"operator_certificate",ssl_mode:"custom"}` (or `"shared"`),
leaving the operator certificate in place.

Renewing an issued certificate with more than 30 days remaining and no missing
SANs that resolve in public DNS returns `200 {ok:true,status:"not_due",ssl:…}`
without writing or scheduling. This guard protects Let's Encrypt rate limits
from a looping automation client. Early renewal for a missing SAN, including a
domain alias, requires a public A/AAAA record: the reconciler requests only SANs
that resolve publicly. Unresolvable names still appear in `pending_sans`, but do
not bypass this guard.

Poll **GET `/domains/:id/ssl`** for progress after either `202`. There is no
operation ID: the reconciler owns issuance and renewal. GET returns `404 not_found`
with `no certificate yet` before a row exists; unknown domain IDs return
`404 not_found` with `domain not found` on all three routes. Renew without a
certificate returns `404 not_found` with `no_certificate`.

Both writes refuse ownership-pending domains, using the reconciler's
`CertificateAwaitsOwnership` policy, with `409 conflict` and
`domain ownership not proven yet: no CA certificate until it is verified`.
The panel hostname's certificate is managed separately and also returns
`409 conflict`. Operation failures preserve the panel's error code and detail
in `message`, mapped to `validation` (400/422), `not_found` (404), `conflict`
(409), or `internal` (5xx). Malformed signed JSON returns `422 unsupported`.

## Fleet monitor metrics

`GET /api/v1/automation/server-status` (scope `read:metrics`) returns a thinned,
normalised host-metrics envelope, so a fleet monitor gets live health without
host topology:

```json
{
  "as_of": "2026-08-24T00:00:00Z",
  "cpu":  { "usage_percent": 12.5, "iowait_percent": 1.2 },
  "host": {
    "mem_used_kb": 4000000,
    "mem_total_kb": 8000000,
    "load_avg": [0.5, 0.4, 0.3],
    "partitions": [ { "mount_point": "/", "used_bytes": 40, "free_bytes": 55, "total_bytes": 100 } ]
  }
}
```

A partition's `used_bytes` and `free_bytes` are `df`'s Used and Available. Blocks
reserved for root are in neither, so `used_bytes + free_bytes` can be less than
`total_bytes`. To show the percent `df` and the panel show, use
`used_bytes / (used_bytes + free_bytes)`, rounded up.

Each slice degrades on its own: if one collector fails, the rest still render
and the failure is reported under `errors`. Results are cached for a few seconds,
so frequent polling does not load the server.

## Revocation

Revoke from this page or with `jabali automation-token revoke`. The token stops
working on its next request.
