# Migration

`/jabali-admin/migrations`. Parent page for the cPanel / DirectAdmin / Hestia / Virtualmin / WHM / Jabali ingest pipelines. Each source has its own subpage.

- [cPanel migration](./cpanel-migration.md)
- [DirectAdmin migration](./directadmin-migration.md)
- [HestiaCP migration](./hestiacp-migration.md)
- [Virtualmin migration](./virtualmin-migration.md)
- [Jabali-to-Jabali migration](./jabali-migration.md)
- [WHM migration](./whm-migration.md)

## Pipeline shape (shared)

Every source uses the same four-phase pipeline:

1. **Analyze** — inspect the uploaded archive, list users, domains, databases, mailboxes, DNS zones, cron jobs. No write yet.
2. **Fix-perms** — chown / chmod normalisations to match Jabali's per-user pool layout.
3. **Validate** — DB password hashes parseable, DNS zone files valid, mail account schemas consistent.
4. **Restore** — create the panel user, ingest each domain, database, mailbox, cron job. Hand off to the reconciler for vhost render and per-user state convergence.

Each phase logs to a structured per-job journal viewable from `/jabali-admin/migrations/<id>`.

For a live pull from DirectAdmin, CloudPanel, CyberPanel or Plesk, Jabali builds the export on the source server in a private temporary folder with a unique name, readable only by root, and removes that folder when the export ends. The export archive is a unique root-only file in `/tmp` on the source; Jabali deletes it after downloading it, and also when the download fails. A Plesk live pull copies mailboxes for every domain in the subscription, including the main domain and all additional domains.

Live copies leave out device files, FIFOs and sockets, and mail copies also leave out symbolic links. The job report lists what was left out.

## Apps on imported accounts

An import registers the WordPress, Joomla, Drupal and Magento sites of each imported account as apps, so they show in the panel. The import prints a line such as `apps: 3 found, 3 registered`.

Accounts imported before 2026-11-23 have no app rows. Run the scan once per account. Running it again is safe: an app that is already registered is skipped.

```bash
jabali app scan --user <username>

# every account that has a username
jabali user list --json | jq -r '.users[].username // empty' | xargs -n1 jabali app scan --user
```

## Page surface

- **Incoming archives** — files uploaded but not yet started.
- **In-flight jobs** — currently running; per-row progress percentage + current phase.
- **Completed jobs** — succeeded or failed; click for full per-stage log.

On a failed job's page, **Retry (resume)** queues the job again and the page follows the new run live, with no reload. A job that no longer exists shows "Migration job not found" with a link back to the list; any other load error shows the error and a **Try again** button.

## Upload paths

- Web upload: drag-and-drop on the page.
- SCP: drop the archive into `/var/lib/jabali/migrations/incoming/` and refresh the page.

The web upload chunks large files; SCP is faster for >1 GiB archives over slow links.

## Stop-the-world semantics

Each pipeline run targets a single destination user. While that user's domains, databases, and mailboxes are being created, panel-side writes against the same user (UI or CLI) are queued and applied after the run completes. Reads remain available.

## Importing into an existing account

An import into an account that already exists is refused unless this migration created that account (a re-run or resume) or an admin confirms it. The job page asks for that confirmation and names the account; on the CLI, pass `--adopt-existing-user`. The confirmation is recorded in the audit log. A panel administrator account, a suspended account or an account under security containment can't receive an import. A migration from another Jabali server always creates its accounts: an account mapped to an existing one stops at the import with an error, so leave those on "Create new user".

In a bulk import, a source account mapped to an existing account also stops for this confirmation on its own job page. Jobs started before this update ask for the confirmation once when they are resumed.

A live pull of a source account mapped to an existing account does not start the import on its own; confirm it on the job page.

## After-the-fact tidy

After a successful restore:

```bash
jabali domain prune-orphans            # list nginx sites with no panel row
jabali domain prune-orphans --apply    # delete them
```

Catches domains the source had soft-deleted but the cpmove archive still referenced.

## Limitations

- **No live migration.** Each pipeline is offline relative to the destination user.
- **No Plesk** — the Plesk backup format is not currently supported.
- **No CSF / LFS rule translation.** Carry over allowlists manually into [CrowdSec Allowlists](./crowdsec-allowlists.md).
