# Cache (Admin)

`/jabali-admin/cache` shows cache-enabled WordPress sites and the fleet cache doctor run history.

## Fleet cache doctor

The doctor compares each site's Redis `alloptions` and `notoptions` entries with its WordPress database. Stale cached options include names that are cached but no longer autoloaded, autoloaded database options missing from `alloptions`, and values that differ from the database. It also flags names in `notoptions` that exist in the database. Results show the stale count and up to ten option names; option values are never displayed.

WooCommerce Action Scheduler lock options (names starting with `action_scheduler_lock_`) change on every queue run, so the doctor ignores them; they never count as stale and never trigger a repair.

The **Doctor** sweep only checks and reports. **Repair** clears the `alloptions` and `notoptions` cache entries on sites with stale options. WordPress rebuilds those entries from the database on the next request. For separate health drift, repair follows the existing cache repair flow. **Refresh plugin** updates the Jabali Cache plugin and does not repair stale options.

The same check is available from the CLI as `jabali app cache-doctor`; use `--repair` to clear stale entries and re-provision installs with health drift. See the [CLI reference](../platform/cli-reference.md#jabali-app-cache-doctor).

## Cache warm-up

Warming a site's page cache (from the site's cache settings, after a purge, or after turning the cache on) reads the site's own sitemap and requests its pages. A site runs one warm-up at a time, and the server runs at most four at once; a second request while one is running is skipped. A sitemap larger than 2 MiB is not read, and a sitemap index is followed for at most 20 sub-sitemaps.
