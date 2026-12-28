# PHP Manager

`/jabali-admin/php-pools`. The list of installed PHP versions on the host, with per-version FPM tuning and an extension manager.

## Versions list

Each installed PHP version (Sury packages, currently 7.4 through 8.6) shows:

- Version number
- Number of user pools currently using this version
- Default tunables (`pm`, `pm.max_children`, `pm.start_servers`, `pm.min_spare_servers`, `pm.max_spare_servers`)
Editing a default propagates to every user pool of that version through the reconciler.

OPcache and JIT are not set here. The server's defaults are reconciled by `jabali update`:
- a cache sized to the host's memory;
- up to 50,000 files;
- file checks every 60 seconds;
- JIT off.

An account changes them for one PHP version on its **PHP Settings → OPcache & JIT** tab, within what you set in the pool's INI overrides: an OPcache value you set there is the account's ceiling. The account can choose a lower memory, file count or JIT buffer size, and cannot change the other OPcache values you set. Its choices are kept apart from your overrides and never delete them ([Pool INI overrides](../php.md#pool-ini-overrides)). That tab needs a package with **Users can pick a PHP Performance Mode** on ([PHP Settings](../user/php-settings.md#opcache)).

## OPcache file cache

OPcache keeps compiled PHP code in memory. When an account has more PHP files than fit, OPcache fills up, and from then on every file that didn't fit is compiled again on every request. The OPcache file cache keeps compiled code on disk too: when memory is full, PHP loads a file's compiled code from disk instead of compiling it again. In testing, a WordPress home page took 0.7 s with everything in memory, 2.1 s with memory full, and 1.2 s with memory full and the file cache on.

Use it for a pool whose OPcache fills up. `opcache_get_status()` in that pool shows it: the memory is full, or the hit rate is low.

It is off by default, and only an administrator can turn it on, for one PHP pool (one account's PHP version):

```bash
jabali php pool list                             # find the pool's ID
jabali php pool ini add <pool-id> --directive opcache.file_cache --value on
jabali php pool ini list <pool-id>               # the setting's ID
jabali php pool ini update <override-id> --value off
```

The admin API does the same with `POST /php-pools/:id/ini-overrides` and the body `{"directive":"opcache.file_cache","kind":"value","value":"on"}`. The value is `on` or `off`; anything else, a path included, is refused. Saving restarts the pool's PHP.

- **Where the files live:** `/var/cache/jabali/opcache/<pool>`. The folder belongs to the account, and no other account can read it.
- **JIT:** JIT is off for that pool while the file cache is on, because PHP doesn't use the file cache with JIT. The account can't turn JIT on from its OPcache & JIT tab.
- **Emptied on restart:** the folder is emptied every time that pool's PHP restarts: **Reset OPcache**, a PHP version switch, a PHP update, or a server reboot.
- **Disk use:** about the size of the account's compiled PHP code (124 MB for one WordPress site in testing), under `/var/cache`. On a server with disk quotas, where `/var/cache` and `/home` are on the same disk, it counts toward the account's quota, because the account owns the files.
- **Backups:** restoring an account backup from the panel doesn't bring the setting with it. The account's pools keep the file cache setting they have on this server.

**Security.** The folder is outside every site's `open_basedir`, so a site's PHP code can't write there. The account itself can still write there through SSH, cron jobs, or PHP if its package allows running commands. A file put there would run in place of the matching PHP script until that PHP version restarts, and malware scans don't look in this folder. That is why only an administrator can turn it on.

## Adding a new PHP version

PHP versions are installed at the OS level via `apt`:

```bash
apt install php8.x-fpm php8.x-cli php8.x-mbstring php8.x-mysql …
```

The reconciler detects the new version on the next tick and adds it to this list. The version is then available for selection in [Domains](./domains.md) → Edit → PHP Version.

## Removing a PHP version

Forbidden if any user pool is using the version. Reassign affected domains first, then `apt purge php8.x-fpm` removes the version from the host; the reconciler removes it from the list on the next tick.

## Extensions tab

`/jabali-admin/php-pools` → Extensions. Server-wide enable / disable for each extension on each installed PHP version. Backed by the `internal/phpext/` Go package.

- Enable: runs `phpenmod <ext>` for the chosen version, then issues a graceful FPM reload (no in-flight request loss).
- Disable: runs `phpdismod <ext>`, then reload.
- Some extensions require a corresponding `apt install` first; the row indicates the missing package.

## Per-pool view

Click a version row to drill into the per-user pools currently using that version. Each row links to the user's edit page; from there the admin can move the user to a different PHP version, or to a different per-user tuning override.

## CLI

```bash
jabali php version list                         # installed PHP versions
jabali php version install <version>            # install a PHP version, e.g. 8.4
jabali php ext list --version <version>         # extensions and their state
jabali php ext enable <ext> --version <version>
jabali php ext disable <ext> --version <version>
```
