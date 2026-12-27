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
- **Reset password** — generates a new password (shown once) and sets it for the panel login, the account's SSH and SFTP, and the stored password, the same way as a password set on **Edit**. SSH and SFTP change only for a server account the panel created. If the server account can't be updated, the new password still works for the panel, and the dialog says SSH and SFTP keep the old one; reset again to retry.
- **Reprovision** — on a user's page, creates the server account and home folder again using a new password. If a server account with that name already exists, reprovision stops with `os_account_exists` and the panel does not take the account over. A warning after user creation means the panel account was saved but server account setup failed; the warning includes the failure reason and links to this action.
- PHP pool reconciliation requires the user's home folder. If the pool is marked **error** with a missing-home message, use **Reprovision** to restore the home before the next pool apply.
- **Reset 2FA** — strips TOTP, security keys and recovery codes; the user keeps their password and passkeys, and can re-enrol on next login.
- **Suspend** — sets `users.is_suspended=1`; the reconciler returns a "suspended" page on every vhost owned by the user. The user's mailboxes stop signing in: IMAP, POP3, SMTP submission, JMAP and webmail. Mail to them is still accepted and stored, so nothing is lost, and they can sign in again as soon as the user is unsuspended. Suspending and unsuspending both clear Stalwart's webmail login cache, so the change reaches webmail at once. The user's FTP and SFTP accounts can't sign in while the account is suspended; after unsuspending, they can sign in again from the reconciler's next pass (a minute by default). A suspension also stops what runs without a login:
  - **Cron jobs** — every timer of the user's comes off and a run in progress is stopped, including an old job that still runs as root. **Run now** is refused while the user is suspended, and a job added or turned on for the user in the meantime is saved but doesn't run.
  - **Python and Node.js apps** — each app is stopped and stays stopped across reboots. Start, restart and rebuild are refused while the user is suspended.
  - **Databases** — every MariaDB and PostgreSQL account of the user's refuses new logins, and its open connections are closed. So do the accounts phpMyAdmin and Adminer sign the user in with: an open phpMyAdmin or Adminer session stops working, and neither opens for the user until the suspension is lifted. An account created for the user during the suspension is locked too. An account that another user also uses is left unlocked, so that user isn't locked out.
  - **SSH and SFTP** — the account cannot sign in over SSH or SFTP, SSH keys included, and its open SSH and SFTP sessions are ended. The account keeps its SFTP-only limits while suspended. Its FTP and SFTP subaccounts are refused as well, and sign in again once the user is unsuspended and the subaccounts are enabled.

  The panel keeps all of this in place while the suspension lasts. Unsuspending restores the domains disabled by the account suspension, the enabled cron jobs, apps that were running, and database accounts the suspension locked. A domain an admin had already disabled stays off, and a domain suspended for bandwidth stays off until its quota allows it to return. A job the user had disabled stays disabled, and a database account locked for any other reason stays locked.
- **Delete** — destructive; removes domains, databases, mailboxes and all related rows. The server account and `/home/<user>` are removed only when the panel created that account; otherwise they stay in place, and the panel says so. Removal of a large home continues in the background and retries until complete. When the deleted account is an admin, the root cron jobs it created are removed with it.

  If the panel cannot list the account's domains, databases, database users or Docker apps, deletion stops and the account stays in place. Fix the cause and run **Delete** again to finish. A failed database cleanup returns `db_cleanup_failed` with an `objects` list naming what could not be cleaned up (for example, `databases (list failed)`). A failed Docker app listing or teardown returns `docker_teardown_failed`.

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

Deleting a user removes its Kratos identity and panel row. The panel removes the Linux account only when its UID is recorded as created by the panel; otherwise the server account stays in place. A username that already exists as a server account is refused during user creation. SSH/SFTP sync also skips server accounts the panel did not create. To clear an identity orphaned by an older build (a delete that left the identity behind, so recreate failed with "username taken"):

```bash
jabali admin purge-orphan-identities                       # dry-run, lists orphans
jabali admin purge-orphan-identities --username <name> --apply
```

## Resellers

On a user's overview, **Make reseller** grants a hosting account the ability to manage customer accounts. Set account, disk and bandwidth totals there; allocated values show the current customers' use. Attach and package changes check these totals before they are saved, so a reseller cannot oversell its allocation. Packages with unlimited disk or bandwidth cannot be offered to reseller customers.

Choose the hosting packages a reseller may assign. To attach an existing account, or an account created by an import, first assign it one of those packages, then use **Attach accounts**. Each selected account is attached separately and the drawer reports the result for each. **Detach** removes the reseller relationship and leaves the account itself in place. Attaching or detaching an account revokes all of its API tokens, and the account owner gets a notice.

A reseller can make its own packages from its allowed packages. Each one starts as a copy of an allowed package and can only be lower: less disk, fewer domains, a feature switched off. These packages are listed on the reseller card, read-only. They do not show in Hosting Packages.

When you lower a limit or switch off a feature in one of your packages, every reseller package made from it is lowered the same way. You cannot take a package off a reseller's allowed list, or delete it, while that reseller has packages made from it.

Suspending a reseller suspends its customers as well. A reseller with customers cannot be deleted or have its reseller role removed; detach its customers first. Deleting a reseller, or removing its reseller role, deletes its own packages; this is refused while any account is still on one of them.

The equivalent CLI operations are available through `jabali reseller show`, `make`, `unmake`, `quota`, `packages`, `attach`, and `detach`.

## Audit

Every action above writes an audit row: actor user, subject user, action, result. See [Audit Log](./audit-log.md).
