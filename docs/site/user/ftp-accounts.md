# FTP / SFTP Accounts

`/jabali-panel/ftp-accounts`. Create extra logins for the files in your account, for example one for a developer or a deploy script, each with its own username and password and its own folder. They are the subaccounts described in [FTP / SFTP subaccounts](../sftp.md#ftp--sftp-subaccounts).

The page appears only if your hosting package includes FTP accounts. If it is missing from the menu, ask your administrator. Opening its address without it sends you back to the Dashboard.

## Connection details

The note at the top of the page gives the host to use:

- **SFTP** on port 22, available to every account that has SFTP on.
- **FTPS** (explicit TLS, passive mode) on port 21, for accounts that have FTPS on. This line shows only when FTP is enabled on the server. Otherwise the page says "FTP is not enabled on this server — accounts connect over SFTP only."

Your account's own login does not work over FTPS: FTPS serves only the accounts listed on this page. The main login connects over SFTP (port 22) with an SSH key by default, and password sign-in is off unless an administrator allows it for your account (see [SSH keys](ssh-keys.md)).

Files an account uploads belong to your main account and count against your quota.

## The list

The table shows each account's username (with an **Isolated** or **Shared access** tag), its directory, switches for **SFTP**, **FTPS** and **WebDAV**, and its status (**Active** or **Disabled**). Use the search box to filter by username or directory.

For an account with WebDAV on, the link icon next to the switch shows the WebDAV address and the username to sign in with.

The row actions are:

- **Password**: set a new password for the account.
- **Disable** or **Enable**: turn the login off or on without deleting it.
- **Delete**: removes the login. The files stay in place.

## Adding an account

Click **Add account**.

- **Account name**: lowercase letters, digits and underscores, up to 20 characters, starting with a letter or digit. The full username is your username, an underscore and this name.
- **Directory**: the folder the account lands in after login, inside your home directory. Leave it empty for the home directory itself. It can't contain `..`, quotes, spaces, backslashes or colons.
- **Password**: 12 to 128 characters. The field has a password generator.
- **Isolated account**: gives the account its own identity, confined to its folder, so it can't reach the rest of your files. This is on by default where the server supports it. It needs filesystem disk quota; where that isn't enabled, the switch is off and disabled, and new accounts are created shared. A shared account's SFTP session starts in its folder but can move up to your whole home directory, and the form warns you of this.
- **Disk quota**: for an isolated account, the most disk space it may use, in MB (at least 1). It counts against your plan's quota.
- **Allow FTPS**: lets the account connect over FTPS. The switch is off and disabled when FTP isn't enabled on the server.
- **Allow WebDAV**: lets the account connect over WebDAV (HTTPS), for example to mount it as a network drive.

A new account can log in right away.
