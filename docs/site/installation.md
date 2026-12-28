# Installation

## Supported platforms

- **Debian 13 (Trixie)** is the only supported platform. A fresh install on anything else (Ubuntu, Debian 12, another distribution) stops before it changes anything.
- **Ubuntu 24.04** was supported until December 2026. A server already installed on it keeps receiving updates, but it is no longer tested. Move its accounts to a Debian 13 server.

## Requirements

| Resource | Minimum | Recommended |
|---|---|---|
| RAM | 2 GB | 4 GB+ |
| Disk | 20 GB | 40 GB+ SSD |
| CPU | 1 vCPU | 2 vCPU+ |
| Network | Public IPv4, ports 22/25/53/80/443/465/587/993/995 open | + outbound 53/udp+tcp |
| OS | Debian 13, fresh install | — |

Before it changes anything, a fresh install checks the server: it stops when `/` or `/var` has less than 10 GB free, and warns when RAM is well under 2 GB.

The RAM guidance matches cPanel: **2 GB is the minimum, 4 GB is recommended.** The installer builds the panel (SPA + Go binaries) on the box, so on a ≤4 GB host it provisions a swap file of up to 2 GB (smaller when the disk is tight, so 8 GB stays free; none when it can't) and caps the build's memory (RAM-aware V8 heap + serialized `go build`) so compiling doesn't get OOM-killed — on 2 GB the build is slower but completes. Baseline services (MariaDB, CrowdSec) auto-size down on small hosts; on a very tight 2 GB box you can install without the `security` module to drop CrowdSec's ~500 MB WAF engine.

If outbound `:53/udp` is blocked (some labs), set `JABALI_DNS_FORWARDER=<a-reachable-resolver>` so the recursor forwards over TCP.

## Install

```bash
curl -fsSL https://get.jabali-panel.com | bash
```

It installs the current stable release, and the server then follows the stable channel (see [Server Updates](./admin/server-updates.md#release-channels-and-signatures)). To install the current development release and have the server follow the development channel, set `JABALI_RELEASE_CHANNEL=development`. If GitHub has no development tag yet, its tag reference cannot be read, or the tagged installer cannot install from source, the installer falls back to the newest build from main:

```bash
curl -fsSL https://get.jabali-panel.com | JABALI_RELEASE_CHANNEL=development bash
```

The installer is idempotent — safe to re-run. It writes drop-ins, never overwrites manual edits to host configs outside of the files it owns.

It installs the release's code at the commit the release was built from. On a server that already runs a newer build, a re-run stops before it replaces the panel's code or binaries; update an installed server with `jabali update`.

### Environment variables

| Variable | Effect |
|---|---|
| `JABALI_DNS_FORWARDER=<ip>` | Force pdns-recursor to forward `.` to this resolver (use when outbound :53/udp is blocked). Installer also rewrites `/etc/resolv.conf` to point at the same IP and masks systemd-resolved. |
| `JABALI_RELEASE_CHANNEL=development` | Install the newest main build instead of the stable release, and set the server's release channel to development. The default is `stable`. |
| `JABALI_HOSTNAME=<fqdn>` | The server's hostname, same as `--hostname <fqdn>`; skips the prompt. The installer sets the system hostname to it and uses it for the server's own DNS zone and the panel's primary mail domain. |
| `JABALI_ADMIN_EMAIL=<email>` | The panel admin's email; skips the prompt. It must be a fully qualified address (`user@domain.tld`), because Let's Encrypt uses it as the contact address. Defaults to `admin@<hostname>` when the hostname has a dot and a real TLD. An unattended install (the installer's configuration screen, `JABALI_NONINTERACTIVE`, or no terminal) on a server whose hostname is not fully qualified stops before it changes anything, and asks you to set `JABALI_ADMIN_EMAIL=you@example.com`. A value that is set but not fully qualified stops the install too; the installer does not replace it. A terminal install asks again until the answer is valid. |
| `JABALI_ADMIN_USERNAME=<name>` | The panel admin's login username (lowercase letters, digits, `_` and `-`, starting with a letter or `_`, up to 32). Defaults to the admin email's part before the `@`, so `admin`. The installer's configuration screen has the same two fields. |
| `JABALI_SKIP_*` (various) | Skip individual install steps. Generally avoid — supported only for debugging. |

## Choosing modules

The core always installs: nginx with PHP-FPM, MariaDB, Redis, the panel, its agent, and Kratos for sign-in. Everything else is a module you choose.

**Interactive install.** The one-line install opens the installer. Pick a profile, then adjust the module list:

| Profile | Modules |
|---|---|
| Minimal | none |
| Web host | `dns`, `security`, `quota` |
| Mail server | `dns`, `mail`, `security` |
| Full | every module |
| Custom | starts from Web host |

**Unattended install.** Set `JABALI_MODULES` to a comma list of module keys. The installer then skips its screens and installs that list:

```bash
curl -fsSL https://get.jabali-panel.com | JABALI_MODULES=dns,mail,security bash
```

Left unset, `JABALI_MODULES` gives the Web host profile. Set but empty, it gives Minimal.

| Key | Installs |
|---|---|
| `dns` | PowerDNS: authoritative DNS and per-domain records. |
| `mail` | Stalwart mail server and Bulwark webmail. Needs `dns`, which is added when missing. |
| `security` | CrowdSec, malware scanning (Linux Malware Detect, YARA-X), the UFW firewall and AppArmor. |
| `docker` | Docker engine and the admin's 1-click Docker apps. |
| `docker_apps` | Docker apps for hosting users. Needs `docker`, which is added when missing. It doesn't work in an unprivileged container. |
| `python_apps` | The runtime for users' Python apps. |
| `postgres` | PostgreSQL alongside MariaDB. |
| `quota` | Per-user disk quotas. |
| `api` | The REST API and its keys. |

To see what a selection installs without changing anything, add `--dry-run`:

```bash
curl -fsSL https://get.jabali-panel.com | JABALI_MODULES=dns,mail,security bash -s -- --dry-run
```

If `docker`, `docker_apps` or `postgres` fails to install, the installer warns and finishes the rest. That module's switch in the panel stays off, so you can turn it on there later.

**After the install.** Server Settings → Modules turns `dns`, `mail`, `security`, `quota` and `api` on or off. Docker, Docker apps for users and Python apps are under Server Settings → Apps; PostgreSQL is under Server Settings → Databases. From the shell, `install.sh --install-module KEY` installs `dns`, `mail`, `security`, `quota` or `ftp` on an installed server and turns it on, as Server Settings → Modules does.

## What the installer does

1. Verifies root, Debian 13, no conflicting cPanel/Plesk/CyberPanel install.
2. Adds Sury PHP repository (PHP 7.4–8.6) and PackageCloud for CrowdSec.
3. Installs Debian's own nginx package. Jabali does not use a Sury nginx build.
4. Installs system packages: nginx, mariadb, php-fpm (PHP 8.4 by default; set `JABALI_PHP_VERSIONS` to install more), redis, certbot, restic, ufw. phpMyAdmin and Adminer run on PHP 8.4 when it is installed, otherwise on the last version listed in `JABALI_PHP_VERSIONS`, so any selection works, including 8.5 alone. The modules add their own: pdns-server and pdns-recursor for `dns`; Stalwart for `mail`; CrowdSec, Linux Malware Detect (LMD) and YARA-X for `security`, which also sets up the UFW firewall; Docker for `docker`; postgresql for `postgres`.
5. Installs Kratos, and with `mail` Bulwark (Node SPA bridge), on Unix sockets — no TCP `:4433/:4434/:3000` exposure.
6. Builds `jabali-panel-api` (Go) and `jabali-agent` (Go), writes systemd units, starts services.
   Fresh installs also set the Cloudflare real-IP config, the long-domain nginx setting and the `.mjs` type at install time, so a host that has not run `jabali update` yet logs real visitor IPs.
7. Runs DB migrations.
8. Prints the panel URL, the admin username and a generated password.

## Post-install

```bash
jabali repair --diagnose   # 7-detector self-heal report
jabali update              # pulls latest code, rebuilds, migrates, reloads
```

Diagnostics:

```bash
journalctl -u jabali-panel.service -f
journalctl -u jabali-agent.service -f
jabali system diagnostic   # upload an encrypted support bundle; prints a link and a password
```

## Uninstall

Redeploying the VM is the cleanest teardown. To keep the host, run the installer's uninstall as root, from a downloaded copy of `install.sh`:

```bash
bash install.sh --uninstall                          # asks before each destructive step
bash install.sh --uninstall --yes                    # no prompts
bash install.sh --uninstall --purge-packages --yes   # also purge the OS packages
```

Its prompts read the terminal, so don't pipe it from `curl` unless you pass `--yes`. Each step is best-effort: a step that fails is skipped and the uninstall goes on, so it also cleans up after an install that stopped half-way.

It removes, without asking:

- the jabali-* services and timers with their drop-ins, and the drop-ins Jabali added to nginx, MariaDB, CrowdSec and Redis;
- the Jabali binaries, and `/etc/jabali/`, `/etc/jabali-panel/` and `/etc/stalwart/`, including the panel's own certificates;
- `/var/lib/jabali*`, `/opt/jabali*` and `/var/log/jabali*`. This includes the **local backups** in `/var/lib/jabali-backups`: copy any you want to keep first;
- the mail store in `/var/lib/stalwart`, so **all mail in every mailbox**;
- Redis and its data. Redis is purged even without `--purge-packages`;
- the nginx vhosts Jabali wrote, its PHP-FPM pools and AppArmor profiles, and its CrowdSec, audit, nftables, sysctl, SSH and DNS drop-ins;
- the system accounts `jabali`, `jabali-mail`, `jabali-webmail` and `stalwart`, and their groups.

It asks before:

- dropping the panel's databases `jabali_panel`, `jabali_pdns`, `jabali_kratos` and `stalwart_smtp`, with their MariaDB users. `--yes` drops them.
- removing users with a home directory under `/home`: all of them, none, or one by one. The list holds every account with a UID of 1000 or more, not only the ones Jabali created. `--yes` never removes them; remove any you want with `userdel -r <user>` afterwards.
- purging the OS packages Jabali installed. With `--purge-packages` it purges them without asking. With `--yes` alone it keeps them.

It leaves:

- the customers' own databases, and the MariaDB server unless you purge the packages;
- `/var/www`, apart from `/var/www/jabali-disabled`;
- `/etc/letsencrypt`;
- the users and their `/home` directories, unless you chose to remove them.

`--purge-packages` purges nginx, MariaDB, PowerDNS, PHP (every installed version), Node.js, certbot, CrowdSec and its bouncers, auditd, AppArmor, AIDE, UFW, restic and the other tools Jabali installed, then runs `apt autoremove --purge`. Generic tools such as git, curl and rsync stay. Purging MariaDB can delete every database on the host, the customers' too: back them up first.

There is no `jabali` command for this: only `install.sh --uninstall`.

## Known good install paths

- KVM / QEMU on a clean Debian 13 cloud image — works.
- Proxmox VE (KVM) guest — works.
- Xen HVM guest (XCP-ng) — works.
- LXC unprivileged — not supported (cgroup v2 host requirements).
- LXD privileged on a recent host — works.
- Docker / nspawn — not supported as the panel host (the panel itself uses systemd-machined for some operations).
