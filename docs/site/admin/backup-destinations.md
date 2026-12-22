# Backup Destinations

Backups → Destinations. The list of repositories the panel can write restic snapshots to.

## Supported destination types

| Type | Configuration |
|---|---|
| **Local** | Filesystem path on the panel host. Cheapest, no off-host disaster recovery. |
| **SFTP** | Host, user, SSH key path or password. Off-host on a server you control, or an SFTP-only account (a storage box or NAS user without shell access). |
| **S3** | Endpoint, region, bucket, access key, secret key. Works against AWS S3, MinIO, Wasabi, Cloudflare R2, any S3-compatible service. |
| **Backblaze B2** | Account ID, application key, bucket. |
| **Azure Blob** | Account name, account key, container. |
| **Google Cloud Storage** | Bucket, path to a service-account JSON key. |
| **Restic REST server** | URL, optional bearer token. For self-hosted restic-rest-server (HTTPS recommended; `JABALI_RESTIC_INSECURE_TLS` to allow self-signed). |

## Adding a destination

1. **Add destination** → pick a type → fill in credentials.
2. The form refuses to save until the credentials parse syntactically.
3. Click **Test** before going live. The test action:
   - Connects to the destination.
   - Verifies write permission.
   - If no restic repository exists at the chosen path, runs `restic init` (auto-init).
4. On success, the destination is available for selection in [Schedules](./backup-schedules.md).

## Repository password

Each destination's restic repository password is stored AES-256-GCM-sealed on its row in the panel database. A destination whose password was never rotated uses the shared legacy password file. The UI never shows the password, and restic cannot read snapshots without it. To get a copy for emergency recovery, rotate it: `jabali backup destination rotate-password <id-or-name>` re-keys the repository, keeps every snapshot readable, and prints the new password once. Backups, restores and the nightly retention sweep all use the destination's own password from then on.

## Credentials

Backend credentials (access keys, secrets) are stored in files the panel writes and reads itself. Only these variables are accepted; any other variable is refused when saving and ignored when a backup runs.

### AWS S3

- `AWS_ACCESS_KEY_ID`
- `AWS_SECRET_ACCESS_KEY`
- `AWS_SESSION_TOKEN`
- `AWS_DEFAULT_REGION`
- `AWS_REGION`

### Backblaze B2

- `B2_ACCOUNT_ID`
- `B2_ACCOUNT_KEY`

### Azure Blob

- `AZURE_ACCOUNT_NAME`
- `AZURE_ACCOUNT_KEY`
- `AZURE_ACCOUNT_SAS`
- `AZURE_ENDPOINT_SUFFIX`

### Google Cloud Storage

- `GOOGLE_PROJECT_ID`
- `GOOGLE_APPLICATION_CREDENTIALS`
- `GOOGLE_ACCESS_TOKEN`

`GOOGLE_APPLICATION_CREDENTIALS` must name a service-account JSON key file owned by root, not writable by group or others, in directories owned by root that only root can write. Credential types other than `service_account` (such as `external_account`, `authorized_user`, or `impersonated_service_account`) are refused because they can make the Google auth library read other files, call other URLs, or run commands.

### Restic REST server

- `RESTIC_REST_USERNAME`
- `RESTIC_REST_PASSWORD`

### SFTP

- `SSHPASS`

## Multi-destination by schedule

A schedule may target multiple destinations. Restic writes to each in turn. Bandwidth and storage cost are paid once per destination; deduplication happens per repository, not across repositories.

## Health

The first test or backup of an empty SFTP destination creates the repository there, folder and parent folders included, over SFTP, so the account needs no shell access for it.

The panel tests a destination only when you click **Test** or run `jabali backup destination test`. It does not re-test destinations on a schedule. A test that fails shows the SFTP or restic error, including on a panel behind Cloudflare, and the panel logs it as `backup destination test failed` with the destination ID. A backup that fails fires `backup.fail` ([Notifications Events](./notifications-events.md)).

## Removing a destination

Forbidden if any schedule targets it. Reassign or delete the schedules first.

## CLI

```bash
jabali backup destination list
jabali backup destination get <id-or-name>
jabali backup destination create --kind sftp --name daily-offsite --url sftp:backups@backup.example.com:/srv/restic
jabali backup destination update daily-offsite --sftp-auth key --sftp-key-path /root/.ssh/backup
jabali backup destination test daily-offsite
jabali backup destination delete daily-offsite
```
