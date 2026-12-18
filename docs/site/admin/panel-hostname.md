# Panel Hostname

The FQDN the panel serves itself on. Set under Server Settings → General → **Panel Hostname**. The hostname drives several derived states:

- The Let's Encrypt certificate the panel runs on (see [Panel Certificate](./panel-certificate.md)).
- Stalwart's `HELO`, the `Message-ID` host, and the default `From:` for system mail.
- Bulwark's autoconfig / autodiscover endpoints (`autoconfig.<panel-hostname>`, `autodiscover.<panel-hostname>`).
- The displayed nameserver records (`ns1.<panel-hostname>`, `ns2.<panel-hostname>`) recommended in the [DNS Zones](./dns-zones.md) page.

## Initial choice

The installer prompts for the hostname at install time. The default is the current `hostname` command output. Pick the public FQDN that DNS will actually resolve to the panel's IP — once chosen, changing it later triggers cert reissuance and downstream config rewrites.

## Changing the hostname

1. Server Settings → General → Panel Hostname → enter the new FQDN. `jabali settings set hostname=<fqdn>` and claiming a free hostname run the same steps.
2. The agent:
   - Updates `/etc/hostname` and runs `hostnamectl set-hostname`.
   - Updates `/etc/hosts` the way the installer does: removes every `127.0.1.1` line and maps the new name to the server's public IPv4, unless a line already maps that exact name (an address you set yourself, for example behind NAT, is kept). The old name's lines stay, because the mail hostname does not follow a panel rename.
   - Sets `hostname` under `[server]` in `/etc/jabali/config.toml`. That value is the install-time seed. `jabali update` (for the login, Kratos, config) and the CLI (for SSO links and the placeholder email of a user created without `--email`) use the hostname from Server Settings, and fall back to config.toml only when they can't read it.
   - Re-points the `:443` landing vhost to the new name.
   - Re-renders the panel nginx vhost with the new `server_name`.
   - Calls `ssl.panel.issue` to obtain a Let's Encrypt cert for the new hostname.
   - Leaves mail where it is: the mail hostname does not follow a panel rename (see [Mail Hostname](./mail-hostname.md#panel-rename)).
   - Re-renders Bulwark's autoconfig endpoints.
   - Reloads nginx, panel API, Bulwark.
3. The page saves at once and the host changes run in the background. The certificate for the new name is issued on the panel's next certificate pass.

## DNS prerequisites

The new hostname must resolve to one of the server's IPs before reissuance — Let's Encrypt's HTTP-01 challenge requires it. The page warns when the configured hostname does not resolve to a known panel IP, and refuses to start the change until the warning is acknowledged.

## Free jabalihosted.com hostname

The installer, and Server Settings → General on an installed server, can give the panel a free name such as `203-0-113-7.jabalihosted.com`, built from the server's public IPv4 address. The server must reach the hostname service over IPv4; the installer and the panel always connect that way, also on dual-stack servers.

- The certificate comes from the normal panel certificate pass (HTTP-01), like any other hostname.
- Preview URLs sit one label under the hostname (`<slug>.203-0-113-7.jabalihosted.com`). They share one wildcard certificate, `*.203-0-113-7.jabalihosted.com`, requested when the first domain turns Preview URL on. The hostname service places its DNS-01 challenge with the server's credential. Until it is issued, previews answer over HTTP only.
- The server sends its first heartbeat at the end of the install, or right after activation from Server Settings, then once a day.
- Until that first heartbeat, a new claim from the same server and email gets the same name back. Re-running a failed install does not use up a new name.
- In the installer, going Back after a claim offers to keep the claimed name. Picking your own domain instead removes the saved credential.
- **After an IP move** the name still points at the old address. Once the server checks in from the new address, the hostname service removes the old name 7 days later. The card in Server Settings → General says so, and offers a claim for the new address: the panel switches to the new name and releases the old one.
- If the old name can't be released at that point (the mail hostname or the preview URLs are still under it, or the release fails), the server keeps it as the *previous* name. The card shows it with a **Release** button once nothing uses it, or run `jabali free-hostname release --previous`. A new claim waits until it is released.
- If the service still sees the server's traffic come from the old address, the new claim would only be a second name for that address. The panel gives that name back at once and changes nothing; claim again once the move is complete.
- **Release.** To stop using the free name, move everything off it first: the panel hostname (General tab, or `jabali settings set hostname=<fqdn>`), and the mail hostname and preview URLs if they are under it. Then **Release** it on the card, or run `jabali free-hostname release`. The hostname service deletes its DNS records, and the server removes its credential and stops the daily heartbeat. Release is refused, naming what still uses the name, until nothing does.
- `jabali free-hostname status` shows the name, what uses it, whether the server's IP moved, and any previous name not released yet.

## RFC 6761 reserved TLD guard

Hostnames under reserved TLDs (`.local`, `.localhost`, `.test`, `.example`, `.invalid`, etc.) are accepted for development but skip Let's Encrypt issuance. The panel falls back to a self-signed certificate, and Stalwart is configured to refuse outbound mail under a reserved-TLD hostname (RFC 6761 compliance; prevents accidental leakage during testing). This guard was added after a Stalwart `Domain/set` crash-loop on `.local` test hostnames.

## Audit

Each change writes a structured audit row with the old and new hostnames.

## Extra hostnames (proxy or tunnel)

An extra hostname lets people reach the panel through a proxy or tunnel under another name. Set it with `jabali settings set panel_extra_hostnames=panel.example.org`. Separate multiple names with commas; at most five are allowed. Set the value to empty to turn the feature off.

The panel certificate covers only the main hostname. Serve an extra hostname through a proxy or tunnel that terminates TLS and passes the original `Host` header through to `https://127.0.0.1:8443`. Password and authenticator-code sign-in and the rest of the panel work on the extra hostname. Changes take effect within about five seconds and do not require a restart.

Passkeys work only on the main hostname. A user whose only second factor is a passkey must sign in on the main hostname. Password-reset and verification links in email continue to point at the main hostname. Login rate limits count per client address; if the proxy does not pass the visitor's address, all users of the extra hostname share one limit.
