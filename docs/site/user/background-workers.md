# Background workers

`/jabali-panel/workers`. A background worker is a long-running process of your account, such as a queue consumer or a bot. Unlike a [cron job](./cron-jobs.md), which starts at a time and ends, a worker is kept running: when it exits, it is started again as its restart policy says.

A worker runs as your account, inside the same resource limits as the rest of the account. It stops while the account is suspended, or contained with the cron effect, and starts again when that is lifted.

## Requirements and limits

- Background workers need **SSH access in your hosting package**. Without it the page shows a notice, and a worker cannot be created, turned on or restarted.
- An account can have as many workers as its hosting package allows (10 unless your administrator changed it).
- Names are unique per account and follow the same rule as cron job names (at most 100 characters, no control characters).

## Adding a worker

Click **Create worker** and fill in:

- **Name**: a label for the worker.
- **Command**: one line, split into words the way a shell splits it, so quotes group words. A `#` and line breaks are not allowed. The program is a bare name or an absolute path.
- **Working directory**: optional. It must be an absolute path inside your home folder. Empty means your home folder.
- **Environment**: optional name and value pairs the process starts with. Values are stored encrypted and are shown only to you, when you edit the worker.
- **Restart policy**: **Always** starts it again whenever it exits, **On failure** only after it failed (the default), **Never** leaves it stopped.
- **Restart delay**: seconds to wait before starting it again, from 1 to 3600 (default 5).
- **Memory limit (MB)**: optional, from 16 to 1048576.
- **CPU limit (%)**: optional, from 1 to 6400. 100 is one CPU core.
- **Enabled**: on by default. A worker that is turned off does not run.

A limit left empty sets no limit of its own; the account's limits still apply. If your hosting package sets a memory or CPU limit, a worker limit above it is refused.

## The list

Each row shows the name, the command, the state, the number of restarts, the **Enabled** switch and the last error, if there was one. The state is read from the system every 10 seconds while the page is open:

- **running**: the process is up.
- **restarting**: it exited and is waiting to be started again.
- **failed**: it failed and is not being started again. A worker that keeps exiting is stopped after 10 starts within 5 minutes and stays failed until you restart it or change it.
- **stopped**: it is not running.
- **disabled**: the worker is turned off.

A worker can't see the PHP socket directory (`/run/php`) or the system D-Bus socket. After the update that added this, each worker restarts once.

## Editing, restarting and deleting

- **Edit** opens the same form, filled in with the worker's values. The environment is sent only when you change it. Clearing a memory or CPU limit that was set removes that limit.
- **Restart** restarts the process now. A worker that is turned off cannot be restarted.
- **Delete** stops the worker and removes it.

## Logs

**Logs** shows the last 200 lines the worker wrote, as plain text, with the time they were fetched. **Refresh** reads them again.

## Suspension and containment

While the account is suspended, or contained with the cron effect, its workers do not run. Suspending an account stops all its background workers at once; a worker that doesn't exit within 10 seconds is stopped forcibly. Creating, enabling or restarting a worker is refused with a message saying why. When the suspension or containment is lifted, the workers that are enabled start again.
