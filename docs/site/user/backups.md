# Backups (User)

`/jabali-panel/backups`. Your account-level backup view.

## What you can see

If the administrator has enabled tenant-visible backups for your package, this page shows:

- **Snapshots** — the list of `account_full` snapshots taken for your account, with timestamp, size, and source destination.
- **Backup schedules** — on a plan that allows more than one, your own schedules: what each backs up (the full account, files only or databases only), how often (hourly, every 6 hours, every 12 hours, daily or weekly), the destination, the days to keep, and its next run. On a plan with one schedule, the schedule the administrator configured for your account.
- **Restore** — request restore of a specific snapshot back to your account.

If tenant-visible backups are disabled for your package, the page shows only the [Backup Download](./backup-download.md) card (if even that is enabled).

## Deleting backups

Deleting a backup frees its space shortly after; while a backup to the same destination is running, the deletion waits for it. A backup being deleted shows **Deleting…** and can't be restored or downloaded.

To delete several backups at once, tick their checkboxes and choose **Delete selected**. After one confirmation you see how many were queued for deletion, how many were skipped because they are running or waiting to start (cancel those first), and how many were already being deleted. A backup that is running or waiting to start can't be selected.

If you delete many backups and then start a new one before they are gone, the panel refuses the new backup with the message that your deleted backups are still being removed; try again shortly. While backups are being deleted from a destination, a new manual backup, restore or download on that destination is refused (`backup_deleting`) until the deletion ends; scheduled backups wait and start after it.

## Requesting a restore

Open a backup's **Restore** action. The drawer lists what that backup holds; tick what to bring back:

- **Home directory** — every file of your home, over the live files. Files you added since the backup are kept.
- **Databases** — each one is emptied and loaded from the backup.
- **Mailboxes** — messages from the backup come back; messages you have now are kept, and none are doubled.
- **DNS records** — every domain of the backup is listed. Restoring one replaces its custom DNS records with the backed-up set; the records the panel manages rebuild themselves. A domain with no custom records in the backup is shown greyed out, with "no custom DNS records in this backup", since there is nothing to restore.
- **Domain files** — one domain's folder (`~/domains/<domain>`), without restoring the whole home. Every domain of the backup is listed. The backup's files are written over the live ones; files added since the backup are kept, unless you tick **Delete files added since the backup**, which leaves each selected domain's folder exactly as it was in the backup. Other domains' folders are never touched.

Confirm, then **Restore selected**. The restore runs in the background and the drawer shows what was restored when it ends; it also appears in the backups list. Only domains your account has now are listed: a domain the account no longer has can't be restored into.

## What a restore does *not* include

- Linux account password (you use Kratos for panel login; SFTP uses SSH keys).
- TLS certificates (auto-reissued via Let's Encrypt within minutes of restore).
- Application file ownership for files created by the application after the snapshot.

## Frequency

Snapshot frequency is set by the administrator per package. Typical cadence: nightly with 7 daily / 4 weekly / 12 monthly retention.

## When scheduled backups run

The panel runs your schedules itself: it checks for due backups every minute, whether or not you are signed in.

- A schedule's first run is one interval after you save it. Later runs keep the times of day of that first run, on the server's clock (shown next to the schedules): every 6 hours from 19:29 runs at 01:29, 07:29, 13:29 and 19:29 each day, and weekly runs on the same day and time each week.
- A run that starts late, or a run missed while the panel was down, runs once when it can, and the next one is at its usual time.
- Saving a schedule without changing **How often** keeps its times. Changing **How often** starts again from when you save. Turning a schedule back on waits for its next time; it doesn't start a backup at once.
- Through a daylight saving change the runs keep their times of day. A time the change to summer time skips (02:00–03:00 in Central Europe) is skipped that night, as cron does, and a time that happens twice when the clocks go back runs once. Hourly schedules run every hour across the change.
- If your host restricts backups to a time window, the schedules run inside it.

**Days to keep** keeps every backup the schedule made in that many days, counted back from its newest complete backup. Once a day, early in the morning, the panel removes the older ones. So a schedule that runs every 6 hours with 7 days to keep holds about 28 backups, and a daily one about 7.

Your plan limits how many backups your account holds, so you can keep as many days as that limit holds at the schedule's frequency. The form shows about how many backups the days you pick keep. A schedule can always keep 1 day: an hourly one keeps up to your plan's limit, and at the limit the schedule's oldest backup is removed after the new backup succeeded.

Before the November 2026 release, Days to keep kept only the newest backup of each day, so a schedule that ran several times a day kept one backup a day.

When your account holds as many backups as your plan allows, a schedule with **Days to keep** set removes its own oldest backup after the next run succeeded. It never removes its last backup, or a backup you made yourself or another schedule made.

If your plan's backup limit is set to remove the oldest backup, the oldest backup is removed after the new backup succeeded, so a failed backup never costs you a restore point. Your newest successful backup is never removed.

Your own schedules follow your current plan each time they run. If your plan stops allowing scheduled backups, a backup destination type, or that many schedules, those schedules pause and run again after an upgrade.

## Off-host destination

By default, backups live on the panel host's local disk. If the administrator has configured an off-host destination (SFTP, S3, B2, Azure, GCS, restic REST), snapshots are replicated there automatically — so a panel host failure does not lose the backup data.

## Restoring from an uploaded archive

You can upload a backup archive of your own account and restore from it. This needs a plan that includes backups. The archives you have uploaded and not yet restored may together be no larger than your plan's disk quota, and the server refuses an upload while it is short of free disk space; try again later. An upload you never finish is removed after 24 hours.

## Download

For an ad-hoc download of your account state, use [Backup Download](./backup-download.md). The download produces a fresh snapshot on demand and offers it for direct download.
