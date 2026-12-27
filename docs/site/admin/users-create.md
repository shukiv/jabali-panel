# Create User

Reached from **Users → Create User**. Single-form wizard that provisions every piece of per-user state.

## Fields

- **Email (optional)** — contact address; it may be shared across accounts and is not used to sign in. (There is no self-service password recovery — admins reset passwords.)
- **Username (required)** — the login identifier (you sign in with the username, not the email). Lowercase letters and digits, 3–32 characters, starting with a letter. Becomes the Linux account name, the PHP pool name, and the SFTP login. Some names cannot be used for hosting accounts: server accounts and groups (`root`, `www-data`, `mysql`, `docker`, `ftp`, `staff`, …), the name of a server PHP pool (`pma`), and any name starting with `jabali`. The name also must not match an existing server user or group. An admin needs a username too, because it is how they sign in, but gets no Linux account, PHP pool or SFTP login.
- **Password (required)** — at least 10 characters. It is stored securely; the form does not generate a password.
- **Name (optional)** — the user's first name/display name shown in the panel; can be a person's name or a company name.
- **Admin switch (optional)** — defaults off; turn it on for full operator access.
- **Hosting package (optional)** — selected from [Hosting Packages](./hosting-packages.md). Determines quotas and limits; select **No package** to leave it unset.

Add domains after the user exists, from Domains.

## What happens at submit

1. Validate the username (email is optional and not unique).
2. Create the Kratos identity with the supplied password.
3. Insert the `users` row with package and quota links.
4. Create the Linux account with `useradd -m -s /usr/sbin/nologin -G www-data,jabali-sftp`.
5. Schedule the reconciler to converge: PHP pool drop-in, quota, user slice with manager mask, and per-user nftables egress.

Most steps complete within five seconds; the PHP pool converges on the next reconciler tick (within 60 seconds).

## Failure modes

| Symptom | Cause | Resolution |
|---|---|---|
| "an account named `<name>` already exists on this server; choose another username" | A server account with that name exists that the panel didn't create. | Pick another username. |
| "the name is used by a server group" | A server group with that name exists. | Pick another username. |
| "username taken" | Another panel user already has that username. | Pick another username. |
| Quota cannot be set | Filesystem mounted without `usrquota` / `grpquota` options. | See [troubleshooting](../troubleshooting.md). |

## CLI

```bash
printf '%s\n' "$PASSWORD" | jabali user create alice \
  --email alice@example.com \
  --name-first Alice \
  --name-last Smith \
  --password-stdin
```

A password of at least 10 characters is required: `--password-stdin` reads it
from standard input, or pass `--password`. Add `--admin` for an administrator.
The CLI has no flag for the package; set it in the panel.
