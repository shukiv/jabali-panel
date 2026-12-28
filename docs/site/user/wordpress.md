# WordPress (User)

WordPress is the first-class app in the [Applications](./applications.md) registry.

## Installing

Applications → **Install new** → WordPress.

Required fields:

- Destination domain (one of your hosted domains).
- Install path — root or subdirectory.
- Site title.
- Admin username and admin password (or generate one).
- Admin email.
- Locale (en_US, he_IL, ar_SA, fr_FR, de_DE, etc.).

The agent provisions the DB, downloads the latest WP, writes `wp-config.php` with the DB credentials and freshly-generated salts, runs `wp core install`, and writes the magic SSO file inside the install directory. Total time: roughly 25 seconds.

## Opening the admin panel

In the Applications list, the WordPress install row has an **Open Admin** button. Clicking it:

1. The panel writes `<install-dir>/jabali-sso-<43-char-nonce>.php` (random nonce filename, single-use).
2. Your browser is redirected to that URL.
3. The SSO file calls `wp_signon()` for the admin user, sets the auth cookie, redirects you to `/wp-admin/`, then `flock`s + `unlink`s itself.
4. The TTL is 60 seconds; a systemd reaper sweeps any orphaned SSO files every 30 seconds.

You arrive logged in. No password prompt.

## Cloning

WordPress supports clone-to-another-domain from the Applications page:

1. Pick the source install.
2. Pick the destination domain (must be empty at the install path).
3. The agent rsyncs files, dumps and restores the DB into a new DB row, runs `wp search-replace` on the source URL → destination URL, writes a fresh magic SSO file.

The clone preserves themes, plugins, and content. Salts are regenerated so the cloned site does not share login cookies with the source.
Cloning copies only that app's folder; other apps on both domains stay as they are.

## Checking files

**Check files** in the row's actions compares the site's files with the official copies, using the checksums WordPress.org publishes for the installed versions:

- **WordPress itself**: every file in `wp-admin`, `wp-includes` and the site's main folder. A file that was changed or removed is listed, and so is any file added to `wp-admin` or `wp-includes` and any PHP file added to the main folder. `wp-config.php` is yours and is not checked.
- **Plugins from WordPress.org**: each plugin's files, for the version in its header. A changed or missing file, or a PHP file the plugin never shipped, is listed. The Jabali Cache plugin is compared with the copy on the server.
- **Not covered**: themes, mu-plugins and drop-ins (such as `object-cache.php`) have no published checksums. The check lists them so you can confirm you know each one.
- **Not verified**: a plugin WordPress.org has no checksums for is marked not verified. That is a paid or custom plugin, or one whose version number was edited, so make sure you know where each one came from.

The check runs in the background and takes up to a few minutes; a server runs two checks at a time and one per account, and a later one waits its turn. A very large site (over 2 GiB of WordPress or plugin files) may not be checked. The check only reads files: nothing on the site is changed, and none of the site's code is run. A site in another language is compared with that language's checksums when WordPress.org has them, otherwise with the English ones. In that case `wp-includes/version.php` is compared without the language line a translated build adds, and a translated `wp-config-sample.php` or `readme.html` shows as changed.

A changed or unexpected file can be malware, but it can also be your own edit. Look at each one before you trust the site.

The server administrator can run the same check from the command line: `jabali app integrity-check <install-id>`.

## Repair core files

Only an administrator can repair core files, either directly or after logging in as the account. Repair replaces changed or missing WordPress core files with the official files for the same version and language from WordPress.org. It never touches `wp-config.php`, `wp-content` (plugins, themes and uploads), or extra files listed by the check. Replaced originals are kept for 30 days on the server, readable only by root, under `/var/lib/jabali/wp-repair/<user>/<repair id>/`. Folders that already exist keep their owner, group and permissions. A missing folder that the repair has to create belongs to the account, takes the group of the folder above it (`www-data` inside the site folder) and mode 755, plus the setgid bit when the folder above has it. The repair skips a missing file, and reports it as refused, when a folder on its path is a symbolic link. Run the file check again after the repair. The administrator CLI supports a preview and `--apply` mode: `jabali app integrity-repair <install-id>`.

## Deleting

Per-row **Delete**. Asks twice. Removes the install directory, drops the DB and DB user, removes the install record.

## Caching (shipped)

- **Page cache** — per-install nginx FastCGI page cache toggle. Anonymous pages served from cache; logged-in / authenticated requests always bypass. Reduces TTFB under load. Pages are stored only from requests without a query string, and links that carry only marketing tracking parameters (for example `utm_*`, `gclid`, `fbclid`, and Flashy's `flsid`) are served from the clean page's cache entry. A domain that lists **Cacheable query parameters** works differently: requests whose query has only those parameters get their own cache entries, and any other query parameter, tracking ones included, bypasses the cache.
- **Jabali Cache plugin** — object + page-cache drop-ins, and **auto-purges** the page cache when you publish/update content.

Turning a domain's page cache off also turns off the WordPress cache (`jabali-cache`) on its sites. The hourly cache check leaves sites with the page cache off alone.

## What is *not* shipped

- **Third-party Redis object-cache plugin** — not needed: Jabali Cache already provides the Redis object cache (phpredis-backed). Do not add a separate redis-cache plugin.
- **WP-CLI in your `$PATH`** — `wp` is available via `~/bin/wp` for your account; not globally.

## Multisite

Standard WordPress multisite is supported but the panel does not provision the multisite-specific subdomain mapping. Configure multisite manually after the base install if needed; the operator may need to add DNS wildcards.
