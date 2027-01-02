# Mail

Jabali's mail stack is [**Stalwart**](https://stalw.art) (SMTP submission + MTA + JMAP + IMAP, single process) + **Bulwark**, a Next.js JMAP webmail served per-tenant on `mail.<domain>`.

Mail is an optional module (Server Settings → Modules). It needs the DNS module installed and running first, so the Mail switch stays off until DNS shows **active** ([DNS](./dns.md)).

## Per-mailbox

- Authentication: per-mailbox password, bcrypt-hashed in the panel's database. Stalwart reads it through a read-only SQL directory, so the password is changed in the panel: **Change password** on the mailbox (Mail → a domain → Mailboxes), by the account owner or an admin, or by the mailbox's user on the [mailbox password page](#mailbox-password-page). Webmail's password change is refused.
- Quota: per-mailbox MiB, enforced by Stalwart.
- Webmail: **Bulwark** at `https://mail.<domain>/`. Its sign-in page asks for the address and password only: it always signs in to this server, so it has no JMAP server field. One-click SSO from a mailbox (Mail Domains → a domain → Accounts) uses the self-deleting `jabali-sso-*.php` file (not the earlier magic-link/mu-plugin approach, which failed).
- Webmail on a server without a public IPv4 address (behind NAT, or on a private network): opening webmail from the panel and signing in at `https://mail.<domain>/` both work. After adding a domain or updating the server, this can take up to an hour. It stays off while Bulwark's own admin pages have saved branding or a server list, or its no-third-party mode is on.
- IMAP / SMTP submission: `imap.<panel-hostname>:993` (TLS), `smtp.<panel-hostname>:465` (TLS) or `:587` (STARTTLS).
- Autoconfig / autodiscover: Apple `mobileconfig`, Thunderbird `autoconfig.xml`, Outlook `autodiscover.xml` (see [platform/mail-autoconfig.md](./platform/mail-autoconfig.md)).
- Calendars + contacts: the mail vhost serves CalDAV / CardDAV and `/.well-known/caldav|carddav`, and the `_caldavs._tcp` / `_carddavs._tcp` SRV records point clients at it, so mail apps find a mailbox's calendars and contacts on their own. The panel no longer shows per-mailbox DAV URLs; an external-DNS domain gets the two SRV records in its mail DNS record list.

## Stalwart's default certificate

Mail clients that connect without SNI receive Stalwart's default certificate. An administrator can set it with `stalwart-cli update x:SystemSettings --json '{"defaultHostname":"<mail-hostname>","defaultDomainId":"<domain-id>","defaultCertificateId":"<certificate-id>"}'`. When a certificate is renewed, Jabali moves this setting to the replacement before removing the old certificate.

## Mailbox password page

A mailbox's user can change its password without a panel login at `https://mail.<domain>/mailbox-password`, on every domain with webmail on (a custom mail hostname serves it too). The same page answers at `https://<panel-hostname>/mailbox-password`, which also suits a domain with webmail off. They enter the address, the current password and the new one twice. The new password follows the panel's rule: at least 8 characters, at most 72 bytes.

- The current password is checked against the hash the panel keeps, never by signing in to Stalwart, so an app password or a password changed a moment ago doesn't pass.
- It refuses, with one message for every case, an unknown address, a wrong current password, a disabled mailbox, a mailbox whose domain isn't verified or whose owner is suspended, and a mailbox moved from another panel that still has that panel's password hash (not bcrypt). The owner or an admin changes those in the panel; after that the page works for them.
- Each address gets as many tries as it gets panel sign-ins (an office behind one address can change all its passwords at once), and each mailbox about ten a minute from all addresses together. An address that keeps going past its limit is banned by the CrowdSec scenario `jabali/mailbox-password-bf`; a mailbox past its limit only waits, so its owner isn't banned while someone else guesses.
- After a change the mailbox's app passwords are removed and Stalwart's login cache is flushed, as after a change in the panel. Mail apps and webmail need the new password.
- There is no "forgot password" here: a user who has lost the password asks the domain's owner, who sets a new one in the panel.
- The page is not linked from webmail yet; give users the address.

## App passwords

Webmail's **Settings → Security** lets a mailbox create app passwords for its mail apps. Stalwart checks an app password itself, apart from the mailbox password the panel keeps, so the panel removes app passwords when they must stop working:

- **Password changed in the panel or on the mailbox password page**: the app passwords made before the change, or in the minute after it, are removed. Until the panel's flush of Stalwart's login cache reaches it, webmail and JMAP still take the old password for a few seconds, so an app password made in that minute may have been made with the old one. Webmail opened from the panel in that minute is signed out about a minute later; open it again.
- **Mailbox disabled, or its owner suspended**: all of the mailbox's app passwords are removed. Enabling the mailbox or unsuspending the owner does not bring them back; the user creates new ones.
- The reconciler's `mail.credentials` pass checks every mailbox when the panel starts, when a mailbox's password or sign-in state changes, a minute after a password change, and every 10 minutes, and removes what the rules above would. It also covers changes made outside these actions, such as a domain that is no longer verified. The first start after the update that added it removes every app password made before the update.

Opening webmail from the panel signs in with a short-lived app password of the same kind, so the same rules apply to it.

Stalwart API keys and passkeys are not available to mailboxes: `install_stalwart_apply` disables them on the built-in **User** role (next to the lockdown below), and the reconciler removes any API keys that exist. Stalwart checks both itself, so either would keep working after the panel changes the password, disables the mailbox or suspends its owner, and a passkey signs in without the password or the second factor. The same role disables booking pages, meeting polls and video meetings introduced in Stalwart 1.3, along with calendar links introduced in 1.4. Mailboxes cannot publish a read-only calendar feed at a secret URL.

## Mail Domains

Mail is organised **per domain**, not as one flat page. `/jabali-panel/mail-domains`
lists your **Mail Domains**: the domains with mail on, sortable, with an SSL
column, a live queue count, Disable and Delete in each row's menu, and a
**Create Mail Domain** button. Click a domain to drill into its accounts and
settings. Old `/jabali-panel/mail` links land here.

Per-domain tabs:

- **Mailboxes** — create, change password, set quota, delete.
- **Forwarders** — forward `alice@example.com` to one or more external addresses.
- **Autoresponders** — vacation responder per mailbox, with start/end window and subject template.
- **Catch-all** — send unmatched recipients to a chosen mailbox or `:drop` / `:reject`.
- **Disclaimer** — append HTML / plaintext disclaimer server-side to outbound mail per domain.
- **Shared Folders** — create IMAP shared folders for the team; manage ACLs.
- **Webmail branding** (in **Settings**) — the name, company name, logos,
  favicon and login-page links webmail shows on `mail.<domain>`; empty fields
  keep the server-wide branding. The owner sets it when their package has
  `webmail_branding_enabled` ([Hosting packages](admin/hosting-packages.md)),
  an admin for any domain. See [Webmail branding](user/email.md#webmail-branding).
- **CalDAV / CardDAV override** — repoint a domain's calendar + contacts SRV
  records at an external server instead of the built-in Stalwart DAV.
- **Logs** and **Statistics** — scoped to the selected domain (sortable Mail Logs
  columns); the old flat Mail page is retired.

### DKIM signing

Every mail domain signs its outgoing mail twice: with an Ed25519 key, published
at `jabali._domainkey.<domain>`, and with a 2048-bit RSA key, published at
`jabalirsa._domainkey.<domain>`. Gmail, Outlook and most checking tools don't
verify Ed25519 signatures, so for them the RSA signature is the one that passes
and aligns with the From domain for DMARC.

On a zone this server hosts, both records are published automatically. A
domain set up before the RSA key existed gets its key and record on the first
reconcile after the update.

If the domain's DNS is hosted elsewhere, add the `jabalirsa._domainkey` TXT
record there as well (Mail DNS records lists it). The key is about 400
characters, longer than one TXT string holds: most providers' forms take the
value as it is and split it themselves, and **Copy all** writes it already
split for a zone-file import. Until the record is published, receivers find no
key for the RSA signature.

**Rotate DKIM** on the domain's mail page (or `jabali domain email-dkim-rotate
<domain>`) replaces both keys. The mail server signs with the new keys from the
next message, and both TXT records are republished with them; a domain whose
DNS is hosted elsewhere needs both records updated there. The selectors stay
the same, so receivers that cached the old records fail the new signatures
until those expire, and a message signed before the rotation and still waiting
for a retry fails at its receiver. The previous private keys stay in
`/etc/jabali-panel/dkim` as `<domain>.key.old` and `<domain>.rsa.key.old`: a
record, not a rollback. If the RSA key can't be rotated, the Ed25519 one still
is, and the rotation says so.

Before this release, Rotate DKIM changed the key file and the published record
but not the key the mail server signs with, so the domain's mail failed DKIM
after a rotation. The first reconcile after the update finds such a domain (the
mail server's key differs from the key file, and the key file's key is the one
published) and gives the mail server the published key.

A renamed domain keeps its keys: the files follow it to the new name. Deleting a
domain deletes its key files once its signatures are gone, so a domain added
later under the same name gets new keys. Turning mail off, or a mail-only
delete, keeps them, and turning mail back on signs with them again.

### Mail-only delete

A domain can have **just its mail torn down while the web domain stays** —
deletes mailboxes, forwarders, DKIM, and the Stalwart domain entry
without removing the vhost or DNS zone.

### Mail off, or mail hosted elsewhere

When a domain's email is off, or its mail provider is anything but Jabali
(Google Workspace, Microsoft 365, No mail, or a custom DNS template), this
server stops acting as the domain's mail server:

- Mail sent from this server to the domain (a contact form, a WordPress
  notification, another account on the server) goes to the domain's MX, like
  mail to any other domain. It is no longer delivered here, or refused with
  "Mailbox does not exist".
- Mail for the domain that arrives without signing in is refused with
  `550 5.7.1`: the domain's mail is received by its own MX, not here.
- Mailboxes left on the domain are kept. They still sign in, keep the mail
  they have and can send, but new mail for them goes to the domain's MX, so
  move their mail before switching provider. While mailboxes are left, the
  panel asks first, and says how many, before it turns email off (the
  domain's Email switch, or Disable on Mail Domains) or saves another mail
  provider.
- The website's own mail (PHP `mail()`) keeps working: it signs in as the
  domain's send-only `noreply@`.

The panel applies a change within a minute. The mail server's routing for
these domains is set up by the installer, so an existing server gets it at
its next `jabali update`. If the mail server's outbound route, queue schedule
or recipient-stage script was changed by hand, the update leaves them as they
are and prints a warning, and such domains stay local.

## Mail groups

A mail group is an address on a domain whose members are mailboxes on the same domain. There are two types, fixed at creation, each on its own tab of the mail domain: **Distribution lists** (next to Forwarders) and **Groups** (shared workspaces). A group cannot take a mailbox's address, and a mailbox cannot take a group's (see [One owner per address](./user/mailboxes.md#one-owner-per-address)).

- **Distribution list** — every member receives their own copy of each message in their own inbox. A list of member mailboxes only is projected as a Stalwart mailing list whose recipients are the members that can receive mail (disabled and send-only mailboxes are left out), with no limit on how many. A list with outside addresses, or with **Internal delivery only**, is delivered by a Sieve script that redirects to each recipient instead (see below). A list with no recipients has nothing at its address, so senders get a `550` instead of mail that is accepted and dropped.
- **Shared workspace** — one shared inbox that members open in webmail (no copies are delivered), plus a shared calendar, contacts and files, and send-as the group address. It has mailbox members only.

### Outside addresses on a distribution list

A distribution list can also deliver to addresses on other mail servers, a Gmail address for example. Add them under **Manage members → Outside addresses** (or `PUT /api/v1/mailgroups/{id}/external-members` with `{"addresses": [...]}`). An address on the list's own domain is refused: add that mailbox as a member instead. A `+tag` is kept, so `someone+lists@gmail.com` receives the list as written.

The administrator sets how many outside addresses one list may hold in **Server Settings → Email → Distribution lists** (default 20, at most 20, 0 allows none). Lowering the limit keeps the addresses lists already hold; a list over it can remove addresses but not add new ones.

A list with outside addresses is delivered by a Sieve script on the list's address that redirects to each recipient, member mailboxes included. Every copy leaves with the list's address as its envelope sender, so the receiving provider checks your server (SPF), not the original sender's. The message itself is not changed and still shows the original sender in From, so a provider can still file mail from someone outside your domain as spam when that sender's domain asks for strict checks (DMARC). A failed delivery to an outside address is not reported back to the sender or the members, and a bounce that reaches the list's address is dropped rather than copied to everyone on the list.

Stalwart allows 20 redirects per message, so a list with outside addresses holds at most **20 recipients, member mailboxes and outside addresses together**: a change that would take such a list past 20, including the first outside address on a list of 20 or more mailboxes, is refused with `422 too_many_members`. Removing the last outside address makes the list a mailing list again, with no limit.

**Internal delivery only** accepts mail from senders in the group's own domain and rejects everyone else; a list's outside addresses still receive what the list accepts. On a distribution list it uses the same Sieve redirect, with the same limit of **20 recipients, member mailboxes and outside addresses together**: going past that, or turning internal-only on for a larger list, is refused with `422 too_many_members`.

Distribution lists are re-applied to Stalwart by the reconciler whenever the list or a member changes (and every 15 minutes), so a failed save heals on its own. On servers set up by an earlier release, a distribution list was stored as a shared inbox that members could not see. The first reconcile after the update converts each one. Any mail already in that inbox is copied into every member's inbox first, and the old inbox is removed only after every copy succeeded.

## Scanner uploads to a shared Files folder

A network scanner or copier that sends scans by FTP or SFTP can drop them into a shared **Files** folder, where the mailboxes and groups granted on it see them in webmail under Files. On the mail domain's **Shared Resources** tab, make a Files resource, pick **Scanner** in its row actions, and turn it on with a login name, a password and a space limit (or `jabali shared-resource scanner enable --resource <id>`).

- **Its own login and folder.** The scanner gets an FTP/SFTP login, `<owner>_<login>`, homed at `~/domains/<domain>/scans/<resource>`. That is in the domain's directory but outside `public_html`, so scans are never on the website. The scanner uploads into the folder the login starts in: `/data` for an isolated login (see below), `/` otherwise; the drawer and `jabali shared-resource scanner status` show which. The login counts as one of the package's FTP/SFTP accounts, so the package must include them.
- **How it connects.** Where the server has disk quota, the login is isolated (its own system user, kept to its folder, with the space limit as its quota, taken out of the account's own disk quota) and connects by SFTP, or by FTPS when the administrator has turned the FTP server on. Without disk quota a login shares the account's system user, and an SFTP session would reach the whole home folder, so the scanner login is FTPS only; turning a scanner on then needs the FTP server on, or it is refused with `409 scanner_unconfined`.
- **Moving.** Every 30 seconds the panel moves finished files from the drop folder into the shared folder, oldest first and up to 20 per pass. A file is finished when it has not changed for a minute and the FTP server no longer holds it open. Dot files and partial names (`.part`, `.tmp`, `.filepart`, `.crdownload` and the like) wait. A file leaves the drop folder only after it is in the shared folder, so a failed pass is retried without losing or doubling a scan. A name already in the folder gets a number: `scan (1).pdf`.
- **Space.** The space limit caps what the shared folder holds. When it is full, new scans wait in the drop folder and the drawer says why; members make room by deleting scans. A file larger than webmail accepts also waits, with the reason shown. Scans in the shared folder are stored by the mail server and do not count against the account's disk quota.
- **Who sees the scans.** Grant mailboxes or groups on the resource. **Read + delete** (Files resources only) lets members open and delete scans but not add, rename or change files. **Read**, **Read/Write** and **Admin** work as on every shared resource.
- **Turning off** removes the login. Scans already moved stay in the shared folder, and files still in the drop folder stay there. Deleting the resource, or deleting the scanner's login on the FTP accounts page, turns the scanner off on the next pass.
- **Renaming the domain** is refused while the scanner's login lives in the domain's directory, as for any FTP login there: turn the scanner off first.

## Per-domain deliverability (admin)

`/jabali-admin/mail/deliverability` — for every domain, shows:

- DKIM key presence + DNS publication state
- SPF record presence + soft/hard fail
- DMARC record + policy
- MTA-STS policy + MX host alignment (per-domain MTA-STS)

Turning a domain's SSL off needs MTA-STS off first, because the MTA-STS site is served with the domain's certificate; the panel refuses the switch while MTA-STS is on.

Buttons:
- **Rotate DKIM** — replace the domain's Ed25519 and RSA DKIM keys and republish both records (see [DKIM signing](#dkim-signing)).

## Website mail: local mail server or a smarthost

Sites send email with PHP `mail()`, which contact forms and WordPress use. PHP
runs the `jabali-sendmail` shim as the site's user. **Server Settings → Email →
Website mail** picks where the shim's mail goes:

- **The local mail server** (the default). The shim logs in to the mail
  module's Stalwart as `noreply@<domain>`, a send-only identity the panel
  creates for each domain. This needs the mail module; the card warns when it
  is off.
- **A smarthost**: your own mail relay (an SMTP server, or a service such as
  Amazon SES, Mailgun or your mail provider). Use it when the server doesn't
  run the mail module, or when outgoing mail must leave through your own mail
  system. Ports 25, 465, 587 and 2525. Encryption is STARTTLS (required, never
  opportunistic), TLS from the start, or none; a login is never sent without
  encryption, and the certificate is always checked. Saving tests the
  smarthost first and saves nothing if the test fails; **Test** checks the
  form without saving. The password is stored encrypted and never shown again;
  it is only used with the host and username it was saved for.

How the smarthost mode works:

- The shim can't hold the smarthost login: anything it can read, the site's
  PHP can read too. It hands the message to the **website mail relay**
  (`jabali-mailrelay.service`, the agent binary run as `jabali-agent
  mailrelay`) over `/run/jabali-mailrelay/relay.sock`. The relay runs as its
  own `jabali-mailrelay` system user, never root, and only it can read the
  login (`/etc/jabali-panel/mailrelay/relay.json`, 0640
  root:jabali-mailrelay). The agent starts the relay when the smarthost is
  selected and stops it, deleting the login, when it isn't.
- The relay learns which account sent a message from the socket (the caller's
  UID), never from the message. The envelope sender is `noreply@` one of that
  account's domains: the From domain when the account owns it, otherwise its
  oldest domain.
- The From header is restricted too, because the smarthost can't tell which
  site sent a message. A message keeps its From only when that is one address
  in a domain the account owns. Otherwise From becomes the `noreply@` address
  (the display name is kept) and the original address moves to Reply-To, so a
  contact form that puts the visitor in From still gets replies to the
  visitor. Like sendmail, the relay adds a `Date` and a `Message-ID` when the
  message has none (PHP's `mail()` writes neither, and some providers refuse
  mail without a Message-ID).
- Who can send through the smarthost: accounts need a Linux user and a hosting
  package with **Websites can send email** turned on. Admins, suspended accounts
  and accounts contained with the `egress` or `mail` effect can't send.
  Only enabled, ownership-verified domains qualify.
  The card shows how many accounts can send,
  and after a save lists the ones the server left out with the reason.
- An account can have two messages in flight at once, and a message must
  arrive within 30 seconds, so one site can't hold the relay for the others.
  There is no local queue: if the smarthost is down or answers 4xx, `mail()`
  returns false and the failure is logged. One line per message goes to the
  journal (`journalctl -u jabali-mailrelay`), without the message content.
- SPF and DKIM for the sites' domains are the smarthost's job: add the
  smarthost to each domain's SPF record as your provider documents.

The **Websites can send email** package switch applies to the local mail
server too: a site whose package has it off gets no `noreply@` relay identity.

## Spam filter

Stalwart gives every incoming message a spam score. **Server Settings → Email
→ Spam filter** sets what happens at each score:

| Threshold | Default | At or above it, the message |
|---|---|---|
| Move to Junk | 5 | goes to the mailbox's Junk folder |
| Reject | 15 | is refused at SMTP time; the sending server gets an error, so the sender knows |
| Discard | 20 | is dropped without telling anyone |

- Each threshold is at most 100. Reject and discard can be turned off (stored
  as 0); when on, each must be above the Junk threshold.
- Stalwart checks reject before discard. With rejecting on, a discard
  threshold at or above the reject threshold never applies (the defaults are
  like this: mail scoring 20 is rejected, not discarded).
- A higher Junk threshold files fewer real messages as Junk and lets more spam
  reach the Inbox.
- The thresholds are server-wide. The panel stores them and the reconciler
  applies them to Stalwart within a minute, followed by a settings reload
  (Stalwart keeps the old thresholds until it reloads). An install or
  `jabali update` no longer sets them, so an admin's values stay. A threshold
  changed directly on Stalwart is put back within ten minutes.
- A message's `X-Spam-Status` and `X-Spam-Result` headers show its score and
  the rules behind it.

Mail from a sender in the mailbox's contacts (any of its address books in
webmail) is not treated as spam (`X-Spam-Status: No, reason=card-exists`),
as long as the sender's domain passes SPF or DMARC; a forged sender with the
same address still goes through the filter. A mailbox's own filter rules
(Sieve) can't move a message out of Junk.

### Trusted senders (per mailbox)

Each mailbox has a list of senders it trusts: **Edit mailbox → Trusted
senders**, or `GET` / `POST` / `DELETE /api/v1/mailboxes/{id}/trusted-senders`.
The rows live in `mailbox_trusted_senders` (migration 000320). The agent verb
`mailbox.trusted_senders.apply` writes them as contact cards in a **Trusted
senders** address book of the mailbox's Stalwart account, and the spam filter
trusts them like any contact (above).

- **Matching.** Stalwart matches a sender to a card exactly, ignoring case
  (tested on Stalwart 0.16.24). So addresses are stored lowercased, with the
  domain in punycode, and keep a +tag: `news+weekly@x.com` and `news@x.com`
  are different senders.
- **Limit.** A mailbox can trust up to 500 senders.
- **Which cards the panel manages.** Only the cards it wrote, marked by uid
  `urn:jabali:trusted:<address>`. A card of the panel's that the user moved
  to another address book is moved back. The user's own contacts are left
  alone, even at a trusted address.
- **Adding.** The panel sends the mailbox's list to Stalwart at once. If
  that fails, the row is kept and the answer carries a `warning`.
- **Removing.** The panel sends the list to Stalwart first, and deletes the
  row only after Stalwart has taken it. If Stalwart can't, the answer is
  `502 mail_server_unavailable` and the sender stays on the list. So the
  list never shows a sender as removed while Stalwart still trusts it.
- **Reconciler.** The `mailbox.trusted_senders` pass retries failed pushes
  and re-applies each mailbox's list every hour. It runs only for domains
  whose mail Jabali hosts.
- **New mailboxes.** A mailbox that has never signed in gets its Stalwart
  account created, so the first message from a trusted sender is already
  trusted.
- **Backups.** A backup carries each mailbox's list (`trusted_senders`). A
  restore adds it back, checking each address the way the API does.

## Outbound throttles

`/jabali-admin/mail/throttles` — per-sender + per-domain rate limit (msgs / minute, msgs / hour, recipients / message). Bulwark enforces; CrowdSec sees throttle hits and can escalate.

## Stalwart reports

Stalwart ingests inbound TLS-RPT, MTA-STS-RPT, and DMARC aggregate reports into the panel DB. Visible per-domain under Deliverability.

## Expression filters

Admin-defined Stalwart expressions for routing / drop / quarantine. UI under Server Settings → Mail.

## Mail storage on another disk

Stalwart keeps all mail, message bodies included, in `/var/lib/stalwart`. To put it on another disk, mount the disk there, or bind-mount a directory of it there. Don't point Stalwart at a new path: its systemd sandbox lets it write only to `/var/lib/stalwart`, `/etc/stalwart` and `/etc/jabali-panel`, and its AppArmor profile allows only the same. With the disk mounted at `/var/lib/stalwart`, neither needs a change, and the system backup, which copies `/var/lib/stalwart`, still includes the mail.

1. Stop Stalwart: `systemctl stop jabali-stalwart`.
2. Copy the directory onto the new disk, keeping owners and permissions:
   ```bash
   rsync -aHAX /var/lib/stalwart/ /mnt/maildisk/stalwart/
   ```
3. Move the old directory aside, create an empty one, and bind-mount the copy over it:
   ```bash
   mv /var/lib/stalwart /var/lib/stalwart.old
   mkdir /var/lib/stalwart
   echo '/mnt/maildisk/stalwart /var/lib/stalwart none bind 0 0' >> /etc/fstab
   systemctl daemon-reload
   mount /var/lib/stalwart
   ```
4. Make Stalwart wait for the mount, so it never starts on the empty directory, and start it:
   ```bash
   mkdir -p /etc/systemd/system/jabali-stalwart.service.d
   printf '[Unit]\nRequiresMountsFor=/var/lib/stalwart\n' > /etc/systemd/system/jabali-stalwart.service.d/30-mail-disk.conf
   systemctl daemon-reload
   systemctl start jabali-stalwart
   ```
5. Once mail works, delete `/var/lib/stalwart.old`.

`jabali update` keeps the fstab line and the drop-in. Account backups export each mailbox through Stalwart, so they include its mail wherever it is stored.

If Stalwart's blob store already points at a path outside `/var/lib/stalwart`, that path needs three things: a `ReadWritePaths=` and a `RequiresMountsFor=` line in a drop-in like the one above, and a rule in `/etc/apparmor.d/local/usr.local.bin.stalwart-mail` (see [AppArmor → Custom rules](./admin/apparmor.md#custom-rules)). The system backup doesn't include that path.

A server set up either way isn't moved to Stalwart 1.0 by `jabali update`: see [Moving to Stalwart 1.0](#moving-to-stalwart-10).

## Exchange (Outlook, ActiveSync)

Server Settings → Email → **Exchange** lets Outlook and phones use mail, calendars and contacts over Stalwart's Exchange protocols. It is off by default and is one switch for the whole server: on, every `mail.<domain>` serves them; there is no per-domain or per-mailbox choice. From the command line: `jabali settings set mail_exchange=on` (or `off`).

What works:
- **Classic Outlook for Windows**, through MAPI over HTTP.
- **Outlook for Mac and Apple Mail** (macOS and iOS), through EWS.
- **Phones' built-in mail apps**, through Exchange ActiveSync.
- **Autodiscover**: given the email address and password, these apps find `mail.<domain>` by themselves. Without the switch, autodiscover still hands out the IMAP and SMTP settings, as before.

What doesn't:
- **The new Outlook for Windows** doesn't connect as Exchange; use classic Outlook, or add the mailbox to the new Outlook as IMAP.
- **NTLM and Kerberos (Windows) sign-in**: only the user name and password, over HTTPS.
- **Public folders.**
- **Remote device wipe** of a phone.

Signing in:
- The user name is the full email address and the password is the mailbox password.
- A mailbox that signs in with two-factor authentication needs an **app password** (see [App passwords](#app-passwords)): these apps can't ask for the second factor.
- Outlook sometimes sends the user name as `DOMAIN\user@example.com`. While the switch is on, Stalwart drops a `DOMAIN\` prefix from a user name and reads one that isn't valid UTF-8 as Windows-1252. This applies to every password sign-in over HTTP, including webmail, CalDAV and CardDAV, not only to Exchange.

Turning the switch on or off takes effect on every `mail.<domain>` within about a minute. Off, the Exchange addresses answer as they did before, and apps set up for Exchange stop syncing until they are set up again as IMAP.

## Stalwart web admin

Server Settings can publish Stalwart's own admin interface at `https://<panel-hostname>:8449/`, behind TLS, the optional source IP allowlist, and Stalwart's admin login (user `admin`; the card reveals or rotates the password).

Stalwart signs in to its admin interface with OAuth, and it recognises that interface by itself only on its own hostnames, which never carry a port. So when the door opens, the panel registers its address on port 8449 with Stalwart as an OAuth client named **Jabali WebAdmin**. It removes the client when the door closes and replaces it when the panel hostname changes. A server that opened the door before this was added gets the client after its next update. Without it, the sign-in stops at "Client metadata documents are disabled".

Signing in shows Stalwart's consent screen for Jabali WebAdmin: allow it. Only the admin interface (`/admin`) is set up on this port, not Stalwart's account portal (`/account`).

## Stalwart's memory

Jabali caps Stalwart's memory with a systemd drop-in, `/etc/systemd/system/jabali-stalwart.service.d/20-jabali-memory.conf`: `MemoryHigh` is a quarter of the server's RAM (512 MiB to 4 GiB) and `MemoryMax` two fifths (768 MiB to 6 GiB). Stalwart's caches are sized to fit: its message caches share 35% of `MemoryHigh`, never more than Stalwart's defaults, and its RocksDB block cache (`cacheSize` in `/etc/stalwart/config.json`) and `maxBufferedMemory` get an eighth and a quarter of the lowest memory limit on Stalwart's service, the proportions Stalwart uses itself. `jabali update` sets these again every time, so a value changed by hand in Stalwart is replaced at the next update. On a server whose Stalwart has no default domain yet, `maxBufferedMemory` is left to Stalwart, which sizes it from the same limit.

## Moving to Stalwart 1.0

Stalwart 1.0 can't open a 0.16 mail store. So `jabali update` moves a server from 0.16 to 1.0 by copying the data with Stalwart's migration tool:

1. A server on a 0.16 release older than 0.16.27 first gets 0.16.27, the release the tool copies from.
2. The tool copies the mail into a new store beside `/var/lib/stalwart` while 0.16 keeps serving. This needs free space for about one and a half times the store, plus 1 GB.
3. Stalwart stops for the final copy, about half a minute on a small server, and starts again on 1.0. If 1.0 doesn't come up, the update switches back to 0.16.
4. The 0.16 store stays at `/var/lib/stalwart-0.16`, and its binary at `/opt/stalwart-0.16`, so the server can be switched back. Remove them once mail works on 1.0.

After the move:
- Mail apps that signed in with OAuth sign in again once. Apps that use a password aren't affected.
- Calendar and contact apps fetch their data again once.
- Search in mail is incomplete until Stalwart has rebuilt its index.
- A mailbox that turned on encryption at rest itself has to turn it on again.

The update moves only Jabali's own layout. The server stays on 0.16, keeps working, and the update says why in these cases:
- `/var/lib/stalwart` is a mount point or a symlink (see [Mail storage on another disk](#mail-storage-on-another-disk));
- the blob store points outside `/var/lib/stalwart`.

Moving such a server needs the migration tool run by hand.

## Stalwart updates

Each Jabali release installs one fixed Stalwart version (`STALWART_VERSION` in `install.sh`, with its checksum in `install/stalwart.sha256`). A daily job, `.github/workflows/stalwart-watch.yml`, checks Stalwart's releases. For a newer release in the same major version, it checks the Sigstore signature of the build against Stalwart's own release workflow, and only then opens a pull request with the new version and checksum. If the signature doesn't match, the job fails and opens nothing. A new major version is only reported in the job summary, because it needs a manual migration. The pull request is still reviewed and tested before it ships, and a security release goes out as a hotfix.

## Architecture choices

- **DB-as-truth, reconciler-converged.** Mailboxes / forwarders / autoresponders are panel-DB rows; Stalwart's JMAP API is called by the agent on every change.
- **Self-deleting SSO file** for webmail one-click. Not a magic-link plugin, not a session cookie hand-off — the panel writes `/jabali-sso-<43-char-nonce>.php` into the mail vhost, redirects the user to it; the file `flock`s + `unlink`s itself on first hit or after 60 s.
- **Loopback and sockets only.** Stalwart admin HTTP pinned to `127.0.0.1:8080`; MariaDB on `127.0.0.1:3306` only; nothing exposes mailbox auth over TCP outside the SMTP/IMAP ports themselves.
- **Cross-domain directory isolation.** Stalwart keeps all accounts in one flat directory — its per-tenant isolation is an Enterprise-only feature, and Jabali runs the OSS edition. Left at Stalwart's defaults, any authenticated mailbox can enumerate every account on the server across all domains via JMAP `Principal/query` or the WebDAV principal-search family (surfaced by the webmail's calendar/file share picker and recipient autocomplete). `install_stalwart_apply` converges the built-in **User** role to disable those enumeration permissions (`jmapPrincipalQuery`, `jmapPrincipalQueryChanges`, `jmapPrincipalChanges`, `davPrincipalList/Match/Search/SearchPropSet`, `jmapPrincipalGetAvailability`) via `disabledPermissions`, which takes precedence and fails closed. The same patch disables API keys (`sysApiKey*`, see [App passwords](#app-passwords)). `jmapPrincipalGetAvailability` is disabled because principal ids can be guessed, so mailbox users cannot read other accounts' free/busy. `jmapPrincipalGet` stays enabled on Stalwart 1.x, where it returns only the user's own and shared principals; it is disabled on 0.16, where it exposes every account. **Trade-off:** in-webmail sharing-by-search no longer works (the picker resolves targets through the same query); a user shares by knowing the exact address. True per-domain scoping would require Stalwart Enterprise + per-domain tenants. Same-domain recipient suggestions come back through the domain directory (next bullet).
- **The client's real address.** Requests nginx passes to Stalwart (JMAP, CalDAV / CardDAV, the Stalwart web admin) reach it with the client's own address, not 127.0.0.1. nginx overwrites `X-Forwarded-For` with the address it sees, so a client can't choose it, and Stalwart reads it (`clientIpSource = xForwardedFor`, one hop). Stalwart's per-address rate limits then apply, and CrowdSec bans an address that keeps failing to sign in there, as it does for IMAP and SMTP. The panel switches Stalwart over only once every enabled nginx file that proxies to it overwrites the header, and back if one stops doing so. The webmail app checks a sign-in password from the server itself, so those checks still carry the server's own address.
- **Domain directory.** Each mail domain with mailboxes gets a read-only address book, `<domain> directory`. It lists the domain's enabled mailboxes (display name and address) and is shared read-only with them. Webmail suggests recipients from it; Bulwark reads contacts at sign-in, so a new mailbox appears in an open session after the next sign-in. CardDAV clients do not discover it (a mailbox's `addressbook-home-set` lists only its own home) but can add `/dav/card/jabali-directory%40<domain>/default/` by URL. System relays, the panel's notification sender (`jabali-notify@<panel hostname>`), send-only and disabled mailboxes are left out. The book belongs to a Stalwart Group principal at `jabali-directory@<domain>`. That local part is reserved at every create door and at backup restore, and the address receives no mail. The reconciler converges the directory through the agent verb `mail.directory.apply` (20 domains per tick, hourly audit). The directory is skipped for a domain where a mailbox, group or shared resource already holds its address. The domain purge removes the Group with the other accounts.

## CLI

```bash
jabali mailbox list --domain example.com
jabali mailbox create --domain example.com --local user --quota-mb 1024
jabali mailbox set-quota user@example.com 2048
jabali mailbox passwd user@example.com
jabali mailbox delete user@example.com
```
