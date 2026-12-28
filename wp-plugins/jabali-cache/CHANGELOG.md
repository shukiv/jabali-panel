# Changelog

All notable changes to the **Jabali Cache** WordPress plugin are documented here.
The format follows [Keep a Changelog](https://keepachangelog.com/), and the
project adheres to [Semantic Versioning](https://semver.org/).

## [Unreleased]

Nothing yet.

## [1.3.5] — 2026-12-28

### Fixed
- Pages requested with a query string are served from the cache but no longer stored.

## [1.3.4] — 2026-12-12

### Fixed
- Purge the page cache when Elementor CSS is regenerated, when a site-wide Elementor template or the kit is saved, after plugin/theme/core updates, plugin (de)activation and menu edits.
- Repair stale persistent option values when a saved option already matches the database, and cap option-cache lifetimes at one hour so stale values self-expire.
- Make PHP-FPM page-cache purges work under the Jabali AppArmor profile, and report purge-spool write failures to the PHP error log.

## [1.3.3] — 2026-12-02

### Fixed
- wp-admin no longer loops on "No update required" after a WordPress core update. The update writes the new `db_version` with `WP_INSTALLING` on, which skips the options cache, and relies on `wp_cache_flush()` to drop the cached `alloptions`. When that invalidation never reached Redis (a request that read the old options raced the upgrade, or Redis was unreachable at the flush), the old `alloptions` stayed cached with no expiry: `wp-admin/admin.php` read the old `db_version` and redirected to `upgrade.php`, which reads the database and found nothing to do. `get()` now treats cached `alloptions` whose `db_version` differs from `$wp_db_version` as a miss and deletes the key, so WordPress reloads the options from the database.

## [1.3.2] — 2026-11-29

### Fixed
- Saving a post with many large revisions no longer runs out of PHP memory. `wp_save_post_revision()` loads every revision and WordPress primes them through one `wp_cache_add_multiple()` call; `add_multiple()` and `set_multiple()` serialized the whole batch before sending one pipeline, so the serialized copy and the pipeline buffer sat on top of the objects (a page with 1,135 revisions of ~200 KB hit a 1 GB limit). The batch is now sent in pieces of about 8 MB (`BATCH_BYTES`); results and NX semantics are unchanged.

## [1.3.1] — 2026-11-25

### Fixed
- `wp jabali-cache status`, `diagnose` and `stats`, and the settings page, no longer report 0 keys when Redis refuses to let the site count them. On Jabali the site's Redis user may not run `SCAN` (since 1.2.0), so the count was always 0; it now reads "not available", and the Jabali panel shows the count. `wp jabali-cache stats` prints `null` for `keys`, and for `hits`, `misses`, `hit_ratio` and `used_memory` when Redis refuses `INFO`, instead of 0.

## [1.3.0] — 2026-11-18

### Fixed
- Pages of a site running Jetpack with its Subscriptions module are cached again on Jabali servers. Jetpack's `Request::is_frontend()` sends `Vary: accept, content-type` on every front-end response, and the Jabali nginx page cache never stores a response that varies on anything but `Accept-Encoding`, so no page of such a site was ever cached. On a server with the Jabali page cache (the purge spool directory exists), for a request that asks for neither JSON nor XML, the plugin now removes exactly that pair from the response's `Vary`, last on `init` and `template_redirect` and first on `wp_head`. JSON and XML requests keep it, so nginx never stores their variant; every other `Vary` token stays; a lone `Vary: Accept` is left alone. New filter `jabali_cache_strip_jetpack_vary` (default true) turns it off.

## [1.2.1] — 2026-10-09

### Fixed
- `flush()` returns false when the page-cache generation couldn't be bumped (cached pages would still be served), and `purge_all()` returns false when its bump fails, instead of reporting success. `wp jabali-cache flush` and the settings page show the failure.

## [1.2.0] — 2026-10-09

### Changed
- Flushing the object cache and purging the page cache no longer depend on scanning Redis (`SCAN`). The object cache puts a generation number in every key (`{prefix}o{gen}:…`) and the page cache stores one in every payload; a flush bumps the generation (`{prefix}gen:o`, `{prefix}gen:p`), so nothing cached before it is read again, and the flush itself is a counter bump instead of a walk over the shared Redis database. A new generation starts at the current time in microseconds, so a counter evicted by Redis can't come back on an old generation. Deleting the old keys right away is now only a best-effort memory reclaim.
- If the generation can't be read, the request uses the in-memory cache only, so a key without it never reaches Redis.
- Generations are kept as digit strings, never cast to int, so flushes also work on 32-bit PHP.
- A long-running process (WP-CLI, a queue worker) re-reads the generation every 5 seconds; when another process has flushed, it drops its in-memory copies from before the flush.
- `wp_cache_supports( 'flush_group' )` is now false (WordPress core checks it before flushing a group). A direct `wp_cache_flush_group()` call flushes the whole object cache instead, so it never leaves stale data.
- The budget trim never deletes the generation counters.
- Keys and pages written by earlier versions are not read after the upgrade; the cache refills.

## [1.1.0] — 2026-07-19

### Security
- Authenticated requests bypass the full-page cache, and a response `Cache-Control: no-cache`/`private`/`no-store` is honored, so logged-in or explicitly non-cacheable pages are never served to another visitor from cache (JAB-60, JAB-61).

### Added
- Fail-fast circuit breaker for Redis outages: after repeated errors the plugin short-circuits to the origin for a cool-off window instead of stalling every request on a dead socket (JAB-89).
- Stampede protection for the Redis full-page cache so concurrent misses don't all regenerate the same page (JAB-90).
- gzip compression for large page-cache payloads, with oversize bodies skipped, reducing Redis memory for big pages (JAB-92).
- phpredis persistent connections kept across requests via a per-(ACL-user, DB) `persistent_id` (JAB-96).

### Changed
- Post-edit page-cache purge is now targeted (the post's own URL + the home page) instead of a whole-site flush (JAB-91).
- Object-cache key-count scans are bounded + cached behind the budget trim, avoiding an unbounded `SCAN` each tick on a large keyspace (JAB-94).

### Fixed
- Raw integer counters use atomic `INCRBY`/`DECRBY` instead of get-modify-set, removing a lost-update race under concurrency (JAB-97).

## [1.0.5] — 2026-07-07

### Fixed
- Redis object-cache socket failures (`connect /run/redis/redis.sock failed: Permission denied (13)`) now include an actionable hint: the site's PHP-FPM user was missing from the `jabali-redis-clients` group. The panel now self-heals that membership every reconcile tick (`user.slice.ensure`) and restarts the pool, so migrated / reprovisioned accounts recover automatically instead of silently running without object cache.

## [1.0.4] — 2026-07-02

### Added
- Batched multi-key object-cache ops (GH #607): `set_multiple`/`add_multiple` pipeline their writes (pure-PHP RESP pipeline / phpredis `MULTI(PIPELINE)`), and `delete_multiple` issues one native multi-key `UNLINK` — instead of one Redis round-trip per key.
- phpredis persistent connections (`pconnect`) with a per-(ACL-user, DB) `persistent_id`, so steady-state requests skip the connect handshake when the extension is present (GH #606).
- Auto-purge the Jabali nginx FastCGI page cache on content changes (GH #611).
  Post edits do a **targeted** purge of the post's own URL + the home page
  (GH #619); site-wide changes (theme/options/comments) purge the whole domain.
  Tenant PHP can't touch the root-owned nginx cache, so the plugin drops a purge
  request into `/run/jabali-wp-purge`; the agent's watcher validates the tenant
  owns the host and runs the purge. No-op off Jabali.

## [1.0.3] — 2026-07-02

### Fixed
- Object-cache `incr()`/`decr()` preserve an existing key TTL via `SET ... KEEPTTL` (Redis 6.2+) instead of dropping it — counters with an expiry are no longer immortalised (GH #604). (Atomicity unchanged: the read-modify-write matches WP core's own non-atomic incr/decr.)
- Page-cache content-change purge hooks (`jabali_cache_register_purge_hooks`) now gate on `Jabali_Cache_Config` (the same source `Page_Cache::run()` serves from), not the options table — pages no longer stay stale when page cache is enabled via constants (GH #603).

### Changed
- Cache flushes/purges (`delete_by_pattern`) now use non-blocking **UNLINK**
  instead of `DEL`, so a large flush reclaims memory on a background thread and
  doesn't stall the shared Redis event loop / spike latency for other tenants
  (GH #608). Both the phpredis and pure-PHP RESP paths.

## [1.0.2] — 2026-07-02

### Changed
- **Redesigned the configuration section** (Settings → Jabali Cache) into a
  modern, card-based layout matching the reference (GH #614): a top
  **Drop-ins & Settings** card (Install/repair + Remove), then numbered cards —
  **(1) General Cache Settings**, **(2) Redis Connection**, **(3) Full-page
  Cache**, **(4) Advanced / Notes** — in a responsive two-column layout, with
  clear labels + helper text and a show/hide toggle on the Redis password.

### Preserved
- Save / install-repair / remove behavior and every setting (enable, full-page
  toggle, page TTL, object max TTL, Redis connection method + values, password).

### Notes
- Settings-UI change only — caching engine + drop-ins unchanged; drop-in
  versions not bumped.

## [1.0.1] — 2026-07-02

### Changed
- **Redesigned the admin dashboard** (Settings → Jabali Cache) to a modern,
  card-based layout (GH #609):
  - Large `Jabali Cache` page title and a drop-in status banner.
  - Four top metric cards: **Caching enabled**, **Redis connection**,
    **Server page cache**, and **Cache hits (this request)**.
  - Two-column lower layout: a **Cache Status** card (left) and, on the right, a
    **Technical Details** card plus an **Actions** card
    (Flush cache now / Refresh status / View documentation).
  - Inline SVG icons, soft borders, rounded corners, subtle shadows, and clear
    green success / neutral states; responsive down to a single column.
  - Connection settings and drop-in install/repair/remove moved below the
    dashboard under **Drop-ins & Settings**.

### Preserved
- All operational data still shown: caching enabled, Redis connection, driver,
  serializer, target, key prefix, key count, request hit/miss ratio, object TTL,
  object-cache and advanced-cache drop-in status, server page-cache status +
  last probe, Edge `Cache-Control`, and revalidation details.
- All existing actions still work: flush cache, install/repair/remove drop-ins,
  save connection settings, and the admin-bar **Flush Cache** shortcut.

### Notes
- Dashboard/UI change only — the caching engine, drop-ins, and wire behavior are
  unchanged. The `object-cache.php` / `advanced-cache.php` drop-in versions are
  intentionally **not** bumped, so no drop-in reinstall is triggered on upgrade.

## [1.0.0]

### Added
- Initial release.
- Persistent Redis object cache with strict per-site key isolation.
- Pure-PHP Redis client fallback when the phpredis extension is absent.
- Optional full-page cache (off by default; complements the nginx edge cache).
- WP-CLI commands: status, flush, enable, disable, update-dropins,
  remove-dropins, diagnose.
- Admin diagnostics screen with live connection status and fix-it guidance.
- Multisite-aware namespacing.
- Fail-safe: WordPress keeps running normally whenever Redis is unavailable.

[Unreleased]: https://github.com/shukiv/jabali-panel/blob/main/wp-plugins/jabali-cache
[1.0.1]: https://github.com/shukiv/jabali-panel/issues/609
[1.0.0]: https://github.com/shukiv/jabali-panel/blob/main/wp-plugins/jabali-cache
