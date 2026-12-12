# Users

`/jabali-admin/users`. The list and lifecycle controls for every panel user (administrators and hosting customers).

## What is a User

A panel user combines several pieces of state:

- A Kratos identity (email, password credential, optional TOTP).
- A row in the panel `users` table (display name, role, package assignment, suspension flags).
- A Linux account under `/home/<username>` with disabled shell login (used by SFTP, PHP-FPM, per-user cron, and per-user egress firewall slice).
- A per-user PHP-FPM pool socket at `/run/php/jabali-<username>/fpm.sock`.

The reconciler converges Linux account state, PHP pool drop-ins, quota assignments, and slice limits from the `users` table on each tick.

## List

Columns: username, email, role (admin / user), package, domains, disk used / quota, suspended flag, last login.

Filters: by role, by package, by suspension state, by free-text search across email + username + primary domain.

## Actions per row

- **Edit** — opens [Edit User](./users-edit.md).
- **Reset password** — generates a new password (shown once) and sets it for the panel login, the account's SSH and SFTP, and the stored password, the same way as a password set on **Edit**. If the server account can't be updated, the new password still works for the panel, and the dialog says SSH and SFTP keep the old one; reset again to retry.
- **Reset 2FA** — strips TOTP, security keys and recovery codes; the user keeps their password and passkeys, and can re-enrol on next login.
- **Suspend** — sets `users.is_suspended=1`; the reconciler returns a "suspended" page on every vhost owned by the user. The user's mailboxes stop signing in: IMAP, POP3, SMTP submission, JMAP and webmail. Mail to them is still accepted and stored, so nothing is lost, and they can sign in again as soon as the user is unsuspended. Suspending and unsuspending both clear Stalwart's webmail login cache, so the change reaches webmail at once. A suspension also stops what runs without a login:
  - **Cron jobs** — every timer of the user's comes off and a run in progress is stopped, including an old job that still runs as root. **Run now** is refused while the user is suspended, and a job added or turned on for the user in the meantime is saved but doesn't run.
  - **Python and Node.js apps** — each app is stopped and stays stopped across reboots. Start, restart and rebuild are refused while the user is suspended.
  - **Databases** — every MariaDB and PostgreSQL account of the user's refuses new logins, and its open connections are closed. So do the accounts phpMyAdmin and Adminer sign the user in with: an open phpMyAdmin or Adminer session stops working, and neither opens for the user until the suspension is lifted. An account created for the user during the suspension is locked too. An account that another user also uses is left unlocked, so that user isn't locked out.

  The panel keeps all of this in place while the suspension lasts. Unsuspending undoes exactly what the suspension changed: the enabled cron jobs come back (a job the user had disabled stays disabled), the apps that were running start again, and the database accounts the suspension locked are unlocked. An account locked for any other reason stays locked.
- **Delete** — destructive; removes domains, databases, mailboxes, OS account, `/home/<user>`, and all related rows.

## Changes to an administrator account

These changes need a sign-in within the last hour:

- setting an administrator's password on **Edit**, or **Reset password** or **Reset 2FA** on an administrator;
- making an account an administrator, or removing administrator from one;
- unsuspending or deleting an administrator;
- creating an administrator.

If you signed in longer ago, the panel asks you to sign in again and brings you back to the page; then make the change again. An API token can't make these changes. The same changes to a hosting customer's account work as before. An administrator can't be suspended. The `jabali user …` commands on the server aren't affected.

## Create

Top-right **Create User** button opens [Create User](./users-create.md).

## CLI parity

Every operation here has a CLI equivalent:

```bash
jabali user list
jabali user create --username … --email … --password-stdin
jabali user password <email>
jabali user 2fa-reset <email>
jabali user delete <email>
```

Direct-DB path; bypasses the HTTP layer, runs from the panel host.

Deleting a user now removes its Kratos identity as well as the DB row and OS account, so the username and email free up immediately and the same user can be recreated. To clear an identity orphaned by an older build (a delete that left the identity behind, so recreate failed with "username taken"):

```bash
jabali admin purge-orphan-identities                       # dry-run, lists orphans
jabali admin purge-orphan-identities --username <name> --apply
```

## Audit

Every action above writes an audit row: actor user, subject user, action, result. See [Audit Log](./audit-log.md).
