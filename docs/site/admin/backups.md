# Backups (Admin)

`/jabali-admin/backups`. The parent surface for backup destinations, schedules, retention, and restore.

## Tabs

- **Destinations** — see [Backup Destinations](./backup-destinations.md).
- **Schedules** — see [Backup Schedules](./backup-schedules.md).
- **Retention** — global default plus per-schedule overrides.
- **Restore** — see [Backup Restore](./backup-restore.md).
- **History** — every backup run with destination, kind, size, duration, result.

## Backup kinds

- **`account_full`** — one user's entire account: home directory, all databases owned by the user, all mailboxes in the user's domains, DNS records, cron jobs, app installs.
- **`system_backup`** — the whole panel host: 7 stages comprising three rolling panel-DB dumps, OS users, Stalwart state, Kratos state, hosted sites, config snapshot, then a single restic snapshot wrapping all of the above.

Both kinds are restic-backed: deduplicated, encrypted at rest, multi-destination.

## Default schedule

The installer creates no schedules by default; the operator picks the cadence per environment. Common starting point:

- `account_full` per user nightly at 03:00 local, 7 daily / 4 weekly / 12 monthly snapshots.
- `system_backup` weekly Sunday 04:00 local, 4 weekly / 6 monthly snapshots.

## What is *not* backed up

- The kernel and OS packages.
- `/proc`, `/sys`, `/tmp`, `/var/cache`.
- Restic itself (use a `b2` / `s3` destination with its own provider-side history, or a second restic repo, for disaster-recovery of the panel's own backup state).

## Run history

The Backups tab lists every backup and restore. A scheduled or Full Server run is one row that expands to its jobs.

- **User**: the account, `System`, or a run's scope (`system + 12 accounts`).
- **Destination**: the destination's name and kind, for example `Offsite (SFTP)`. `Local` is the server's own repository, `Uploaded file` a restore from an uploaded backup, `Several` a run that wrote to more than one destination, and `Deleted destination` one that has been removed since.
- **Type**, **Status**, the data added after deduplication, the logical size, and when it started.

Expanding a row lists its jobs with the full job ID (with a copy button) and when each was created, plus Download, Log, Restore, Cancel and Delete. **Log** shows the job's stage-by-stage log.

## Deleting backups

Deleting a backup frees its space shortly after; while a backup to the same destination is running, the deletion waits for it. A backup being deleted shows **Deleting…** and can't be restored or downloaded.

**Delete** on a job and **Delete** on a run (which deletes every finished job of the run) only mark the backups; the server forgets their snapshots in the background and then removes the rows. Running and waiting jobs are skipped: cancel them first.

To delete many backups at once, tick the checkboxes of manual backups, or of the jobs inside an expanded run, and choose **Delete selected** (at most 500 at a time). After one confirmation you see how many were queued, how many were skipped because they are running, and how many were already being deleted.

A deletion that fails is retried with a growing wait (1 minute, 5 minutes, 30 minutes, then every 2 hours). Hover over **Deleting…** to read the last error. After five failed attempts for a destination, an administrator notification names the destination and how many backups are stuck.

Each finished batch writes one line to the panel log (`backup delete: batch done`) with the destination, the number of backups and the number of snapshots removed.

While backups are being deleted from a destination, a new manual backup, restore or download on that destination is refused (`backup_deleting`) until the deletion ends; scheduled backups wait and start after it.

If the panel restarts while a destination is being cleaned, or the cleanup runs longer than two hours, a backup started on that destination before the cleanup finishes can fail with a repository-lock error. The cleanup still finishes and later backups run normally.

A destination that still holds backups waiting to be deleted can't be removed: it answers `backup_deleting` until they are gone.

## Uploaded backups

Account backups uploaded from another server with **Restore from Upload** are
listed above the run history, with **Restore** and **Delete**. See
[Uploaded backups stay on the server](./backup-restore.md#uploaded-backups-stay-on-the-server).

## CLI

```bash
jabali backup destination list
jabali backup destination create --kind sftp --name daily-offsite --url sftp:backups@backup.example.com:/srv/restic
jabali backup destination test daily-offsite

jabali backup schedule list
jabali backup schedule create --kind account_full --user <id> --destination daily-offsite --cron "0 3 * * *" --keep-daily 7

jabali backup scheduler tick    # manual trigger of all due schedules
```
