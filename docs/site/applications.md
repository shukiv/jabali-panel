# Applications Framework

16 PHP apps, one wizard, one install pipeline.

## Registry

Every app runs on the account's own PHP-FPM pool. An app that needs a database gets its own MariaDB database and user.

| App | What | Database | Notes |
|---|---|---|---|
| WordPress | CMS / blog / shop | MariaDB | Primary citizen. Magic SSO file. Clone supported. |
| Drupal | CMS | MariaDB | |
| Joomla | CMS | MariaDB | |
| MediaWiki | Wiki | MariaDB | |
| DokuWiki | Wiki | none (flat files) | |
| phpBB | Forum | MariaDB | |
| Flarum | Forum | MariaDB | Gets a managed WAF exclusion for its API (CRS 920450). |
| OpenCart | E-commerce | MariaDB | `cli_install.php` failure-mode caveat handled (26-char ULID truncated to ≤20). |
| PrestaShop | E-commerce | MariaDB | |
| Moodle | LMS | MariaDB | Heavy. Recommend ≥2 GB RAM on the install's docroot user. Course files live in `.moodledata/` beside the docroot, readable and writable by the account only. |
| ITFlow | CRM / project management | MariaDB | Domain root only. The admin signs in by email. |
| InvoiceShelf | Invoicing | MariaDB | |
| OpenEMR | Health records | MariaDB | |
| osTicket | Helpdesk | MariaDB | Domain root only. |
| Nextcloud | File sync, calendars, contacts | MariaDB | Domain root only. PHP 8.3 to 8.5. See [Nextcloud](#nextcloud). |
| PrivateBin | Encrypted pastebin | none (flat files) | |

## Nextcloud

Nextcloud installs at the root of a domain or subdomain, for example `cloud.example.com`. It needs PHP 8.3, 8.4 or 8.5 on that domain. On any other version the install stops with a message before downloading anything. Switch the domain's PHP version and install again.

What the install sets up:

- **Files.** Nextcloud's code is in the docroot. The files people store are in `nextcloud-data`, beside the docroot (`/home/<user>/domains/<domain>/nextcloud-data`), so the web server can never serve them.
- **Background jobs.** Nextcloud runs them from a cron job, `Nextcloud Cron`, every 5 minutes. You can see it on the Cron page.
- **Web server.** Nextcloud's own routes, calendar and contact discovery (`/.well-known/caldav`, `/.well-known/carddav`) and its JavaScript modules are set up for you. Its code, config and data folders are never served. Uploads up to 512 MB go through in one request; the desktop and mobile apps upload bigger files in parts.
- **Firewall.** The Files app, the sync clients and calendar/contact sync use WebDAV methods (PROPFIND, PUT, MOVE…). The web application firewall blocks those methods everywhere else. A Nextcloud install gets a managed exclusion for that one rule (CRS 911100), on its own domain and its WebDAV paths only. Admins see it under `/jabali-admin/security` → CrowdSec → **WAF exclusions**.
- **Host.** Nextcloud answers on the domain it was installed on. It does not answer on `www.` + that domain.

Deleting the app removes Nextcloud's code, its database, the cron job, the firewall exclusion, and the `nextcloud-data` folder with every file stored in it. Download anything you need first.

## Install pipeline

Every app uses the same 6-step pipeline:

1. **Pre-flight** — verify the destination directory is empty, the chosen DB engine is available, the user has quota headroom, the chosen path is not already an install. The admin username and password you type must meet the app's own rules: its username characters and length, its password length or banned characters, and names it refuses (osTicket won't take `admin`). The form shows each rule under the field and checks it before anything is created. Blank fields get a generated value that always passes. An app can't be installed or cloned onto a domain that deploys from Git, or one that still serves a Git release after **Disconnect**: each deploy replaces the site's files, so install the app on another domain or subdomain.
2. **DB provisioning** — create DB + DB user via the agent.
3. **Download** — fetch the app from upstream (cached on the panel host for repeat installs).
4. **Configure** — write the app's config file with DB creds + admin user + site URL.
5. **Install** — call the app's `cli_install` / `wp core install` / equivalent. Scan stdout for `ERROR:` markers and a "success" sentinel (silent-exit-0 scar — OpenCart in particular exits 0 on failure). The database and admin passwords reach the installer on stdin, never as command-line options or environment variables of the systemd unit it runs in.
6. **Magic SSO** — write the self-deleting `jabali-sso-*.php` shim into the install dir.

## Admin controls

`/jabali-admin/applications` — per-app:

- Global enable/disable (users can't install disabled apps).
- Pinned version (vs. "latest").
- Per-app PHP extension prerequisites (validated against the user's PHP version pool).

## User flow

`/jabali-panel/applications`:

- Lists installed apps (with version, install path, last update).
- "Install new" → app picker → install wizard.
- "Open Admin" → magic SSO redirect.
- "Clone" → currently WP-only, others on the roadmap.
- "Delete" → destructive teardown.

## Python apps — build and status

When a Python app is created, or its `requirements.txt` changes, the panel builds it as the account's user: it creates the app's virtualenv, runs `pip install -r requirements.txt`, and installs the app server (gunicorn for WSGI, uvicorn for ASGI) if `requirements.txt` did not already. A first install of a real project can take several minutes, so the build runs in the background. The app shows **building** until it finishes, then **running**, or **failed** with the reason on hover.

- A failed `pip install` shows the packages pip was working on and the last lines of its output. The panel retries it after 15 minutes, or straight away when `requirements.txt` changes.
- **Rebuild** in the app's menu runs `pip install -r requirements.txt` again within a minute and restarts the app when it is done, and retries a failed build without waiting out the 15 minutes (`jabali python-app rebuild <app-id>` for an administrator). It is refused while a build is running.
- **Start, stop, restart or rebuild without the panel.** An administrator runs `jabali python-app list` on the server to find the app's id (the USER and DOMAIN columns say whose app it is; `--json` prints every field), then `jabali python-app restart <app-id>` (or `start`, `stop`, `rebuild`). From another machine, use `ssh root@<server> jabali python-app restart <app-id>`, or the API: `POST /api/v1/python-apps/<app-id>/control` with `{"action":"restart"}` and an API token. The account's own token reaches only its own apps, and an administrator's reaches every account's. A token limited to scopes needs `write:apps` for the control and `read:apps` to list the apps with `GET /api/v1/python-apps`.
- Each pip step stops after 8 minutes. A build that never finishes in that time shows **failed** with `timed out`.
- Restarting the agent stops a build that is running; the next pass starts it again, and pip keeps what it already installed.
- The build runs in the account's slice, under its package's CPU, memory and task limits, like the app itself (see [Resource limits](./resource-limits.md)). Each step (`python -m venv`, each `pip install`, and each step of a framework's first setup) runs in a scope of its own, `jabali-app-build-<app id>-<n>.scope`, which is stopped when the step ends: nothing a build starts keeps running after it.

## Python and Node.js apps — what they can't reach

Python and Node.js apps can't see the PHP socket directory (`/run/php`), or the system D-Bus socket. After the update that added this, each app restarts once.

## Python apps — sic

The Python Apps catalog includes **sic**, a community link
aggregator in the style of Lobsters or Hacker News, built on Django. Unlike the
framework entries it installs a complete app: the code of one pinned upstream
commit, checked against a pinned sha256 before it is unpacked. It needs
Python 3.12 or newer.

- Install it into a new, empty app directory. The install stops with an
  error if the directory already holds files.
  The app directory may not contain spaces, quotes, `$`, `#`, `\`, `;` or
  braces.
- sic resizes avatars with ImageMagick. The first sic install on a server
  installs the distro's `libmagickwand` package; servers without a sic app
  never get it.
- The install makes the first admin account. Sign in as `admin` (or the
  address in `SIC_ADMIN_EMAIL`) with the initial password in
  `SIC_ADMIN_PASSWORD` (Env drawer), then change the password in sic.
  Changing either variable later does not change the account.
- sic sends sign-up and password-reset mail through `SIC_EMAIL_HOST`
  (default `localhost`, port 25), from `SIC_DEFAULT_FROM_EMAIL` (default
  `noreply@<domain>`).

Known limits: sic writes `http://` into the absolute links in its mail. Its
job that saves a text copy of each submitted page (for search) needs a helper
binary sic does not ship, so that job fails; stories, comments, tags and
accounts are not affected.

## Python apps — media directory

A Python app can serve a per-app **media directory straight from nginx**,
parallel to the static-files mapping: `media_url` → `media_root` gets its
own nginx `alias` rule (1-hour cache, vs 30-day for static assets), so
user-uploaded media is served without going through the WSGI/ASGI worker.

## Docker app logs

The log view of a Docker app shows at most 8 MiB; longer output is cut and marked "Output truncated". Lower the line count to see the rest.

## Node.js apps

Node.js apps run on the Application Manager next to Python apps,
without Docker. They are off until an administrator turns them on in
**Server Settings → Apps** (`node_apps_enabled`, or
`jabali settings set node_apps_enabled=true`). Turning them on installs
nothing: they run on the server's Node.js 22 from NodeSource, which the
system's updates keep patched. An administrator can also add Node.js 24
and 26 (see **Node.js versions** below).

In the panel, a user creates one on the Python Apps page with **Create app**.
The page is named for the runtimes that are on: **Python Apps**, **Node.js
Apps**, or **Python & Node.js Apps**. With both on, the dialog has a
**Runtime** choice, Python by default. For either runtime, **URL path** is the
web address where the app answers (`/` for the whole site or `/app` for
`example.com/app`), not the folder you enter in **App directory**.
**Details** in an app's menu shows, read-only, what the app was created with:
its URL path, app directory, runtime and version, type, entry point, port,
static and media folders, status, last error and creation date.
A Node.js app's **Environment** editor
refuses `PORT` and `HOST`.

- **App type.** `node` runs `node <entrypoint>`, a `.js`, `.mjs` or `.cjs`
  file under the app directory, such as `server.js` or `dist/main.js`. `npm`
  runs `npm run <script>`, a script in `package.json` (`start` by default),
  for frameworks whose start script wraps the server.
- **Port.** The panel gives the app a loopback port and sets `PORT` and
  `HOST=127.0.0.1` in its environment; the app must listen on
  `process.env.PORT`. The app's environment cannot set `PORT` or `HOST`.
  `NODE_ENV` is `production` unless the app's environment sets it. An app
  that runs but does not listen on its port shows **failed** with "it is
  not listening on 127.0.0.1:<port>".
- **Build.** For an app with a `package.json`, the panel installs the
  dependencies when the app is created and whenever `package.json` or the
  lockfile changes: `npm ci` with a `package-lock.json` (or
  `npm-shrinkwrap.json`), `npm install` without one. With a `build` script it
  also installs the dev dependencies and runs `npm run build`; without one it
  installs production dependencies only. Install scripts run, since native
  modules need them. npm's cache is `.npm` in the app directory, since an
  account's home directory itself is not writable by the account. The build runs as the account's user in the account's
  slice, under its egress firewall, like a Python app's build, and the app
  shows **building** until it finishes. A failed build shows the last lines
  of npm's output; it is retried after 15 minutes, or straight away when
  `package.json` or the lockfile changes. A `node` app with no
  `package.json` has nothing to install.
- **Rebuild after a code change.** The build runs only when `package.json`
  or the lockfile changes, so new code alone (a `git pull`, an upload) is
  not built: a Next.js app keeps serving its old build. **Rebuild** in the
  app's menu builds it again (`npm ci` or `npm install`, then `npm run
  build`) within a minute and restarts the app when the build is done. The
  build runs in the app's directory while the app runs: `npm ci` replaces
  `node_modules` and the build replaces its output, so the app can answer
  with errors until it restarts, as during any build. It also retries a
  failed build at once, without waiting out the 15 minutes. While a build is
  running, Rebuild is refused until that build ends. An app with no
  `package.json` has nothing to build: use Restart. A deploy script calls
  the same action with an API token that has the `write:apps` scope:

  ```bash
  curl -fsS -X POST -H "Authorization: Bearer <token>" \
    -H "Content-Type: application/json" -d '{"action":"rebuild"}' \
    "https://<panel-address>/api/v1/python-apps/<app-id>/control"
  ```

  A `409` with `build_running` means a build is still running: wait and
  call it again.
- **npm registry.** npm downloads from `registry.npmjs.org` over HTTPS. The
  default egress policy allows port 443, so this works as installed; an
  account on a stricter custom egress policy needs `registry.npmjs.org`
  allowlisted.
- **Package limit.** Node.js apps count against the same app limit as
  Python apps (Max Python apps). A package without Python apps has no
  Node.js apps either.
- **nginx and isolation.** As for a Python app: nginx proxies the mount to
  the app's port (WebSocket upgrade on), the static and media mappings work
  the same way, and the app runs as the account's user in its slice. Its
  port can be opened only by the account and system users such as nginx,
  and answers only from a process in the account's slice (see
  [Security](./security.md)).
- **Node.js version.** A new app runs on 22 unless the dialog's
  **Node.js** field picks a version the administrator added. **Node.js
  version** in a Node.js app's menu moves it to another one: within a
  minute the app installs its dependencies again, runs its build on the new
  version and restarts. While a build is running, the change is refused
  until that build ends. On 24 or 26, `node` and `npm` on the app's `PATH`
  are that version, in the app and in its build; the panel's `PATH` line
  comes after the app's own environment, so it wins.
- The framework catalog has Python apps only.

```bash
jabali python-app create --runtime node --domain example.com --name api \
  --app-root domains/example.com/api --entrypoint server.js
jabali python-app create --runtime node --app-type npm --domain example.com \
  --name web --app-root domains/example.com/web   # runs npm run start
jabali python-app create --runtime node --node-version 24 --domain example.com \
  --name next --app-root domains/example.com/next --app-type npm
jabali python-app rebuild <app-id>          # build again after a code change
jabali python-app node-version <app-id> 26  # move an app to Node.js 26
```

### Node.js versions

Node.js 22 is the server's own and is always there. An administrator adds
24 or 26 in **Server Settings → Apps → Node.js Versions** (**Install**), or
with `jabali node version install 24`. The server downloads the latest
release of that version from nodejs.org, checks its signature against the
Node.js release keys and its checksum, and installs it under
`/opt/jabali/node`. The install runs in the background; the card shows when
it is done.

- **Updates.** Every day the server moves each added version to its latest
  release and restarts the apps on a version that changed (no rebuild: a
  release within a version keeps its compatibility). **Update now** on the
  card, `jabali node version update`, or **Run now** on the "Node.js
  versions update" system job does the same at once. With no version added,
  nothing is downloaded.
- **Failures.** A failed install or update changes nothing, the card shows
  the error on that version's row, and the administrators get the "Node.js
  install or update failed" notification. A run that finds another install or
  update already running is skipped without one. A release signed by a key the server does
  not know yet is refused until a Jabali update adds the key.
- **Remove.** **Remove** (or `jabali node version remove 24`) is refused
  while any app runs on that version: move those apps first. 22 can't be
  removed.

```bash
jabali node version list
jabali node version install 26
jabali node version update
jabali node version remove 26
```

## Database admin tooling

MariaDB databases open in **phpMyAdmin**; PostgreSQL databases open in
**Adminer** (6.2.0, with a ported single-sign-on plugin).
See [Databases](./databases.md).

## CLI

```bash
jabali app list
jabali app registry                                        # the app types you can install
jabali app install --domain <fqdn> --app-type wordpress --user <id> --wait
jabali app delete <install-id>
```

See [platform/cli.md#applications](./platform/cli.md#applications).
