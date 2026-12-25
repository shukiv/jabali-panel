# Disk Usage

`/jabali-panel/disk-usage`. Shows where your account's storage goes: files, email and databases, against your disk quota. **Disk Usage** is in the side menu.

## What the page shows

The top row has one card per figure:

- **Total Used**: everything counted against the account.
- **Files**: the size of your home directory, with its share of the total.
- **Email**: the size of your mailboxes, with its share of the total. The card is hidden when the mail module is off on this server.
- **Databases**: the size of your MariaDB and PostgreSQL databases, with its share of the total.
- **Quota Status**: the percentage of your quota in use and the quota size. With no quota it reads **Unlimited** and "No quota enforced".

Below the cards, **Storage Quota Usage** is a bar with the same percentage, and the used and quota sizes.

Three cards break the total down:

- **Files & Folders** is a tree of your home directory. Each folder shows its size including everything inside it. Open a folder to load the next level. An empty home directory shows "Home directory is empty". **View all files** opens [Files](./files.md).
- **Email Mailboxes** lists each mailbox and its size. With none it shows "No email usage yet". **View all mailboxes** opens [Mailboxes](./mailboxes.md).
- **Databases** lists each database, its engine and its size. With none it shows "No databases". **View all databases** opens [Databases](./databases.md).

The mailbox and database tables sort by size, largest first; click the **Size** heading to change the order. A table with more than 8 rows is paged.

## How current the figures are

The page shows the last measured snapshot. Its heading says when it was computed, for example "Computed 5 min ago". File and database sizes are recomputed automatically each day, and email usage is sampled periodically.

When you open the page and there is no snapshot, or the snapshot is more than one hour old, the page measures once by itself and shows "Calculating…" until it finishes. If no snapshot exists yet, you see "Calculating your disk usage…", or "No disk-usage snapshot yet — click Refresh to calculate." when no measurement is running.

**Refresh** measures again on request.

The [Dashboard](./dashboard.md) has a **Disk usage** card with the used and quota figures. Your administrator sets the quota; see [Resource limits](../resource-limits.md).
