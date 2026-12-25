# Jabali-to-Jabali migration

Moves one hosting account from another Jabali server to this one. Jabali pulls the account's backup repository from the source server, then restores it here and rebuilds the account's panel entries (domains, databases, mailboxes, cron jobs and the rest).

## What the import restores

The backup comes from another server, so Jabali treats it like a backup file you upload: it restores the account's data only into the new account, and never into anything that already exists on this server.

| Item | Rule |
|---|---|
| Databases | Each one must be new and named `<account>_<name>`, where `<account>` is the destination username. Jabali creates it fresh. A database that already exists here is refused, and so is any name that belongs to Jabali itself or to another account. |
| Docker apps | A new app is restored. An app whose name already exists on this server is refused, whoever owns it. |
| Mail | Only the mailboxes of domains that don't exist on this server yet are restored. Mail for a domain that already exists here is left out. |
| System user | The account gets the next free user ID on this server, not the one it had on the source. |

Each refusal shows as a warning in the migration report, with the name and the reason.

## The account and its sign-in

The account's panel entries are rebuilt the same way, from what the source says but never trusted blindly:

- The account always arrives as a plain customer. An administrator or reseller on the source becomes an ordinary account (an administrator account is refused), and it is not placed under a reseller.
- Its package is the one you pass with `--target-package-id`, otherwise the server's default package (Server Settings → General). The package named in the backup is not used. Without either, the import stops before creating the account.
- Domains, databases, mailboxes and the other entries are registered only for what was actually restored.
- Certificates are issued fresh on this server, not copied from the backup.
- Sign-in is kept when the old password hash is a normal one: bcrypt, at a cost this server accepts. The user signs in with the old password. With any other kind of hash, or when a sign-in with the same email already exists on this server (it is left untouched), the account arrives without a password. An identity without a password needs a reset link (`jabali user password <username> --link`); when the report says no identity was created, run `jabali admin rebuild-kratos`. The migration report's `login:` line says which.
- Two-factor sign-in is not carried over. If the source account used it, the report says so, and the user sets it up again after signing in.

## Using a different destination username

By default the destination username is the source username. With `--target-user` you can pick another. Databases on the source are named `<source user>_<name>`, so they no longer match the new `<destination user>_` prefix and the import refuses them with a warning. Jabali does not rename databases. To keep them, either migrate with the same username, or restore the dumps by hand into databases named `<destination user>_<name>`.

## Requirements

The import needs a server agent that knows this check. Without it the import stops before restoring anything, with the message that the server agent must be updated. Update the destination server and run the import again.
