# WordPress

WordPress is the first-class app in Jabali's Applications Framework.

## One-click install

`/jabali-panel/applications` → pick the domain → WordPress → **Install**.

The wizard collects:
- Site title, admin username, admin password (or generate one), admin email.
- Install path (root or subdir).
- Locale (en_US, he_IL, ar_SA, etc.).

The agent then:

1. Provisions a MariaDB database + DB user.
2. Downloads the latest WP via `wp core download`.
3. Writes `wp-config.php` with the DB creds + secret salts.
4. Runs `wp core install` (idempotent).
5. Writes a self-deleting magic SSO file inside the install dir.
6. Records the install in `application_installs` with `app_id=wordpress`.

Total time: ~25 seconds for a fresh install on a standard VPS.

## One-click admin

In the Applications list, each install has an **Open Admin** button. Clicking it:

1. The panel writes `<install-dir>/jabali-sso-<43-char-nonce>.php`.
2. Redirects the browser to `https://<domain>/jabali-sso-<nonce>.php`.
3. The file calls `wp_signon()` for the admin user, sets the auth cookie, redirects to `/wp-admin/`, then `flock`s + `unlink`s itself.
4. The systemd reaper sweeps any orphaned SSO files every 30 s (60 s TTL ceiling).

This is the self-deleting SSO file pattern (Installatron / Softaculous style). The earlier magic-link mu-plugin + HMAC callback approach failed and is **not** in use.

## Clone

Applications → Clone → pick source install + destination domain. The agent rsyncs the install dir, dumps + restores the DB into a new DB row, runs `wp search-replace` on the site URL, writes a fresh SSO file.

## Check files

Applications → Check files compares WordPress core and the plugins from WordPress.org with the checksums WordPress.org publishes for the installed versions, and lists changed, missing and added files. Read-only, and it runs none of the site's code (no wp-cli). Themes, mu-plugins, drop-ins and paid plugins have no published checksums and are listed for review. CLI: `jabali app integrity-check <install-id>`. Details: [WordPress (User)](user/wordpress.md#checking-files).

## Delete

Applications → Delete. Removes the install dir, drops the DB + DB user, removes the install record. Asks twice; destructive.

## Caching (shipped)

- **Per-domain nginx FastCGI page cache** — per-install toggle. Cookie/auth-aware bypass (never caches authenticated requests), per-domain TTL, `Vary`-aware, revalidates expired entries, and targeted + full purge. A purge covers every name the domain's site answers to (`www` and aliases), and `jabali domain cache purge` says how many cached files it removed.
- **Jabali Cache plugin** (`jabali-cache`) — ships WordPress object-cache + page-cache drop-ins and auto-purges the nginx page cache on post edits, comments, Elementor CSS regeneration and published Elementor templates or kits, plugin/theme/core updates, plugin activation or deactivation, and menu edits.
- **Turning the cache on or off loads only the cache plugin** — another plugin's activation code cannot stop it; if a step fails, the panel turns the cache back off and shows which step failed.
- **Only the plugin's release files on sites** — a site gets the same files as the WordPress.org build of Jabali Cache. The plugin's tests and release scripts stay on the server. Earlier releases copied them into each site's `wp-content/plugins/jabali-cache` too; `jabali update` removes them from every WordPress site, with cache on or off, purges the page cache of each site it removed them from, and the WordPress file check reports any copy left as an unexpected file.
- **One Redis user per site** — each cache-enabled site gets its own Redis user, `wp_<account>_<site id>`, that can only reach that site's keys (`jc:<account>:<site id>:*`) with a fixed list of cache commands; it cannot list (`SCAN`, `KEYS`) or flush the server's keys. Servers set up before this had one shared Redis user per account, `wp_<account>`. `jabali update` and the hourly cache repair run (`jabali-cache-doctor.timer`) move those sites to their own users and remove the shared one, so no action is needed. To do it at once: `jabali app cache-doctor --migrate-acl --legacy-only`.

## What is *not* shipped

- **Third-party Redis object-cache plugin** — not needed: the Jabali Cache plugin IS the object cache (phpredis + persistent `pconnect`, installed by default fresh + on `jabali update`). Do not add a separate redis-cache plugin.
- **WP-CLI globally** — `wp` is available to the install's user via `~/bin/wp`; not in `$PATH` for other users.

## Other apps

Same wizard pattern works for the other 15 apps: Drupal, Joomla, MediaWiki, DokuWiki, phpBB, Flarum, OpenCart, PrestaShop, Moodle, ITFlow, InvoiceShelf, OpenEMR, osTicket, Nextcloud and PrivateBin. See [applications.md](./applications.md).
