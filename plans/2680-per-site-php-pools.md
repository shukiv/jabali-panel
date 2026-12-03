# GH #2680 — per-site PHP-FPM pools

## Why

All sites of an account share one php-fpm pool per PHP version (`jabali-fpm@<slug>`,
one section `[jabali-<slug>]`, socket `/run/php/jabali-<slug>/fpm.sock`). On
2026-12-03 a wordlist scan on one site (about 1 req/s, rotating IPs) booted
WordPress for every 404. It filled the account's 20 workers, and every other site
of the account returned 499/504.

## Decisions (owner, 2026-12-03)

1. **Layout:** one pool section per site inside the account's existing master and
   its single pool file. No new units, no new masters, no new files.
2. **Per-site cap:** `max(2, accountCap/2)`. `accountCap` is the pool row's
   `pm.max_children`, which becomes the master-wide `process.max`, so the account
   total is unchanged. An admin override comes later, not in this phase.
3. **Rollout:** every account switches on the first update with this build.
4. **Reload wait:** `process_control_timeout = 10s`. Shipped in #2681.

## Prototype on the test box (8 cores, one account, two sites)

- Today: 30 parallel uncached requests on site A took all 20 workers, and site
  B's trivial page went from 0.015 s to 0.93 s, waiting for a worker.
- A in its own section capped at 4: B stayed at 0.006 s. With A capped at 16:
  B stayed at 0.010 s. B's own workers are what isolates it.
- `process.max` holds the total for ondemand pools.
- A socket created by a reload inherits the run dir's default ACL (www-data rw).
  The new socket appears about 3 s after the reload.
- A removed section's socket file stays behind and has to be deleted.

## Design

- **The pool file:** the account section is rendered from the template as today.
  Each site bound to the pool adds one section, rendered from the same template
  with only these changed:
  - **name:** the domain name if valid and unused, else `s-<id>`
  - **socket:** `/run/php/jabali-<slug>/s-<lower ULID>.sock`
  - **pm:** `ondemand`, with `pm.max_children` = the site cap

  When a pool has site sections, **the account section is rendered as ondemand
  too.**
  - A static or dynamic account section would hold `process.max` slots that the
    site sections need.
  - Dynamic site sections don't scale: N sites × spares can exceed the total.
  - Consequence: the dynamic and static performance tiers no longer pre-start
    workers for pools that have site sections. Their `pm.max_children` still
    sets the account total.
- **Master conf:** gets `process.max = accountCap`.
- **Socket path length:** a site whose socket path would reach 108 bytes gets no
  section and stays on the account socket.
- **Vhost routing, no PHP downtime:** the panel sends the account socket plus
  `fpm_site_socket` only when that socket is up (`socketReady`). The agent uses
  the site socket only if it is the expected path for this domain and is a
  socket, else the account socket. When the site socket appears, the vhost
  payload hash changes and the normal per-tick re-render moves the vhost.
- **Pool applies:** all three apply paths send `sites` and `process_max`:
  - `reconciler.applyPHPPool`
  - `phppoolops.ReconcileViaAgent`
  - the cPanel restore

  The sweep re-applies a pool when a site socket of a bound domain is missing.
  That covers domain create, rebind and the first update. A per-pool backoff
  stops a reload loop.
- **Stale sockets:** after the reload, the agent removes `s-<ULID>.sock` files that
  aren't in the list.
- **A domain that leaves:** a deleted, moved or web-off domain's section stays,
  idle (ondemand), until the pool's next apply.
- **Rollout:** `markActivePoolsPending` and the install.sh template-change SQL
  also flip `ready` pools, so every pool is re-applied once on update.
- **Socket ACL:** `fpm-post-start` sets the www-data ACL on every socket in the
  run dir.

## Steps

1. Agent pool render (`php_pool_apply.go`): `sites` and `process_max` params,
   validation, `renderPoolSections`, `writePerUserFPMConfig(…, processMax)`, and
   `pruneSiteSockets` after the reload.
2. Agent vhost (`domain_create.go`): `fpm_site_socket` plus `vhostFPMSocket`.
   `fpmSocketRE` in `nextcloud_nginx.go` also accepts `s-<ULID>.sock`; that one
   change covers the snippet pins and the app snippets.
3. Panel: `models.PoolSiteSocketPath`; `phppoolops.Sites` and `AddPoolSites`; the
   three apply callers; `createDomainOnAgent` sends `fpm_site_socket` when the
   socket is ready.
4. Panel sweep: `poolNeedsApply` (site socket missing), `ready` included in the
   self-heal, and a backoff.
5. Rollout: `markActivePoolsPending` and the install.sh SQL include `ready`.
6. `fpm-post-start`: ACL on every socket.

Every step ships with unit tests that fail on the current code.

## Box test

1. Run `jabali update`. Pools go pending and then active.
2. The pool file has one section per site; `php-fpm -t` passes; the master conf
   has `process.max`.
3. The site sockets exist with the www-data ACL.
4. The vhosts and snippets move to `s-<id>.sock`, with no 502 in the nginx error
   log.
5. Isolation: an uncached flood on one site leaves another site fast. `ps` shows
   the per-site cap and at most `process.max` workers in total.
6. A new domain works on `fpm.sock` straight away, then moves to its own socket.
7. A PHP version switch, a delete, and a stale socket file all end up correct.
8. After a `kill -9` of the master, every socket is back.

## Left for later

- Admin override of the per-site cap (per package, per domain).
- A dedicated master per site with a real CPU cap.
- Skipping the reload when nothing changed.
- An immediate apply when a domain is deleted.
- The open-files limit for accounts with about 900+ sites in one master.
