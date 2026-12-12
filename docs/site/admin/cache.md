# Cache (Admin)

`/jabali-admin/cache` shows cache-enabled WordPress sites and the fleet cache doctor run history.

## Fleet cache doctor

The doctor compares each site's Redis `alloptions` and `notoptions` entries with its WordPress database. Stale cached options include names that are cached but no longer autoloaded, autoloaded database options missing from `alloptions`, and values that differ from the database. It also flags names in `notoptions` that exist in the database. Results show the stale count and up to ten option names; option values are never displayed.

The **Doctor** sweep only checks and reports. **Repair** clears the `alloptions` and `notoptions` cache entries on sites with stale options, then follows the existing cache repair flow for drifted installs. WordPress rebuilds those entries from the database on the next request. **Refresh plugin** updates the Jabali Cache plugin and does not repair stale options.

The same check is available from the CLI as `jabali app cache-doctor`; use `--repair` to clear stale entries and re-provision drifted installs. See the [CLI reference](../platform/cli-reference.md#jabali-app-cache-doctor).
