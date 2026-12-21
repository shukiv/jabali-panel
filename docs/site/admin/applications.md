# Applications (Admin)

`/jabali-admin/applications`. Server-wide controls for the 16-app one-click registry (see [Applications](../applications.md)).

## Per-app rows

Each app row shows: app id, latest upstream version, pinned version (if set), enabled state, total install count across the server.

## Per-app actions

- **Enable / Disable** — when disabled, users cannot install this app from their own Applications page; existing installs remain.
- **Pin version** — pin to a specific upstream version (use during a known-bad upstream release window). Unpin to track `latest`.
- **Prerequisites** — declare PHP extensions or system packages required by this app; validated against the user's chosen PHP version at install time.
- **Cache refresh** — re-fetch the latest upstream version metadata.
- **List installs** — drill into every install of this app across the server, with owner, domain, install path, version.

## Adding a new app

The registry is code-shipped (`internal/apps/registry.go`). Adding a new app currently requires a code change plus a release:

1. Add a registry entry (id, display name, source URL, install / upgrade / delete callbacks).
2. Add an icon under `panel-ui/src/shells/admin/applications/icons/`.
3. Test against the install pipeline (the same 6 stages every app uses).
4. Ship as part of the next `jabali update`.

Third-party app contributions are welcome via PR.

## Upgrade behavior

When the panel detects a newer upstream version than what is installed for an app, the affected install rows surface an "Upgrade available" badge on the user's [Applications](../user/applications.md) page. Upgrade does not happen automatically (operator policy); the user clicks **Upgrade** to consent and the agent runs the per-app upgrade callback.

## Per-user override

A user's package may further restrict which apps are installable (Package → Allowed applications). This admin page is the server-wide ceiling; package selections are subsets.

## CLI

```bash
jabali app list
jabali app registry                                        # the app types you can install
jabali app install --domain <fqdn> --app-type wordpress --user <id> --wait
jabali app delete <install-id>
```

### WordPress database scan

```bash
jabali app db-scan <install-id>          # add --json for machine-readable output
```

`db-scan` looks in a WordPress install's database for the usual signs of an injection. It is read-only: it runs in a read-only database session, changes nothing and runs none of the site's code. It scans the database the panel has on record for that install. It reads plain tables only: when one of the four WordPress tables it reads (options, posts, users, usermeta) is not a plain table in InnoDB, Aria or MyISAM, it stops without scanning.

It lists:

- `site_url`: the `siteurl` or `home` option points at another host.
- `option_script` and `post_script`: options (transients are skipped) and posts that hold a script loaded from another site, an `<iframe`, `eval(`, `base64_decode(`, `String.fromCharCode(`, `document.write(unescape` or `atob(`.
- `admins`: every administrator account, marked when it was registered in the last 7 days.
- `missing_plugin`: an active plugin whose file is not on disk.
- `mu_plugin`: every PHP file in `wp-content/mu-plugins/`, because WordPress loads those without listing them as plugins.

The scan is heuristic. A finding is a row to look at ("suspicious"), not proof that the site is infected: page builders, ad and analytics plugins store scripts and iframes in the same places. Each check lists at most 50 rows and the scan stops after 60 seconds, so a very large database can end with an error or an incomplete list. For the site's files, use `jabali app integrity-check <install-id>`.

### Database cleanup

```bash
jabali app db-clean plan <install-id>                              # a preview: changes nothing
jabali app db-clean apply <install-id> <plan-id> --items <id,id>   # or --all-fixes
jabali app db-clean undo <install-id> <run-id>
```

`db-clean` fixes what the database scan finds, where the fix is mechanical and can be undone. It is for administrators, from the command line. It runs none of the site's code.

**What it changes**

- `siteurl` and `home`: when one of them points at another host, both are set to the site's address from the panel's record: `https` when the domain has an active certificate (issued or self-signed), `http` when TLS is off for the domain; then the domain (with `www.` when the install uses it) and the install's subdirectory. Nothing of the old value is kept.
- Posts and options: an external `<script src>` or `<iframe>` element is cut out of the post's content or the option's value. External means an `http(s)://` or `//host` address on a host other than the site's domain and its `www.` twin. Only the element's own bytes go; the rest of the value stays byte for byte. Revisions are not touched.
- Must-use plugin files: a file in `wp-content/mu-plugins/` is moved out of the site, only when you name its item with `--items`.

**What it only lists** (marked `manual` in the plan)

- Inline code such as `eval(` or `atob(` in a post or an option.
- A script with no `src`, a script with no end tag, and anything inside an HTML comment or a `<textarea>`.
- An option whose value is PHP-serialized: cutting text out of it would break the lengths stored inside.
- `siteurl` and `home` when `wp-config.php` defines `WP_HOME` or `WP_SITEURL` (the database value is not the one in use), and on a multisite network.
- `siteurl` and `home` when the domain's certificate is pending, failed or has no record while TLS is on: the panel can't tell whether the site answers on `http` or `https`, so it does not guess. Set the two options by hand.
- Values in a table that is not InnoDB, in a column whose character set is not `utf8mb4`, or larger than 4 MiB.

Administrators and active plugins with no file are not part of a plan: `db-scan` lists them, and they are yours to judge.

The elements it removes are the ones the scan lists, and the scan is heuristic: a video embed or an analytics script from another site is an external `<iframe>` or `<script>` too. Read the plan before you apply it.

**Steps**

1. `plan` lists every item with an id (`post:123`, `option:siteurl`, `mu:loader.php`), `fix` or `manual`, the reason, and a short before and after excerpt. A plan holds at most 200 items and is good for 30 minutes.
2. `apply` changes the items you name with `--items`, or every `fix` item with `--all-fixes` (must-use plugin files are never part of `--all-fixes`). An item whose value changed since the plan is skipped and reported. If a database statement fails, nothing is changed. It prints a run id. If the database does not confirm the final commit, the error names the run: its old values are kept, and an undo of that run puts back whatever was stored.
3. `undo` puts back what that run changed. An item is put back only if the site still holds exactly what the cleanup wrote; a must-use plugin file is put back only if no file has taken its name.

After an apply or an undo, the command removes the install's own keys from the Jabali object cache and purges the domain's page cache. If the site uses an object cache the panel cannot flush for that install alone, it prints `object cache present: flush it` and exits with an error: flush that cache yourself. The change itself is already done.

One cleanup command runs per install at a time, and two per server.

**Undo data**

Before anything is changed, the old value of every applied item is saved under `/var/lib/jabali/wp-cleanup/<install-id>/<run-id>/`, readable by root only. It is removed after 30 days, the next time a cleanup command runs on the server. One apply saves at most 256 MiB and the server keeps at most 2 GiB; past that a new plan or apply is refused. The audit log records the item ids and counts (`app.injection_cleanup.plan`, `.apply`, `.undo`), never content.
