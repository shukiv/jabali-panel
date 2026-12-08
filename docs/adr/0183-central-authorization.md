# ADR-0183: Central authorization (reseller slice 0)

**Date**: 2026-12-06
**Status**: Proposed (the number is provisional: it is set at merge)
**Deciders**: shuki + Claude
**Related**: ADR-0034 (the panel database is the authority on roles; Keto
was judged too much for two roles plus ownership), Discussion #2701
(resellers).

## Context

Resellers need a role between admin and tenant: one that manages its own
users' accounts but not the server. Today two questions decide every
request, and they are answered inline, in many places:

- "May this caller act on this account or resource?" is written as
  `claims.IsAdmin || row.UserID == claims.UserID` (or its mirror) in the
  handlers, each answering 403 or 404 in its own way. At the start of this
  work, 60 files in the API handlers and the CLI read
  `AccessClaims.IsAdmin` 170 times.
- "Is this route for admins only?" is `RequireAdmin()` on a route or group,
  plus two groups with their own inline check (`/admin/docker-apps`,
  `/admin/files`). Nothing records whether an admin route is about the
  server or about tenants.

A reseller can't be added safely while the answers are spread out: every
inline check would need a third case, and a missed one is a cross-tenant
hole.

## Decision

Slice 0 changes no behavior. It moves the decision to one place and adds
the tests that keep it there.

1. **Package `authz`.** `FromClaims` builds a `Caller` (user id, admin,
   impersonated-by, source). Five questions:
   - `CanActOnUser(caller, userID)`: may the caller manage that account?
   - `CanActOnResource(caller, ownerID)`: may it touch a resource that
     account owns?
   - `ListScope(caller)`: whose rows may its lists show (all, or a set of
     user ids)?
   - `CanManageServer(caller)`: does the caller run the server? It may then
     change server-wide and admin-only settings (a domain's rate limits or
     raw nginx directives, for example), and the limits and policies the
     admin sets for tenants (the DNS record-type policy, the ownership proof
     of a new name) do not apply to it.
   - `CanBypassTenantPHPPolicy(caller)`: may the caller set a domain's PHP
     directives that the owner's package keeps for admins? An admin, or an
     act-as session (ADR-0128's exception for PHP settings).

   Today the first three are "an admin, or the owner", and
   `CanManageServer` is "an admin". They are separate names on purpose: a
   reseller manages its users' accounts but not the server's resources, and
   then only `authz` changes. `CanManageServer` is fail-closed (only an
   admin; a tenant, an act-as request and a zero-value caller get false, and
   so will a reseller) and is not built on the other three, so giving a
   reseller user scope cannot grant it server rights. An act-as request
   carries the target user's claims, so a decision is made for the target.
   `RequireOwner` already asks `authz`.

   **SECURITY.** `CanBypassTenantPHPPolicy` trusts an act-as session only
   because today only an admin can start one. When a reseller, or anyone
   who is not an admin, can start act-as, it must check the impersonator's
   role instead, or a reseller acting as its customer bypasses the server's
   PHP policy. It is not built on `CanManageServer`, which stays false
   during act-as.

2. **Route classes, as data.** `authz.RouteClasses` classes every admin-only
   route and every Automation API route as:
   - **Server**: the server itself, or everyone at once: settings, services,
     updates, packages, backup destinations, DNS templates, the root
     terminal and file manager.
   - **Users**: one tenant's account or its resources, or the list of
     tenants: users, impersonation, domain ownership, the cross-tenant
     domain, mail, FTP and cron lists, a domain's WAF and xmlrpc settings,
     egress requests, and the Automation API's user, domain, application,
     mail and backup routes.

   **A route that could be either is Server.** That is the fail-safe
   direction: a reseller later gets less, not more. A test fails when an
   admin-only or Automation API route has no class, and when an entry
   matches no route. A route is admin-only when `RequireAdmin` refuses a
   tenant on it, through a test hook only the middleware package's tests
   can set, or when it is under `/api/v1/admin`.

   At the start: 475 routes, 90 Users and 385 Server. These 75 Server
   routes could be either and need Shuki's call:
   - Tenants' backups and restores, run server-wide (29):
     `/admin/backups*`, `/admin/backup-runs*`, `/admin/backup-schedules*`,
     `/admin/uploaded-backups*`.
   - Account imports from other panels (27): `/admin/migrations*`.
   - A domain's PHP pool, edited as server tuning (10): `/php-pools*`.
   - Per-mailbox and per-domain mail limits, set server-wide (4):
     `/admin/mail/throttles*`.
   - Every account's audit trail (3): `/admin/audit*`.
   - Automation API: the status of any operation
     (`GET /automation/operations/:id`), and mail counts across all
     accounts (`GET /automation/mail/summary`).

3. **The cross-tenant harness.** The real router runs on fakes generated
   from the repository interfaces (`go generate`, standard library only), in
   which every row belongs to tenant B. Every tenant route is called as B
   (the owner) and as tenant A with B's ids in the path. The outcomes:
   - **Proven**: A is refused (401, 403, 404) and B is not refused the same
     way, so the refusal is the ownership check.
   - **Violation**: A's answer holds B's data, or a write or an agent call
     made for A names B. It fails the test unless an allowlist entry says why
     it is safe.
   - **Inconclusive**: the harness can't tell, for example both are refused
     alike, a 400 on the empty body, or a 5xx from the stub database. These
     are pinned in a golden file.

   At the start: 175 proven, 68 scoped lists, 111 inconclusive, and 2
   violations. Both are allowed for good, on a documented list in the
   harness: each is scoped to the caller in a way the harness can't see
   (`CancelPending(id, userID)`; the agent's file job lookup by the caller's
   username), and each entry names the unit tests that prove it.

   Limits: only path ids are attacked, not ids in a body or a query string,
   and only with an empty JSON body. Routes that read through repositories
   built on the raw database connection, not on `Deps`, stay inconclusive.

4. **The guard.** A test type-checks the API handlers and the CLI and counts
   the reads of `AccessClaims.IsAdmin` per file. Since slice 0's last PR
   there is no allowlist: any read fails the test. A read of
   `authz.Caller.IsAdmin` there is the same inline decision and is never
   allowed.

## Plan

- Conversion PRs by area swap each inline check for `authz`. Each keeps
  every status code and body, adds a test that pins the code and error the
  area's routes give to another tenant, the owner and an admin (written on
  the unconverted code), and lowers the guard's allowlist. The areas:
  1. domains, DNS, SSL;
  2. databases;
  3. mail;
  4. files, FTP, SSH keys, cron;
  5. apps and Git deploy;
  6. backups, logs, stats and the rest.
- The last PR emptied the guard's allowlist and deleted it.
- A separate PR after slice 0 made every tenant route with an id in its
  path answer another account's id exactly as an id that does not exist:
  133 routes moved from 403 to the route's own not-found answer, and
  `DELETE /forwarders/:id` no longer tells another account that a
  forwarder is domain-wide. `TestCrossTenantExistence` keeps it so: for
  every such route, tenant A's answer for another account's id must equal
  its answer for a missing id. The four `/users/:id` routes answer 403 to
  both and pass. Ids in a request body or a query string are not covered
  yet.
- No reseller role, migration, UI, change to how admin is stored, or token
  change belongs to slice 0.

## Consequences

- A reseller is then a change to `authz` and to the Users routes, not a
  hunt through 60 files.
- A new route under `/admin`, or a new `RequireAdmin` route, fails CI until
  it is classed.
- A new inline admin-or-owner check fails CI.
- A tenant route that answers another account's id differently from a
  missing one fails CI.
- Ids sent in a body or query string, and child path ids, answer like a missing id
  when they belong to another account; the four mail-group, send-as, and PHP-pool
  business-rule checks run ownership first.
- The harness and the guard add about 15 and 60 to 100 seconds to the test run.
  The guard type-checks two packages from source.
