# Databases (User)

`/jabali-panel/databases`. Your MariaDB and PostgreSQL databases.

## Per-row data

- Database name
- Engine (MariaDB / PostgreSQL)
- Default DB user
- Size on disk
- Created

## Database naming

Database names are prefixed with your username for isolation: a database you create with name suffix `wp_site` becomes `<your-username>_wp_site`. The prefix is enforced server-side.

## Adding a database

Click **Create database**, supply:

- Engine (MariaDB or PostgreSQL).
- Name suffix.
- Default DB user — pick an existing DB user or create one in the same wizard. The DB user is granted `ALL PRIVILEGES` on the new database.

The database count is checked against your package's `max_databases`.

## phpMyAdmin / Adminer SSO

Each row has an **Open phpMyAdmin** (MariaDB) or **Open Adminer** (PostgreSQL) button. Clicking it:

1. Issues a single-use, short-TTL **SSO token** (panel-internal).
2. Redirects to the web admin URL with the token.
3. The web admin authenticates as the corresponding **shadow account** (CONTEXT.md: SSO Token Resolution).
4. The token is consumed and cannot be reused.

You arrive already logged in to phpMyAdmin (MariaDB) / Adminer (PostgreSQL) with the DB user's privileges.

The Adminer session is limited to the database and engine the link was made for.
Adminer opens only from the panel's **Open Adminer** button; its own login form is turned off.
After you log out or the session ends, open it again from the panel.
Databases are created in the panel; Adminer cannot create them.

## Download + Restore from file

Each row also has **Download backup** and **Restore from file** (both engines):

- **Download** streams a dump of that one database.
- **Restore from file** uploads a dump and replaces the whole database. The
  upload is chunked and async (it beats Cloudflare's ~100 MB origin limit), with
  a progress modal. PostgreSQL accepts plain-SQL **and** pgAdmin's custom / tar
  archive formats and shows the real error on failure. Uploaded dumps run through
  a non-superuser scoped loader into a staging database and only swap onto the
  live name on success, so a bad upload never wipes your database. A dump that
  uses client commands (for example `\!`, `source` or `tee`, or PostgreSQL
  backslash commands) is refused.

## Connecting from an application

Your application connects via a Unix socket (MariaDB listens on loopback only; tenant connections happen over the socket):

```
host=/run/mysqld/mysqld.sock
user=<db-user>
password=<password>
dbname=<your-username>_<suffix>
```

For PostgreSQL:

```
host=/var/run/postgresql
user=<db-user>
password=<password>
dbname=<your-username>_<suffix>
```

PHP applications use the same socket path implicitly when host is set to `localhost`.

Each database user can keep a limited number of connections open at once: at least 50, and more on plans with more PHP workers. A site that opens more gets a "too many connections" error.

## Redis

The **Redis access** card on this page gives you a Redis credential for your
applications. Redis is reachable only over the unix socket
`/run/redis/redis.sock`, as the user `t_<your-username>`. Your keys must start
with the prefix `jt:<your-username>:`; set it as your client's key prefix (for
example phpredis `Redis::OPT_PREFIX` or Laravel `REDIS_PREFIX`). The credential
can read and write only keys under that prefix.

The socket works from your website, from your SSH shell and from your cron
jobs, so queue workers and CLI commands such as `php artisan` use
the same credential.

Commands that work across every user's keys are not available: `KEYS`, `SCAN`,
`FLUSHDB`, `FLUSHALL`, `CONFIG` and the other admin commands. A `FLUSHALL` from
your application fails with `NOPERM`.

### Browsing your keys

`SCAN` and `KEYS` aren't available to you, because they list every user's
keys. To see yours, use **Browse my keys** on the card. The panel lists every
key under your prefix, in every Redis database: its name, database, type and
when it expires. You can search the names, show one database, and delete one
key or several selected keys. Values aren't shown; read them with your
credential, for example `redis-cli` from your SSH shell.

The list is built as you scroll: the panel scans part of the server's keys at
a time, and **Load more** carries on. A name that isn't valid UTF-8 is tagged
`binary`; delete it with `redis-cli`.

An application can list and delete keys through the API:

```
curl -H "Authorization: Bearer <token>" \
  "https://<panel-address>/api/v1/me/redis-access/keys?match=session:*&limit=100"
```

- `match` is a Redis glob for the part of the name after your prefix. It
  defaults to `*`.
- `db` limits the listing to one database (0 to 15).
- `limit` (default 100) is how many keys a call looks for before it stops. It
  is not a hard cap: one scan batch can return more. The most you can ask for
  is set by your hosting package: 500 unless your provider changed it (100 to
  5000). The response's `max_limit` says what yours is.

A call also stops after about 5 seconds of scanning, so it can return fewer
keys than `limit` together with a `next_cursor`. Keep passing `next_cursor` back
until it is `""`; a short page is not the end.

The response is `{"data": [...], "next_cursor": "<db>:<cursor>", "max_limit": <n>}`. Each key has
`db`, `key` (the full name), `name` (without your prefix), `type`, `ttl_ms` (-1
for no expiry) and `expires_at` (UTC, or `null`). Pass `next_cursor` back as
`cursor` for the next page; it is `""` when every database was scanned. A page
can be empty and still have a cursor.

To delete keys, send their full names:

```
curl -X POST -H "Authorization: Bearer <token>" -H "Content-Type: application/json" \
  -d '{"keys":[{"db":0,"key":"jt:<your-username>:session:1"}]}' \
  https://<panel-address>/api/v1/me/redis-access/keys/delete
```

Up to your `max_limit` keys a call (500 unless your package changes it), in a
body of at most 1 MiB. A key outside your prefix refuses the whole call before
anything is deleted. The response is `{"deleted": <n>}`.

For the token, choose **Custom** permissions under **API Tokens**. **Redis: List
keys** allows the listing only. **Redis: Delete keys** allows the delete and the
flush. Neither one can read your Redis password. Listing is rate-limited per
user: about one call a second, with bursts of up to 20.

### Flushing your keys

To delete all your keys, use **Flush my Redis keys** on the card. It deletes
every key under your prefix, in every Redis database, and nothing else.

An application can do the same through the API. `<panel-address>` is the
address you open the panel at, including the port if it has one:

```
curl -X POST -H "Authorization: Bearer <token>" \
  https://<panel-address>/api/v1/me/redis-access/flush
```

Create the token under **API Tokens** with **Custom** permissions and only
**Redis: Delete keys**. That token can delete your Redis keys and do nothing
else.

The flush deletes the keys of the account the token belongs to, so create the
token as that hosting account; an admin can create it while acting as the
user. An admin account has no Linux account and no Redis keys: its own token
gets `409 no_linux_user`.

The response is `{"deleted": <n>, "complete": true}`. One call runs for at most
20 seconds; if you have more keys than that, `complete` is `false` and you call
it again. Flushes are rate-limited per user: about 5 a minute.

## Backups

Database content is included in `account_full` backups. For a single database, use the per-row **Download backup** / **Restore from file** actions above, or phpMyAdmin's / Adminer's own **Export** feature.

## Deleting a database

Per-row **Delete**. Destructive. The DB user remains (it may own other databases); delete the user separately under [Database Users](./db-users.md) when no databases reference it. If revoking a MariaDB database user's grant fails, the database is not dropped and stays listed; fix the cause and run **Delete** again.

## When your databases reach the disk quota

When the databases of your account reach the package disk quota, writes (INSERT, UPDATE, CREATE, ALTER, INDEX) are switched off on them. SELECT and DELETE still work, so you can read and free space. When usage drops back under 90 % of the quota, writes come back, and each database user gets the access shown in the panel at that moment: a grant you removed or lowered while writes were off stays removed or lowered. While writes are off, granting access to a database (also through phpMyAdmin) leaves the write privileges out until they are restored. Writes are off in phpMyAdmin too, and come back there the next time you open phpMyAdmin after the restore.

## CLI

If you have shell access (operators only):

```bash
jabali db list --user <your-id>
jabali db create --user <your-id> --name <suffix>
jabali db delete <id>
```
