# Virtualmin Migration

Jabali connects to Virtualmin over live SSH as `root`. Each top-level virtual server becomes one Jabali account. Its sub-servers become additional domains of that account.

## What gets migrated

| Asset | Behavior |
|---|---|
| Website files | Jabali copies each domain's web directory (usually `public_html`) to `/home/<account>/domains/<domain>/public_html`. |
| Alias servers | Each alias server becomes a web domain alias of its target domain and serves the same site. Jabali marks the alias as verified because an administrator ran the migration. |
| MySQL and MariaDB databases | Jabali dumps each database and restores it as `<account>_<database>`. If that name already exists, Jabali leaves the database in place, lists the skipped dump in the report and continues with the others. |
| Mailboxes | Jabali copies Maildir contents with rsync. On the source, rsync runs as the owner of the mailbox's home directory. |
| Forwarders | Jabali forwards mail only from an address with a local mailbox. It skips aliases without a mailbox, such as `orders@` forwarding to `info@`. Look for `forwarder_orphan:<address>→<target> (no local mailbox)` in the restore warnings and recreate these forwards by hand. The wizard leaves imported forwards disabled. Review the targets before enabling them. |
| DNS | Jabali reads each domain's BIND zone from `/var/lib/bind/<domain>.hosts` and drops the apex NS and A records. A records that pointed at the old server now point here. Jabali skips Virtualmin's `admin.` host unless you import it as a domain. Jabali drops the source mail records (MX, SPF, DKIM, `mail.` and `webmail.`) and generates its own when the domain uses Jabali mail. Domains with DNS hosted elsewhere keep it there. |
| SSL | The export includes each domain's certificate and key when Jabali can read them safely. The wizard does not install the source certificate or key. Jabali never uses a self-signed source certificate and records `ssl_skip:<domain>` in the restore warnings. Let's Encrypt issues a fresh certificate once the domain points here. |
| Cron jobs | Jabali reads the account's crontab and imports supported jobs. |
| SSH keys | The export includes the account's `.ssh/authorized_keys` when readable. The wizard resets SSH access. Add trusted keys again on the SSH Keys page. |

### Alias servers

Review the `virtualmin_aliases` summary in the restore warnings. It lists each created alias and its target by name. Jabali skips aliases whose target is missing or belongs to another account. It never creates an alias under another account's domain unless that account has explicitly delegated subdomains.

To revoke an alias's verification, open the target domain in the admin panel and choose **Edit domain → Aliases → Revoke**. The alias stops serving the site and appears on **Domain ownership proof** until the owner proves the name again.

Jabali does not copy the alias's DNS zone. Point the alias name's DNS directly at this server. Once it resolves here, Jabali adds the alias to the site's certificate.

### Passwords

**Carry over source passwords** is off by default. Turn it on only for a trusted migration with the same owner.

- **Database users** — Each restored database gets a user named `<account>_<database>` with a new temporary password. Reset it in the panel if you need direct access. With the option on, the top-level server's MySQL user keeps its original password hash and gets grants on the restored databases. This requires a usable `mysql_native_password` hash for the user at `localhost`. Check the report for user name conflicts.
- **Mailboxes** — With the option off, new mailboxes get random passwords. With the option on, Jabali keeps a password only when Stalwart can verify the source hash. Debian and Ubuntu use yescrypt (`$y$`) for Virtualmin mailbox passwords by default, so expect to reset every mailbox password even with **Carry over source passwords** on. Jabali creates the server owner's mailbox (`<account>@<domain>`), which always needs a password reset. Before users sign in, reset passwords in the panel for all mailboxes listed in the report, including locked mailboxes and those with missing or unsupported hashes.

## What is not migrated

- **PostgreSQL databases** — Jabali skips these databases. Look for `virtualmin_postgres_skipped` in the job's restore warnings.
- **Forwarders to programs or files** — Jabali skips these targets and records the forwarding address. It also omits `postmaster`, `webmaster`, `abuse` and `hostmaster` forwards that go only to server owners.

## What you need on the source

Use a root SSH password or private key. Virtualmin archive uploads are not supported. The source needs the Virtualmin CLI and rsync. For MySQL or MariaDB, root needs local database access for the dumps.

Jabali uses Virtualmin's read-only list commands. It leaves the source accounts and their data unchanged. It reads home files as the account user, never as root. It stages each account in a private directory under `/tmp` and writes one root-only archive in `/tmp`. Jabali downloads the archive and requests its removal from the source.

## Operator workflow

1. Open `/jabali-admin/migrations`, click **New migration** and select **Virtualmin (virtual servers)**.
2. Enter the source host, SSH port, `root` and the SSH credentials. Click **Next: discover accounts**.
3. Select the accounts to move and continue to **Review**.
4. Choose whether to include mailboxes, DNS zones, SSL certificates and cron jobs. Review **Carry over source passwords**, then click **Create batch**.
5. Open each job. Under **Restore summary**, check **N warnings during restore** for skipped databases, required password resets and Virtualmin export notes. Compare the domains, aliases and forwarders with Virtualmin. Check SSL after pointing DNS at Jabali.

## Report notes

On the job page, Virtualmin export and restore notes appear as `virtualmin_<code>:<detail>` in **N warnings during restore** under **Restore summary**.

| Code | Meaning |
|---|---|
| `home_unexpected` | The top-level home differs from `/home/<account>`. Jabali skips the website directories, Maildirs and SSH keys there. |
| `ssl_skipped` | Jabali could not safely export the domain's certificate and key. Once DNS points here, use the domain's SSL toggle to issue a certificate if needed. |
| `alias_skipped` | The alias points to a domain outside the account's exported domains. Check its target in Virtualmin. |
| `alias_not_created` | Jabali skipped the alias during restore. Look for `virtualmin_alias_not_created:<alias>: <reason>` in the restore warnings. |
| `postgres_skipped` | Jabali skipped a PostgreSQL database. |
| `forwarder_target_skipped` | A target was not a valid email address. The detail identifies the forwarding address. |
| `zone_missing` | The domain's BIND zone file was missing, a symlink or not a regular file. Check the DNS records. |
| `mailbox_hash_skipped` | The mailbox's Unix user, user ID or home directory failed the export checks. Reset the mailbox password. |
| `db_user_hash_unavailable` | Jabali could not get a usable native password hash for the MySQL user. Check the application's database credentials. |
