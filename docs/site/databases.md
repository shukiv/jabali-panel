# Databases

MariaDB and PostgreSQL, per-user databases and DB-users, with SSO into phpMyAdmin (MariaDB) / Adminer (PostgreSQL).

## Engines

- **MariaDB** — primary, installed by default from the OS packages (`mariadb-server` and `mariadb-client`). Debian 13 ships MariaDB 11.8; existing Ubuntu 24.04 servers use the Ubuntu 10.11 package series. It listens on `127.0.0.1:3306` only, so no remote host can reach it. Local clients use the Unix socket.
- **PostgreSQL** — installed alongside, off by default. Per-user DBs create on demand.

(Both are connected to the panel itself via Unix socket; the panel DB connection string is `unix:///run/mysqld/mysqld.sock`.)

## Per-user DBs

`/jabali-panel/databases`:

Databases are shown in a **tabbed view** (MariaDB and PostgreSQL side by side).

- **Create database** — pick the engine, name (`<user>_<suffix>` prefix enforced by `db_admin` policies), default DB user.
- **Create DB user** — username + password (shown once). The agent provisions the user with `GRANT ALL ON <user>_*.* TO …`. For PostgreSQL, a DB-user granted to a database gets usable schema access, not just a bare `CONNECT`.
- **phpMyAdmin SSO** (MariaDB) — single-use, short-TTL **SSO Token** (CONTEXT.md). Click "Open phpMyAdmin" → land authenticated as the DB user.
- **Adminer SSO** (PostgreSQL) — same single-use SSO flow into **Adminer** (6.2.0, with a ported SSO plugin). The session is limited to the database and engine the link was made for. Adminer's own login form is turned off. `jabali update` applies the plugin to existing servers.

### Per-database Backup / Restore

Each database row has **Download backup** and **Restore from file** actions, for
**both** MariaDB and PostgreSQL:

- **Download** streams a dump (`--no-owner --no-privileges` for Postgres).
- **Restore from file** uploads a dump and replaces the whole database. The
  upload is **chunked and async** to beat Cloudflare's ~100 MB / 524 origin
  limits, with an upload-progress modal.
- PostgreSQL restore accepts plain-SQL **and** pgAdmin's default custom / tar
  archive formats and surfaces the real loader error, not a generic failure.
  Uploaded dumps are never loaded as a superuser — they run through a
  per-database non-superuser scoped role and are built in a throwaway staging
  database, swapped onto the real name only on success (a bad upload never wipes
  the live database).
- A restored PostgreSQL database's tables belong to its first database user.
  When no user is granted on it, they belong to a role that can't sign in,
  never to the server's `postgres` role, and the first user you grant on it
  takes them over.

See [Backups](./backups.md) for account- and server-level restore.

### Moving a database to another account

An admin can move a MariaDB database to another account: **Change owner** on the
database row, or `jabali db chown <database> <new-owner>`. The database and the
database users bound only to it are renamed onto the new owner's prefix.

Every moved database user gets a new random password, and its open connections
are ended, so the previous owner's old password and sessions stop working. The
new passwords are shown once, in the result of the move (in the panel and on the
command line). Copy them then and give them to the new owner: the panel keeps
only a hash, and they are not written to the log or the audit trail. Update any
app config that used the old name or password.

## Admin DB Ops

`/jabali-admin/settings` → Database section:

- **Root password rotation** — agent-dispatched, audited. New password stored encrypted in `panel_db.db_admin_secrets`.
- **Curated config tune** — change a whitelisted set of MariaDB / PostgreSQL config keys (`innodb_buffer_pool_size`, `max_connections`, `query_cache_size`, etc.). The reconciler converges the change (`db_tuning_reconcile.go`) and the agent applies via `db.config.apply`.
- **Maintenance** — `OPTIMIZE TABLE`, `ANALYZE`, `CHECK`, `REPAIR` against selected DBs.
- **Processlist** — live processlist; one-click `KILL <id>`.
- **Admin phpMyAdmin SSO** — privileged shadow account (`__M46_ADMIN_ALL__` sentinel — see CONTEXT.md), full server access.

Every privileged DB action is a **Privileged DB Admin Action** in domain language: agent-dispatched, audited (success + failure), announced via notifications.

## SSO Token Resolution

The single security-critical decision (`SSO Token Resolution`, CONTEXT.md): an `SSO Token` resolves to either

- the privileged shadow account (admin-scope, sentinel `__M46_ADMIN_ALL__`), **or**
- a per-DB-user scoped shadow account (ownership check passes).

The handler in `panel-api/internal/api/databases_admin_ops.go` is the adapter; the resolution module is what makes the call.

## Architecture

- **MariaDB loopback only** — MariaDB listens on `127.0.0.1` only, not on public addresses. phpMyAdmin, the panel and user apps connect via socket; Stalwart connects over `127.0.0.1:3306`.
- **Socket peer auth** for the panel itself — the `jabali` Linux user is the DB owner; no password needed for the panel's own connection.
- **Root password alongside socket peer auth** — root has a password (so `mysql -uroot -p` from a console still works) plus socket peer auth (so the panel never sends it).
- **No program execution from phpMyAdmin or Adminer** — their PHP pool (`jabali-pma`, user `www-data`) disables the command-exec functions, `putenv` and `mail`, so a flaw in either app cannot start programs that would read other sites' files. See [Security → AppArmor](security.md#apparmor).
- **Own session folder** — phpMyAdmin and Adminer keep their sessions in `/var/lib/jabali-pma/sessions` (readable only by the pool's user, files older than an hour are removed), not in the shared `/tmp`. The update that introduced this signs out open phpMyAdmin sessions once; open it again from the panel.
- **Logout ends the sign-in** — logging out of phpMyAdmin also ends the saved sign-in, so the browser's back button or an old tab cannot reopen the database; open phpMyAdmin again from the panel.
- **Reconciler-converged tuning** — never edit `/etc/mysql/mariadb.conf.d/jabali.cnf` by hand; the reconciler will overwrite.

## CLI

```bash
jabali db list [--user <id>]
jabali db create --user <id> --name suffix
jabali db delete <id>
jabali db user create --user <user> --name <name>
```
