# Changelog

Each entry is one move of the `stable` tag. Servers on the stable channel
with Jabali panel self-update turned on (it is off by default) install the
commit `stable` points at, at their next automatic update (daily, 04:30);
others install it with `jabali update`. `stable` moves once a month, on the 1st, and in between only for a
hotfix ([runbook](docs/runbooks/hotfix-release.md)). Servers on the
development channel follow the weekly development release; urgent fixes can be
released manually.

An entry lists every change merged since the previous entry, oldest first,
and the migrations it adds. "Changing rows" names the migrations that update,
insert or delete existing data, not only the schema. The newest entry is
first.

Moves of `stable` before October 2026 did not follow the monthly schedule and
are not listed here. The commit history and the GitHub releases
(`release-<commit>`) have them.

## Adding an entry

Right after `stable` moves, generate the entry from the commit the previous
entry names, put it above the newest entry, and merge it to main through a
pull request:

```
git fetch origin --force main '+refs/tags/stable:refs/tags/stable'
tools/changelog-entry.sh <previous entry's commit> stable [--hotfix]
```

Add a line by hand when servers do something on their first update with it:
a data migration, a service restart, a new alert. The entry reaches stable
servers with the next move.

## 2027-01-02 — hotfix: `b43119744`

`stable` moved from `7ba13e017` to `b43119744`: 1 change.

No migrations.

- `b43119744` PHP Defense: trial rules match renamed arguments by position, so PHP 7 sites don't flood the log ([#3056](https://github.com/shukiv/jabali-panel/pull/3056), copied from `fad5d73c5`)

On its first update a server copies the corrected PHP Defense rules, and the panel re-renders the active rules when it starts. If that render runs before the agent is back, the old rules stay until the panel restarts once more: when `grep -c '\.pos(' /etc/jabali/snuffleupagus/active.rules` prints 0 after the update, run `systemctl restart jabali-panel`. Sites on PHP 7.x then stop writing warning lines to the log on every request. Sites on PHP 8 see no change.

## 2027-01-01 — monthly cut: `7ba13e017`

`stable` moved from `3b8daa9f5` to `7ba13e017`: 207 changes.

Migrations 000370–000385 (16). Changing rows: 000372, 000375, 000382.

Already on stable from earlier hotfixes: #2802 (`952453ee2`), #2851 and #2852 (`253fe9635`), #2904 (`07acbac1f`), #2918 (`ff1886eb9`), #2921 (`dd8d488b6`), #2948 (`ce333f309`), #2949 and #2950 (`3b8daa9f5`).

On its first update a server turns the LMD real-time malware monitor on, also where it was off (migration 000372, [#2860](https://github.com/shukiv/jabali-panel/pull/2860)). It is capped at half a CPU and 512 MB; an admin can turn it off again, see [Malware](docs/site/admin/malware.md).

Packages stored with a PHP worker cap of 0 get the default 20 (migration 000375, [#2872](https://github.com/shukiv/jabali-panel/pull/2872)).

Existing domains keep publishing subdomain records in their own zone: migration 000382 sets them to No, and the new server setting is off by default ([#2986](https://github.com/shukiv/jabali-panel/pull/2986)).

After the update, hosting accounts run no per-user systemd manager, so services a tenant started with `systemctl --user` stop. Cron jobs run as system timers; long-running processes go under [Background workers](docs/site/user/background-workers.md) ([#2885](https://github.com/shukiv/jabali-panel/pull/2885)).

Hosting packages get a max background workers limit, 10 by default; raise it per package up to 1000 (migration 000384, [#3001](https://github.com/shukiv/jabali-panel/pull/3001), [#3008](https://github.com/shukiv/jabali-panel/pull/3008)).

Stalwart moves from 1.3.2 to 1.4.0. The update restarts it once with its default role permissions refreshed, then locks the mailbox role again: mailboxes can't publish the new calendar links (a read-only calendar feed at a secret URL), which neither the panel nor the webmail offers.

Bulwark webmail moves from 1.22.1 to 1.26.4, which includes several upstream security fixes. A server whose mail still runs Stalwart 0.16 keeps its current Bulwark until its mail migration; the first update after that upgrades it.

**Known issue:** on a server with a private address, or behind NAT where the server can't reach its own public address, opening webmail from the panel can keep reloading the page. Until a fix ships, sign in on the webmail page itself (`https://mail.<your domain>`) with the mailbox address and its password.

**Known issue:** for a few minutes right after updating to this release, a scheduled (cron) job may run twice. Nothing is skipped. Fixed in the next release.

- `da9453e0e` AppSec: Elementor saves and category edits are no longer blocked ([#2799](https://github.com/shukiv/jabali-panel/pull/2799))
- `58c17f027` Changelog: early stable cut c895b9d48 (reseller lite) ([#2800](https://github.com/shukiv/jabali-panel/pull/2800))
- `06e87f3eb` Docs: align install channel, user form, SSO section, egress and database facts ([#2801](https://github.com/shukiv/jabali-panel/pull/2801))
- `aa2b2d3f9` Migration: a home import never deletes files already in the account ([#2802](https://github.com/shukiv/jabali-panel/pull/2802))
- `a9806eb97` Migration: cPanel archive entry order no longer matters, and restores into different accounts get their own jobs ([#2803](https://github.com/shukiv/jabali-panel/pull/2803))
- `37813d2fd` WordPress migrator: the database export keeps every % and a failed export is never imported ([#2804](https://github.com/shukiv/jabali-panel/pull/2804))
- `31998abb4` Users: a rename that stops part-way finishes when it is run again ([#2805](https://github.com/shukiv/jabali-panel/pull/2805))
- `dfb395c5a` Users: deleting an account never races with its PHP pool being started again ([#2806](https://github.com/shukiv/jabali-panel/pull/2806))
- `b70e48150` Merge pull request #2807 from shukiv/merge-hotfix-import-no-delete
- `6f40c383a` Changelog: hotfix 952453ee2 ([#2808](https://github.com/shukiv/jabali-panel/pull/2808))
- `470e5124d` Mail: a failed Stalwart certificate create prints Stalwart's error (GH #2784) ([#2810](https://github.com/shukiv/jabali-panel/pull/2810))
- `3c2a0789a` CLI: commands close their database connection before exiting (GH #2809) ([#2812](https://github.com/shukiv/jabali-panel/pull/2812))
- `b736bf153` PHP: a domain can only be switched to an installed PHP version ([#2811](https://github.com/shukiv/jabali-panel/pull/2811))
- `668d87564` Users and databases: a delete stops before removing the row when a cleanup step fails ([#2813](https://github.com/shukiv/jabali-panel/pull/2813))
- `fb3b69214` DNS and malware settings: writes keep values they did not mean to change ([#2814](https://github.com/shukiv/jabali-panel/pull/2814))
- `8ef57042e` Docs: refresh HANDOFF, close KI-2, and document delete and import behaviour ([#2815](https://github.com/shukiv/jabali-panel/pull/2815), copied from `ce116724d`)
- `2d6cef27d` Caching: turning a domain's page cache off also turns off its WordPress cache ([#2816](https://github.com/shukiv/jabali-panel/pull/2816))
- `6e90724da` Docs: CONVENTIONS matches today's routes, config, CI and git flow; malware settings limits ([#2817](https://github.com/shukiv/jabali-panel/pull/2817))
- `9aa537519` test: wait for detached ftp disable in steady tick ([#2818](https://github.com/shukiv/jabali-panel/pull/2818))
- `3b6469320` Docs: RUNBOOK matches today's services, update path, SSL retries and DNS setup ([#2819](https://github.com/shukiv/jabali-panel/pull/2819))
- `1db22f602` Docs: drop an internal test host from the docs, and guard against it ([#2820](https://github.com/shukiv/jabali-panel/pull/2820))
- `2e13593aa` API tokens: full access must be chosen explicitly; tokens made before keep working ([#2822](https://github.com/shukiv/jabali-panel/pull/2822))
- `ae339f053` Docs: BLUEPRINT and the ADR index describe today's panel; commit style documented ([#2823](https://github.com/shukiv/jabali-panel/pull/2823))
- `c573bc91a` UI: rows with several actions show the main one and a … menu; fix two reseller column headers ([#2821](https://github.com/shukiv/jabali-panel/pull/2821))
- `5de46143d` UI: every icon comes from the @icons shim; lint blocks @ant-design/icons ([#2824](https://github.com/shukiv/jabali-panel/pull/2824))
- `fc35a44e1` Panel hostname: sign-in works on extra hostnames listed in panel_extra_hostnames ([#2825](https://github.com/shukiv/jabali-panel/pull/2825))
- `8db5bcec5` Mail: the mailbox action reads Change password, and the tenant's mailbox actions are in Hebrew ([#2826](https://github.com/shukiv/jabali-panel/pull/2826))
- `66df14acf` Docs: password actions for mailboxes and database users say what the panel does ([#2827](https://github.com/shukiv/jabali-panel/pull/2827))
- `9ff61bed3` CLI: jabali settings set can turn the Automation API on port 443 on and off ([#2829](https://github.com/shukiv/jabali-panel/pull/2829))
- `449a52cce` Audit log: server settings changes list which settings changed ([#2828](https://github.com/shukiv/jabali-panel/pull/2828))
- `f63bac66d` Automation tokens: a name already in use gives a clear error, not a raw database error ([#2830](https://github.com/shukiv/jabali-panel/pull/2830))
- `47a371c35` CLI: jabali settings set can turn the FTP server on and off ([#2831](https://github.com/shukiv/jabali-panel/pull/2831))
- `5d20d7049` ci(release): weekly + manual only, drop the push trigger ([#2832](https://github.com/shukiv/jabali-panel/pull/2832))
- `363f5c864` Malware: WordPress boot files quarantined by maldet are put back in place, with an alert ([#2833](https://github.com/shukiv/jabali-panel/pull/2833))
- `1118f6033` Cron: timers fire on the days the schedule means, and every accepted schedule makes a valid timer ([#2835](https://github.com/shukiv/jabali-panel/pull/2835))
- `4d2dc529a` Cron: a failed or racing edit never leaves a job in a state the operator wasn't told about ([#2836](https://github.com/shukiv/jabali-panel/pull/2836))
- `5f7f44273` docs(malware): quarantine location and row actions match the scanner ([#2837](https://github.com/shukiv/jabali-panel/pull/2837))
- `fdb862a0c` Migrations: the job page acts only on the job it shows, follows Retry live, and shows load errors ([#2838](https://github.com/shukiv/jabali-panel/pull/2838))
- `05ffeeb22` Migration: source-side exports use a private temp folder with a unique name ([#2839](https://github.com/shukiv/jabali-panel/pull/2839))
- `f91556039` Docs: DirectAdmin live SSH pull has its own section; the migrations page links to it ([#2840](https://github.com/shukiv/jabali-panel/pull/2840))
- `50d579a35` Cron: a timer that failed to start is started again, reconcile counts real changes, and the CLI says when a job was not applied ([#2841](https://github.com/shukiv/jabali-panel/pull/2841))
- `b423f47f9` Tables: the search box follows the URL, bad page values never reach the API, and the IP-in-use dialog lists the domains ([#2843](https://github.com/shukiv/jabali-panel/pull/2843))
- `ba2534e94` Tests: make test runs every package of the root module; docs stop promising a migration number and a CI coverage gate ([#2842](https://github.com/shukiv/jabali-panel/pull/2842))
- `910f6ef82` Migrations: discover Virtualmin servers (accounts, domains, mailboxes, databases); not yet offered in the wizard ([#2844](https://github.com/shukiv/jabali-panel/pull/2844))
- `e76983453` Resellers: Customers page and mail domains in Hebrew, and a dashboard pointer to Customers ([#2845](https://github.com/shukiv/jabali-panel/pull/2845))
- `227075eb1` AppSec: WordPress Google login no longer blocked by rule 930120 ([#2847](https://github.com/shukiv/jabali-panel/pull/2847))
- `0fcf27c20` Migrations: Virtualmin source builds its account export (not wired yet) ([#2848](https://github.com/shukiv/jabali-panel/pull/2848))
- `0f14cf549` Migrations: import Virtualmin servers over live SSH, with a docs page ([#2849](https://github.com/shukiv/jabali-panel/pull/2849))
- `8881146a0` Migrations: Virtualmin alias servers become domain aliases ([#2850](https://github.com/shukiv/jabali-panel/pull/2850))
- `557c231ec` Domains: a CDN-fronted domain keeps HTTPS when the DNS check can't tell ([#2851](https://github.com/shukiv/jabali-panel/pull/2851))
- `164037940` Build: Go toolchain 1.27.5 and golang.org/x/net v0.64.0 ([#2852](https://github.com/shukiv/jabali-panel/pull/2852))
- `7a59aacbc` Merge pull request #2853 from shukiv/merge-hotfix-fronted-keep-443
- `d5236165b` Changelog: 2026-12-20 hotfix 253fe9635 ([#2854](https://github.com/shukiv/jabali-panel/pull/2854))
- `4bf43f579` Release signing: the self-check uses the key the servers trust ([#2855](https://github.com/shukiv/jabali-panel/pull/2855))
- `b75de14ed` AppSec exclusions: user agent, query argument and expiry conditions (renderer and agent wire) ([#2856](https://github.com/shukiv/jabali-panel/pull/2856))
- `e4b941efa` AppSec exclusions: user agent, query argument and expiry in the DB, CLI, API and docs ([#2857](https://github.com/shukiv/jabali-panel/pull/2857))
- `591099048` feat(ui): narrow AppSec exclusions in admin ([#2858](https://github.com/shukiv/jabali-panel/pull/2858))
- `23ec530d6` Malware: the LMD real-time monitor is on by default, capped at half a CPU and 512 MB ([#2860](https://github.com/shukiv/jabali-panel/pull/2860))
- `b3265ebc6` PHP Defense: the agent refuses rules PHP cannot load, and keeps the current ones ([#2861](https://github.com/shukiv/jabali-panel/pull/2861))
- `0efcb6e8b` Docs: the LMD real-time monitor is on by default in the overview and the security table ([#2862](https://github.com/shukiv/jabali-panel/pull/2862))
- `d8c87e53d` PHP Defense: pending rules run as log-only trial rules after the live ones ([#2865](https://github.com/shukiv/jabali-panel/pull/2865))
- `374a19c72` docs: PHP Defense upload scan and trial rules, incident alert wording ([#2866](https://github.com/shukiv/jabali-panel/pull/2866))
- `67d28f4d8` WordPress: admins can replace changed core files with the official copies (file check → repair) ([#2863](https://github.com/shukiv/jabali-panel/pull/2863))
- `67cb647e6` Default vhost: the server's IPv6 is a specific default server too (GH #2859) ([#2867](https://github.com/shukiv/jabali-panel/pull/2867))
- `3c0dab1ec` Packages: reseller-owned packages, data layer and database checks (no routes yet) ([#2864](https://github.com/shukiv/jabali-panel/pull/2864))
- `9e8eef0fa` panel-ui: UserDrawer test waits for its last update before ending ([#2868](https://github.com/shukiv/jabali-panel/pull/2868))
- `bd9cd2487` WordPress database scan: read-only agent check and jabali app db-scan ([#2870](https://github.com/shukiv/jabali-panel/pull/2870))
- `58f45d33d` Packages: reseller packages stay off the admin side and follow their base package ([#2869](https://github.com/shukiv/jabali-panel/pull/2869))
- `81ea4f3c6` Input checks: DNS zone names at the agent, autoresponder subject on one line ([#2873](https://github.com/shukiv/jabali-panel/pull/2873))
- `c65d0bc68` Packages: an explicit 0 on create is kept, and the PHP worker cap is 1 to 2000 ([#2872](https://github.com/shukiv/jabali-panel/pull/2872))
- `bae5f4901` Reseller packages: the reseller's own packages API ([#2874](https://github.com/shukiv/jabali-panel/pull/2874))
- `b1a62a60d` Text: cut error and status text on a character boundary ([#2871](https://github.com/shukiv/jabali-panel/pull/2871))
- `eaddc9247` CI: run the migrations gate on MariaDB 11.8 ([#2876](https://github.com/shukiv/jabali-panel/pull/2876))
- `f79bfed2b` Reseller packages: Packages tab, package pickers and the admin's read-only list ([#2875](https://github.com/shukiv/jabali-panel/pull/2875))
- `6f25e57b7` WordPress database cleanup: jabali app db-clean plan, apply, undo ([#2879](https://github.com/shukiv/jabali-panel/pull/2879))
- `4fe2c6407` Bot detection: a Jabali challenge page, editable in Page Templates ([#2877](https://github.com/shukiv/jabali-panel/pull/2877))
- `90a32378b` Reseller Customers page: bind the password input, fix the Status and Save labels ([#2880](https://github.com/shukiv/jabali-panel/pull/2880))
- `eb057b849` Docs: the Disabled site page template is under Branding → Page Templates ([#2881](https://github.com/shukiv/jabali-panel/pull/2881))
- `3e7daf41e` SSH: the unfinished nspawn sandbox mode can no longer be selected (GH #2878) ([#2882](https://github.com/shukiv/jabali-panel/pull/2882))
- `3730f69d9` WordPress core repair: keep existing folder ownership, check new folders before setting their owner ([#2883](https://github.com/shukiv/jabali-panel/pull/2883))
- `806095f84` WordPress database cleanup: plan, apply and undo from the panel, for administrators ([#2884](https://github.com/shukiv/jabali-panel/pull/2884))
- `081ba926c` Cron: tenant jobs run as root-owned system units, and hosting accounts run no per-user systemd manager ([#2885](https://github.com/shukiv/jabali-panel/pull/2885))
- `ff28d2e29` Docs: cron runs as system timers, and text for app updates that don't exist is removed ([#2886](https://github.com/shukiv/jabali-panel/pull/2886))
- `b2267ac43` Users: renaming an account also moves its cron job commands to the new home ([#2887](https://github.com/shukiv/jabali-panel/pull/2887))
- `777673cea` Malware: restore a flagged file from a clean backup (agent) ([#2889](https://github.com/shukiv/jabali-panel/pull/2889))
- `6b84d7ce6` Malware: restore a flagged file from a clean backup (panel API + CLI) ([#2890](https://github.com/shukiv/jabali-panel/pull/2890))
- `1f3e8d6b2` Backups: the agent accepts only backend credential variables and checks Google key files ([#2893](https://github.com/shukiv/jabali-panel/pull/2893))
- `78c84ef56` Malware: restore a flagged file from a clean backup (admin UI) ([#2891](https://github.com/shukiv/jabali-panel/pull/2891))
- `4a3c76727` Egress: a contained state that cuts an account off from the outside (agent) ([#2892](https://github.com/shukiv/jabali-panel/pull/2892))
- `39af847af` Containment: a contained account can't resolve names through systemd-resolved (agent) ([#2895](https://github.com/shukiv/jabali-panel/pull/2895))
- `abb01130c` Mail: hold outbound mail from a contained account's domains (agent + installer) ([#2894](https://github.com/shukiv/jabali-panel/pull/2894))
- `71eb1757f` CI: advisory Trivy scan of the Docker-apps catalog images ([#2896](https://github.com/shukiv/jabali-panel/pull/2896))
- `63b0c55cd` Catalog bump: also refresh digests of side images, unversioned tags and held tracks ([#2897](https://github.com/shukiv/jabali-panel/pull/2897))
- `83be1c80a` docker-apps: retire the Flarum catalog entry ([#2898](https://github.com/shukiv/jabali-panel/pull/2898))
- `1ed510f44` nginx: serve .mjs files as JavaScript (GH #2900) ([#2901](https://github.com/shukiv/jabali-panel/pull/2901))
- `5868b4007` chore(docker-apps): Jabali Sounder 0.5.26 (security rebuild) ([#2902](https://github.com/shukiv/jabali-panel/pull/2902))
- `f081ef50b` Mail: Stalwart 1.3.2, since 1.2.2 was withdrawn upstream (GH #2903) ([#2904](https://github.com/shukiv/jabali-panel/pull/2904))
- `47a453cf2` Containment: the panel records a containment and keeps the account contained (core, no routes yet) ([#2899](https://github.com/shukiv/jabali-panel/pull/2899))
- `45997c348` Containment: the agent retries a failed resolver reload on the next sync ([#2905](https://github.com/shukiv/jabali-panel/pull/2905))
- `404fa74dc` trivy-catalog: report names Trivy and its DB, shows the full short digest and the real error line ([#2906](https://github.com/shukiv/jabali-panel/pull/2906))
- `5bd2e5d1a` Security: lean auditd — bounded logs, keyed watches, and an admin System changes view ([#2908](https://github.com/shukiv/jabali-panel/pull/2908))
- `168756805` Merge pull request #2909 from shukiv/merge-hotfix-stalwart-132
- `98ed78068` Changelog: stable hotfix 07acbac1f (Stalwart 1.3.2) ([#2910](https://github.com/shukiv/jabali-panel/pull/2910))
- `f6f0766d6` Backups: a tenant's on-demand backup sends the destination's own repo password ([#2911](https://github.com/shukiv/jabali-panel/pull/2911))
- `cd4db9a0d` Containment: the site_offline effect for domains and apps, with suspension layering (C2b-3) ([#2912](https://github.com/shukiv/jabali-panel/pull/2912))
- `3eb1bcc90` Containment: the cron effect holds the account's timers; suspension layering, Run now and restore refuse (C2b-2) ([#2913](https://github.com/shukiv/jabali-panel/pull/2913))
- `fafd90659` Containment: a deleted contained account stays contained until its Linux account is gone (C2b-1) ([#2914](https://github.com/shukiv/jabali-panel/pull/2914))
- `4825e5263` Background workers (#2878), piece 1: agent verbs and the sandboxed --exec-spec shell ([#2915](https://github.com/shukiv/jabali-panel/pull/2915))
- `d1621f0a4` Background workers (#2878), piece 2a: shared contract, background_workers table, workerops ([#2916](https://github.com/shukiv/jabali-panel/pull/2916))
- `693c0fe39` Refuse line breaks and NUL in credentials sent to host account tools ([#2918](https://github.com/shukiv/jabali-panel/pull/2918))
- `2af894a6e` Merge pull request #2919 from shukiv/merge-hotfix-credential-chars
- `ad04fb144` CHANGELOG: hotfix ff1886eb9 ([#2920](https://github.com/shukiv/jabali-panel/pull/2920))
- `01ad08487` Custom certificates: check the key pair for every key type and keep the previous certificate when nginx refuses an upload ([#2921](https://github.com/shukiv/jabali-panel/pull/2921))
- `ee01c65a3` Containment: the docker effect stops the account's Docker apps and keeps them stopped until release (C2b-4) ([#2922](https://github.com/shukiv/jabali-panel/pull/2922))
- `795065185` Security: a root-only record of the critical audit keys that a tenant flood cannot push out ([#2917](https://github.com/shukiv/jabali-panel/pull/2917))
- `e7c583f1b` Merge pull request #2923 from shukiv/merge-hotfix-custom-cert-checks
- `6f350ffcd` CHANGELOG: hotfix dd8d488b6 (stable moved from ff1886eb9) ([#2924](https://github.com/shukiv/jabali-panel/pull/2924))
- `1de0f8c50` Containment: a contained account's tombstone and holds are not dropped by mistake on teardown ([#2926](https://github.com/shukiv/jabali-panel/pull/2926))
- `c2d596f66` Containment guards: an unreadable record refuses as an internal error; restores keep held domains offline ([#2927](https://github.com/shukiv/jabali-panel/pull/2927))
- `c8b4f5f9b` Background workers (#2878), piece 2: panel API, reconciler and holds ([#2928](https://github.com/shukiv/jabali-panel/pull/2928))
- `27bdfbfa2` Agent host tests: repair drifted tests, real user delete test, runbook ([#2929](https://github.com/shukiv/jabali-panel/pull/2929))
- `8ffe90b3e` Containment: contain and release an account from the admin API and the CLI ([#2930](https://github.com/shukiv/jabali-panel/pull/2930))
- `ed76dc954` Admin: contain or release an account from the panel ([#2931](https://github.com/shukiv/jabali-panel/pull/2931))
- `301cad9d6` Containment: the cron effect also holds the account's background workers ([#2932](https://github.com/shukiv/jabali-panel/pull/2932))
- `2d478a8b8` UserDrawer test: render the warning modal in the per-test App so cleanup unmounts it ([#2933](https://github.com/shukiv/jabali-panel/pull/2933))
- `b49b3458a` Host tests runbook: a throwaway tenant and the default umask ([#2934](https://github.com/shukiv/jabali-panel/pull/2934))
- `4db26c34f` Contain drawer: start with a clean form each time it opens ([#2935](https://github.com/shukiv/jabali-panel/pull/2935))
- `bc8f3fbf7` Background workers (#2878), piece 3: tenant page ([#2936](https://github.com/shukiv/jabali-panel/pull/2936))
- `4e3144f59` Malware: optional automatic containment on a file hit (off by default) ([#2937](https://github.com/shukiv/jabali-panel/pull/2937))
- `0526a29a6` Docs: background workers run in the account slice ([#2938](https://github.com/shukiv/jabali-panel/pull/2938))
- `ed8a4e14b` Malware settings: SetAutoContain returns not-found when the settings row is missing ([#2939](https://github.com/shukiv/jabali-panel/pull/2939))
- `479d47105` Containment texts: DNS and plain FTP stop under the egress hold ([#2940](https://github.com/shukiv/jabali-panel/pull/2940))
- `ee2e1cc39` Add a security policy: report vulnerabilities privately ([#2941](https://github.com/shukiv/jabali-panel/pull/2941))
- `022f99bf2` Require a fully qualified admin email (GH #2942) ([#2943](https://github.com/shukiv/jabali-panel/pull/2943))
- `7a17a7698` Malware events get their owner, so Contain account shows on the Events tab ([#2944](https://github.com/shukiv/jabali-panel/pull/2944))
- `f9270fee3` Containment: the pending note fits a release too ([#2946](https://github.com/shukiv/jabali-panel/pull/2946))
- `6406afd0e` Tenant backup destinations, slice 1: storage, plan gate and API (GH #2907) ([#2947](https://github.com/shukiv/jabali-panel/pull/2947))
- `6be161d53` Backup: folder backups filter the whole home; refuse old folder-selection backups on download and restore ([#2948](https://github.com/shukiv/jabali-panel/pull/2948))
- `55df128e6` Backup: home and app-data backups read through a mount that follows no links ([#2949](https://github.com/shukiv/jabali-panel/pull/2949))
- `b2f4009c1` Backup: the no-link-follow mount check finds its mount by id, so homes under a linked parent and folders that are mount points back up ([#2950](https://github.com/shukiv/jabali-panel/pull/2950))
- `64efa16b7` Merge the folder-backup hotfix back into main (#2951)
- `fb72e838d` Changelog: stable hotfix ce333f309 ([#2952](https://github.com/shukiv/jabali-panel/pull/2952))
- `1f3f46afb` Agent-run tenant commands (wp-cli etc.) use the user's pinned CLI PHP, like their shell and cron do ([#2953](https://github.com/shukiv/jabali-panel/pull/2953))
- `6f49c027d` Docs: register apps on accounts imported before imports did it ([#2954](https://github.com/shukiv/jabali-panel/pull/2954))
- `b47081a1a` Merge the backup-reads hotfix back into main (#2955)
- `cffeb0b2b` Changelog: stable hotfix 3b8daa9f5 ([#2956](https://github.com/shukiv/jabali-panel/pull/2956))
- `455b0cd41` Docs: list Proxmox VE and Xen HVM (XCP-ng) guests as known good install paths ([#2957](https://github.com/shukiv/jabali-panel/pull/2957))
- `c632f404e` Suspend and unsuspend update the FTP alias sshd settings at once, from every entry point ([#2958](https://github.com/shukiv/jabali-panel/pull/2958))
- `3f242413c` Stalwart sizes its RocksDB cache from its own memory limit, which its AppArmor profile lets it read; its other harmless start-up reads are denied without logging ([#2959](https://github.com/shukiv/jabali-panel/pull/2959))
- `576c5852b` Quick-start guide: "Never show again" is also remembered in the browser, so a failed save doesn't bring it back ([#2960](https://github.com/shukiv/jabali-panel/pull/2960))
- `69f02596c` Tables hide their empty state while loading, backup polling refreshes without a spinner, and the support-chat notice stays closed in the browser ([#2961](https://github.com/shukiv/jabali-panel/pull/2961))
- `af0d8e480` htaccess import: a Header line's env=, expr= or early condition no longer ends up in the header value ([#2965](https://github.com/shukiv/jabali-panel/pull/2965))
- `84bec97a2` htaccess import: RewriteRule flags work in any spelling, [NC] keeps ignoring case, and [P] is no longer turned into a redirect ([#2966](https://github.com/shukiv/jabali-panel/pull/2966))
- `4d328a42e` Docs: user pages for Disk Usage, FTP accounts and API Docs; .htaccess import notes ([#2967](https://github.com/shukiv/jabali-panel/pull/2967))
- `4799f5d8d` install.sh: the MariaDB socket ACL tmpfiles line ends in a real newline ([#2968](https://github.com/shukiv/jabali-panel/pull/2968))
- `88a8c5d77` Bandwidth: the daily scan resumes where it stopped instead of losing the whole day ([#2969](https://github.com/shukiv/jabali-panel/pull/2969))
- `bb69f7b64` Docker apps: a second CLI install of the same app gets its own folder and project ([#2970](https://github.com/shukiv/jabali-panel/pull/2970))
- `31d4b9253` Databases: deleting a MariaDB database with a grant works again ([#2971](https://github.com/shukiv/jabali-panel/pull/2971))
- `640cd2512` Databases: the PostgreSQL process list cannot be padded with rows from query text ([#2973](https://github.com/shukiv/jabali-panel/pull/2973))
- `c0bc4990e` Database quota: a failed size check is retried after 5 minutes ([#2974](https://github.com/shukiv/jabali-panel/pull/2974))
- `d23d5b41d` Domains: a rename or owner change that fails after the files moved puts them back ([#2975](https://github.com/shukiv/jabali-panel/pull/2975))
- `28b1cd14f` Docs: the domains page describes rename in place and the move back of a failed rename ([#2976](https://github.com/shukiv/jabali-panel/pull/2976))
- `4d0703ee1` Stalwart: daily release watcher opens a signed-release bump PR ([#2979](https://github.com/shukiv/jabali-panel/pull/2979))
- `e2a7e48ae` DNS import: keep records with "1h" TTLs, "IN 300", relative CNAME targets and brackets in TXT values ([#2977](https://github.com/shukiv/jabali-panel/pull/2977))
- `b43d826c4` PHP pools: refuse opcache.memory_consumption sizes PHP misreads, and show "512M" in the user's OPcache form ([#2978](https://github.com/shukiv/jabali-panel/pull/2978))
- `c101cab6a` Merge pull request #2985 from shukiv/batch-2027-01
- `1614da363` Stalwart watcher: read the newest 30 releases; the 100-release listing passed the 4 MiB read cap ([#2983](https://github.com/shukiv/jabali-panel/pull/2983))
- `06dd09216` DNS: publish a subdomain's records in its parent's zone ([#2986](https://github.com/shukiv/jabali-panel/pull/2986))
- `89f77ca23` Installer: fresh installs set the Cloudflare real-IP config ([#2987](https://github.com/shukiv/jabali-panel/pull/2987))
- `9e56e3901` Let's Encrypt challenge files pass Block Country ([#2988](https://github.com/shukiv/jabali-panel/pull/2988))
- `bd6ac9eb1` Resellers: attaching or detaching a customer works without Redis ([#2989](https://github.com/shukiv/jabali-panel/pull/2989))
- `84c9d1360` CrowdSec: a slow reload no longer leaves Block Country saved on the server but not in the panel ([#2990](https://github.com/shukiv/jabali-panel/pull/2990))
- `8430d2db9` AppSec and bot detection saves stop before writing when a config file cannot be read ([#2991](https://github.com/shukiv/jabali-panel/pull/2991))
- `5250adff3` PHP pools: the tenant's OPcache form no longer overwrites the administrator's values (#2964) ([#2992](https://github.com/shukiv/jabali-panel/pull/2992))
- `6e25c1bd0` Merge pull request #2993 from shukiv/batch-2027-01b
- `d5bbf0120` Page cache: serve flsid email links from the cache ([#2984](https://github.com/shukiv/jabali-panel/pull/2984))
- `b58586486` install.sh: the MariaDB socket ACL tmpfiles line no longer takes the panel's write on the socket ([#2994](https://github.com/shukiv/jabali-panel/pull/2994))
- `2078b9abe` Page cache purge: cover the www and alias names of a site ([#2995](https://github.com/shukiv/jabali-panel/pull/2995))
- `4603bd3c4` Reconciler: a failed domain IP ACL lookup skips the vhost render instead of dropping the deny rules ([#2999](https://github.com/shukiv/jabali-panel/pull/2999))
- `94ac57091` OPcache form: memory steps go up to the administrator's value (GH #2964) ([#3000](https://github.com/shukiv/jabali-panel/pull/3000))
- `4469029d0` Hosting packages: max background workers per account (#2878) ([#3001](https://github.com/shukiv/jabali-panel/pull/3001))
- `e5e83a9a8` IP Access rules: one request-wide check per rule, never a location (#2997) ([#3002](https://github.com/shukiv/jabali-panel/pull/3002))
- `1884c7ac8` Backups: deleting a backup runs in the background, and many can be deleted at once (#2998) ([#3003](https://github.com/shukiv/jabali-panel/pull/3003))
- `68e631b54` WordPress cache: turning the cache on or off loads only the cache plugin, and a failed enable rolls back ([#3004](https://github.com/shukiv/jabali-panel/pull/3004))
- `e1a850f19` Backup delete: one INFO log line per finished batch, in the panel and the agent ([#3006](https://github.com/shukiv/jabali-panel/pull/3006))
- `c887de0f5` Suspending an account stops all its background workers at once ([#3009](https://github.com/shukiv/jabali-panel/pull/3009))
- `31c75bc54` Migration: a live pull no longer imports a mapped account under a new name, and only a hosting account can receive an import ([#3010](https://github.com/shukiv/jabali-panel/pull/3010))
- `a1c2c0dd3` Hosting packages: max background workers ceiling is 1000, up from 100 ([#3008](https://github.com/shukiv/jabali-panel/pull/3008))
- `5fdfbdeda` Mailboxes: Change password can set a password you type ([#3011](https://github.com/shukiv/jabali-panel/pull/3011))
- `6abb954f1` Mailboxes: set the quota of many selected mailboxes at once; the FTP page says the main login uses SFTP ([#3012](https://github.com/shukiv/jabali-panel/pull/3012))
- `5a9543613` Migration: an account under security containment can't receive an import ([#3014](https://github.com/shukiv/jabali-panel/pull/3014))
- `c9c81e5b0` Website mail: a contained account no longer sends through the smarthost ([#3015](https://github.com/shukiv/jabali-panel/pull/3015))
- `6f0fd6abd` test: the scoped restore account test looks for the rejected name, not "bad" ([#3019](https://github.com/shukiv/jabali-panel/pull/3019))
- `3925f8c80` Security: the Block Country card says in plain words what it blocks ([#3016](https://github.com/shukiv/jabali-panel/pull/3016))
- `422273b0b` README: screenshots of the panel near the top ([#3017](https://github.com/shukiv/jabali-panel/pull/3017))
- `0897481f6` Egress: tenant processes can't open connections to Docker app networks ([#3020](https://github.com/shukiv/jabali-panel/pull/3020))
- `2f93c2eac` Apps: the URL path is checked as a web path, not a folder, and each app has a read-only Details view (GH #3018) ([#3022](https://github.com/shukiv/jabali-panel/pull/3022))
- `68aa969d7` Mail: the mail host answers one named DAV principal, so Thunderbird finds address books (GH #3005) ([#3023](https://github.com/shukiv/jabali-panel/pull/3023))
- `2d5e0d0d0` Migration: a Plesk live pull copies the mailboxes of every domain in the subscription ([#3024](https://github.com/shukiv/jabali-panel/pull/3024))
- `d46c14f4e` test: another account cannot change a mailbox's quota ([#3025](https://github.com/shukiv/jabali-panel/pull/3025))
- `bf1cda7b0` Docs: runbook for the monthly stable cut ([#3026](https://github.com/shukiv/jabali-panel/pull/3026))
- `876be4887` README: why Jabali, a star request, demo-mode notes moved to Development ([#3029](https://github.com/shukiv/jabali-panel/pull/3029))
- `15bad0964` A GitHub star link in the installer, the admin dashboard and the demo ([#3030](https://github.com/shukiv/jabali-panel/pull/3030))
- `8e915157c` Docker apps: January catalog updates (majors held) ([#3032](https://github.com/shukiv/jabali-panel/pull/3032))
- `c7eaa62c7` January dependency updates (Go, npm, Adminer, Stalwart CLI, signature-base) ([#3033](https://github.com/shukiv/jabali-panel/pull/3033))
- `e916a679d` Mail: Bulwark 1.26.4 and Snuffleupagus 0.15.0, with Bulwark kept until Stalwart 1.0.3 ([#3035](https://github.com/shukiv/jabali-panel/pull/3035))
- `7ba13e017` Mail: Stalwart 1.4.0, and mailboxes cannot publish calendar links ([#3036](https://github.com/shukiv/jabali-panel/pull/3036))

## 2026-12-24 — hotfix: `3b8daa9f5`

`stable` moved from `ce333f309` to `3b8daa9f5`: 4 changes.

No migrations.

- `195ae2c2a` Backup: home and app-data backups read through a mount that follows no links ([#2949](https://github.com/shukiv/jabali-panel/pull/2949), copied from `55df128e6`)
- `fb482be3f` test: list the integration test's snapshot without LsPaths on the hotfix branch
- `0efb22a8b` Backup: the no-link-follow mount check finds its mount by id, so homes under a linked parent and folders that are mount points back up ([#2950](https://github.com/shukiv/jabali-panel/pull/2950), copied from `b2f4009c1`)
- `3b8daa9f5` test: list the new integration subtests' snapshot without LsPaths on the hotfix branch

## 2026-12-24 — hotfix: `ce333f309`

`stable` moved from `dd8d488b6` to `ce333f309`: 2 changes.

No migrations.

- `fbb42c231` Backup: folder backups filter the whole home; refuse old folder-selection backups on download and restore ([#2948](https://github.com/shukiv/jabali-panel/pull/2948), copied from `6be161d53`)
- `ce333f309` test: declare the folder-backup test doubles on the hotfix branch

## 2026-12-23 — hotfix: `dd8d488b6`

`stable` moved from `ff1886eb9` to `dd8d488b6`: 1 change.

No migrations.

- `dd8d488b6` Custom certificates: check the key pair for every key type and keep the previous certificate when nginx refuses an upload ([#2921](https://github.com/shukiv/jabali-panel/pull/2921), copied from `01ad08487`)

Security fix; update promptly. An uploaded custom certificate is now checked and tested before the domain's current certificate is replaced. The panel and the server both check that the key matches the certificate, for every key type. If nginx refuses the new certificate, the upload is refused and the previous certificate stays in place, including a Let's Encrypt certificate and its renewal. Stable servers with Jabali panel self-update turned on install it at their next daily update; otherwise, or to install it now, run `jabali update`.

## 2026-12-23 — hotfix: `ff1886eb9`

`stable` moved from `07acbac1f` to `ff1886eb9`: 1 change.

No migrations.

- `ff1886eb9` Refuse line breaks and NUL in credentials sent to host account tools ([#2918](https://github.com/shukiv/jabali-panel/pull/2918), copied from `693c0fe39`)

Security fix; update promptly. A password or password hash that contains a line break or a NUL byte is now refused before it reaches the server's account tools: first by the panel, with a clear error (HTTP 400 on the user routes, 422 on the reseller, API and FTP routes), and again by the agent. Normal passwords, including ones with spaces or `:`, are unaffected. Stable servers with Jabali panel self-update turned on install it at their next daily update; otherwise, or to install it now, run `jabali update`.

## 2026-12-23 — hotfix: `07acbac1f`

`stable` moved from `253fe9635` to `07acbac1f`: 1 change.

No migrations.

- `07acbac1f` Mail: Stalwart 1.3.2, since 1.2.2 was withdrawn upstream (GH #2903) ([#2904](https://github.com/shukiv/jabali-panel/pull/2904), copied from `f081ef50b`)

Stalwart withdrew 1.2.2, so new installs failed at the mail step until this move. On the first update with it, a server on Stalwart 1.2.2 downloads and checksum-verifies 1.3.2 and restarts Stalwart once (mail pauses for the few seconds of the restart). That restart adds Stalwart 1.3's permissions to its default roles, and jabali then switches booking pages, meeting polls and video providers off for mailboxes.

## 2026-12-20 — hotfix: `253fe9635`

`stable` moved from `952453ee2` to `253fe9635`: 2 changes.

No migrations.

- `b93d8de13` Domains: a CDN-fronted domain keeps HTTPS when the DNS check can't tell ([#2851](https://github.com/shukiv/jabali-panel/pull/2851), copied from `557c231ec`)
- `253fe9635` Build: Go toolchain 1.27.5 and golang.org/x/net v0.64.0 ([#2852](https://github.com/shukiv/jabali-panel/pull/2852), copied from `164037940`)

On the first update with it, `jabali update` replaces the server's Go with 1.27.5 (checksum-pinned download from go.dev). Domains still on their self-signed placeholder whose name has no public address now also get a `:443` block, without a redirect, so their vhosts are rendered once more and nginx reloads.

## 2026-12-16 — hotfix: `952453ee2`

`stable` moved from `c895b9d48` to `952453ee2`: 1 change.

No migrations.

- `952453ee2` Migration: a home import never deletes files already in the account ([#2802](https://github.com/shukiv/jabali-panel/pull/2802), copied from `aa2b2d3f9`)

## 2026-12-15 — early cut: `c895b9d48`

`stable` moved from `387c0ea4e` to `c895b9d48`: 109 changes.

Migrations 000357–000369 (13). Changing rows: 000365, 000368.

Moved early, on Shuki's word, to ship Reseller lite before the January cut. It carries everything merged to main since the December cut. Already on stable from earlier hotfixes: #2721 (`dd8cfa342`), #2740, #2741 and #2726 (`6d8c5ddbf`), #2769 (`519c020b2`), #2771 (`792dc8102`) and #2778 (`387c0ea4e`).

On the first update with it:
- 000365 turns `ssl_enabled` off for domains created with SSL mode "none"; 000368 marks the domains an account suspension disabled.
- Every site gets its own PHP-FPM pool: pools are re-rendered and reloaded once, letting running requests finish.
- Cache-enabled WordPress sites move off the legacy shared Redis user.
- Docker apps' published ports follow UFW.
- nginx turns on post-quantum TLS (X25519MLKEM768) and refuses `.php` files under WordPress uploads and Drupal files.
- maldet loads signature-base and the admin YARA rules; PHP Defense scans uploads with YARA-X.
- Stalwart's default certificate moves to the renewed one.
- Another account's id answers 404 instead of 403 on 134 tenant routes.

- `bf3181743` Changelog: the December stable cut (b086e6e7a) ([#2674](https://github.com/shukiv/jabali-panel/pull/2674))
- `6048f42ed` ITFlow: nginx keeps the paths ITFlow's .htaccess files protect ([#2675](https://github.com/shukiv/jabali-panel/pull/2675))
- `d43fcbf13` ITFlow 26.12.3 ([#2676](https://github.com/shukiv/jabali-panel/pull/2676))
- `1f3a4eea2` Update: stop the false "jabali-sendmail build failed" warning on every update ([#2677](https://github.com/shukiv/jabali-panel/pull/2677))
- `8132e7f8b` CLI: `jabali db sso` prints a working URL and clean --json ([#2678](https://github.com/shukiv/jabali-panel/pull/2678))
- `33c9b1d1b` Apps: Flarum and OpenEMR refuse the subdirectory "root" ([#2679](https://github.com/shukiv/jabali-panel/pull/2679))
- `3b2b950da` PHP: a pool reload lets running requests finish (up to 10 s) ([#2681](https://github.com/shukiv/jabali-panel/pull/2681))
- `88370faa9` PHP: each site gets its own pool, so one busy site can't take the account's workers ([#2682](https://github.com/shukiv/jabali-panel/pull/2682))
- `eea89e888` PHP: admins can set the PHP workers per site, per package and per domain ([#2683](https://github.com/shukiv/jabali-panel/pull/2683))
- `d3e233841` PHP: admins can give a site its own PHP master with a CPU cap ([#2684](https://github.com/shukiv/jabali-panel/pull/2684))
- `5df4977c7` Cron: a PHP script may sit anywhere in the account's home, not only a docroot (GH #2685) ([#2686](https://github.com/shukiv/jabali-panel/pull/2686))
- `924ac3805` Files: Ctrl/⌘- and Shift-click select rows, and the drop target lights up (GH #2669) ([#2687](https://github.com/shukiv/jabali-panel/pull/2687))
- `087cbbf1b` PHP pools: a deleted or web-off site's pool section leaves at once (GH #2680) ([#2688](https://github.com/shukiv/jabali-panel/pull/2688))
- `795793c0f` Nginx: post-quantum TLS (X25519MLKEM768) on by default, with an admin switch (GH #2689) ([#2690](https://github.com/shukiv/jabali-panel/pull/2690))
- `8753031f5` Install: a fresh install runs on Debian 13 only; Ubuntu 24.04 is no longer supported ([#2691](https://github.com/shukiv/jabali-panel/pull/2691))
- `650392cb6` CrowdSec: Stalwart 1.2 mail login failures are parsed again, so brute force is banned ([#2693](https://github.com/shukiv/jabali-panel/pull/2693))
- `6b5e37128` Mail: Stalwart sees the client's real address behind nginx, so mail login failures are throttled and banned ([#2695](https://github.com/shukiv/jabali-panel/pull/2695))
- `59989f59d` CrowdSec: remove the hand-installed Stalwart 1.2 hotfix parser once the real one has the fix ([#2694](https://github.com/shukiv/jabali-panel/pull/2694))
- `dd1f85580` Mail: server-wide Exchange switch for Outlook and phones (GH #2692) ([#2696](https://github.com/shukiv/jabali-panel/pull/2696))
- `7c99db1ef` PHP: changing the default version can also switch existing accounts (GH #2698) ([#2699](https://github.com/shukiv/jabali-panel/pull/2699))
- `93e3cece1` Domains: an admin can switch one domain's WAF to detection-only (GH #2640, GH #2697) ([#2700](https://github.com/shukiv/jabali-panel/pull/2700))
- `dbccccb87` Users: a suspension also stops the account's cron jobs, database logins and apps ([#2702](https://github.com/shukiv/jabali-panel/pull/2702))
- `ea3be4436` Node.js apps: choose Node.js 22, 24 or 26 per app; extra versions admin-installed and kept patched ([#2703](https://github.com/shukiv/jabali-panel/pull/2703))
- `908c21c07` Authorization: one place decides who may act on an account, every admin route classed, and a cross-tenant route test (reseller slice 0, part 1) ([#2704](https://github.com/shukiv/jabali-panel/pull/2704))
- `dee42f682` Users: deleting a user removes its app units, and the orphan sweep runs with app runtimes off ([#2705](https://github.com/shukiv/jabali-panel/pull/2705))
- `f58ce8178` Authorization: domain, DNS and SSL handlers ask authz, and a pin test records their answers (reseller slice 0, part 2) ([#2706](https://github.com/shukiv/jabali-panel/pull/2706))
- `bcac2763b` Security: CrowdSec top IPs lose their rank numbers, and the alerts chart fills its card ([#2707](https://github.com/shukiv/jabali-panel/pull/2707))
- `103dc5d7b` Authorization: database handlers ask authz (reseller slice 0, part 3) ([#2708](https://github.com/shukiv/jabali-panel/pull/2708))
- `66db31337` Authorization: mail handlers ask authz (reseller slice 0, part 4) ([#2709](https://github.com/shukiv/jabali-panel/pull/2709))
- `cbc57f60b` Authorization: file, cron, terminal and shared-resource handlers ask authz (reseller slice 0, part 5) ([#2710](https://github.com/shukiv/jabali-panel/pull/2710))
- `9e45ceb76` Authorization: app, Docker, Python, git, Composer and PHP handlers ask authz (reseller slice 0, part 6) ([#2711](https://github.com/shukiv/jabali-panel/pull/2711))
- `7ea435ced` Authorization: log, notification, user and /me handlers ask authz (reseller slice 0, part 7) ([#2712](https://github.com/shukiv/jabali-panel/pull/2712))
- `590f242cf` Authorization: no inline admin check is left, and the PHP policy exception gets its own question (reseller slice 0, part 8) ([#2713](https://github.com/shukiv/jabali-panel/pull/2713))
- `54641a8ba` Authorization: another account's id gets the same answer as a missing one (403 → 404 on 134 tenant routes) ([#2714](https://github.com/shukiv/jabali-panel/pull/2714))
- `8e74e9534` Security: the daily malware scan runs in the foreground and reports its result (GH #2715) ([#2716](https://github.com/shukiv/jabali-panel/pull/2716))
- `268c0fdaa` Updates: the Updates page can start an update again after the first one (GH #2717) ([#2718](https://github.com/shukiv/jabali-panel/pull/2718))
- `74ea391a1` PHP: moving accounts to the new default also merges an account's separate pool on that version (GH #2698) ([#2719](https://github.com/shukiv/jabali-panel/pull/2719))
- `23e0763b4` Authorization: another account's ids in a body, query or child path answer like missing ones ([#2720](https://github.com/shukiv/jabali-panel/pull/2720))
- `24ca90b90` Page cache: the cookie gate regex can no longer backtrack into a 500 ([#2721](https://github.com/shukiv/jabali-panel/pull/2721))
- `4781903eb` Tests: AppSec block fixtures use a recent time, not a fixed date ([#2726](https://github.com/shukiv/jabali-panel/pull/2726))
- `94df835e7` PHP: applying a pool never leaves the account without its pool file ([#2725](https://github.com/shukiv/jabali-panel/pull/2725))
- `98ba00916` Merge hotfix/cookie-gate-atomic into main's history ([#2722](https://github.com/shukiv/jabali-panel/pull/2722))
- `b0fbbd687` Changelog: the December 8 hotfix ([#2723](https://github.com/shukiv/jabali-panel/pull/2723))
- `897d3d3de` PHP: the Versions page shows the version the server's own php command uses ([#2724](https://github.com/shukiv/jabali-panel/pull/2724))
- `504d2583b` Cache: updates move sites off the legacy shared Redis user ([#2727](https://github.com/shukiv/jabali-panel/pull/2727))
- `74f49110c` Cache: the hourly repair sweep also moves sites off the legacy shared Redis user ([#2728](https://github.com/shukiv/jabali-panel/pull/2728))
- `f0346a64b` CI: E2E no longer queues behind other PRs, and the authorization sweeps run beside the race suite ([#2730](https://github.com/shukiv/jabali-panel/pull/2730))
- `9b83690c6` Docs: the daily malware scan, per-site Redis users, 404 for other accounts' ids, file selection and graceful pool reloads ([#2731](https://github.com/shukiv/jabali-panel/pull/2731))
- `962960eea` Docker: published ports follow UFW ([#2732](https://github.com/shukiv/jabali-panel/pull/2732))
- `6f3ad94fb` Docs: egress UI, MariaDB on 127.0.0.1, PHP versions and nginx source match the code ([#2733](https://github.com/shukiv/jabali-panel/pull/2733))
- `28bee85ff` Malware: maldet now loads signature-base and the admin YARA rules ([#2734](https://github.com/shukiv/jabali-panel/pull/2734))
- `5bcb6d624` nginx: a .php under WordPress uploads or Drupal files is refused, never run ([#2735](https://github.com/shukiv/jabali-panel/pull/2735))
- `f9fea40af` PHP Defense: scan every file uploaded to PHP with YARA-X ([#2736](https://github.com/shukiv/jabali-panel/pull/2736))
- `d7844d599` WordPress: check core and plugin files against WordPress.org's checksums ([#2737](https://github.com/shukiv/jabali-panel/pull/2737))
- `78a52f4a4` WordPress file check: a translated version.php matches in English fallback ([#2738](https://github.com/shukiv/jabali-panel/pull/2738))
- `56948443a` jabali-cache svn-deploy.sh: WordPress.org password from Bitwarden, never a silent exit ([#2739](https://github.com/shukiv/jabali-panel/pull/2739))
- `3ab044d80` jabali-cache: sites get only the plugin's release files ([#2740](https://github.com/shukiv/jabali-panel/pull/2740))
- `63e6da126` jabali-cache: purge a site's page cache once its plugin dev files are gone ([#2741](https://github.com/shukiv/jabali-panel/pull/2741))
- `6bf0837d9` PHP Defense: the upload scan runs in every mode, Off included ([#2742](https://github.com/shukiv/jabali-panel/pull/2742))
- `78f0c4254` PHP Defense: the simulation notice says the upload scan still blocks ([#2743](https://github.com/shukiv/jabali-panel/pull/2743))
- `af2a4b4ba` jabali-cache: the WordPress.org channel also reports removed dev files ([#2744](https://github.com/shukiv/jabali-panel/pull/2744))
- `fba0b2e96` CI: the Go test job gets its own build cache instead of the migrations gate's small one ([#2745](https://github.com/shukiv/jabali-panel/pull/2745))
- `88b72221b` Merge pull request #2746 from shukiv/merge-hotfix-cache-plugin-ship-only
- `23fd14a02` CHANGELOG: hotfix 6d8c5ddbf (jabali-cache ships only its release files) ([#2747](https://github.com/shukiv/jabali-panel/pull/2747))
- `3fb4f3b92` PHP pools: OPcache file cache per pool (admin opt-in) ([#2748](https://github.com/shukiv/jabali-panel/pull/2748))
- `c8c9cf76c` Reseller lite L1a: schema, models and repository (nothing reads them yet) ([#2750](https://github.com/shukiv/jabali-panel/pull/2750))
- `f5b7a32f0` Install: a fresh install no longer dies on the YARA build helper, and gets the steps it skipped ([#2751](https://github.com/shukiv/jabali-panel/pull/2751))
- `7d211871a` PHP pools: refuse an INI override the agent would refuse; restarts don't trip the start limit (GH #2698) ([#2752](https://github.com/shukiv/jabali-panel/pull/2752))
- `ca1dd8634` Turning a module off clears its failed services and stops their alerts; down-service reminders back off (GH #2749) ([#2754](https://github.com/shukiv/jabali-panel/pull/2754))
- `8c5d6f588` Install: no false "install.sh died" banner from the CrowdSec self-whitelist query ([#2755](https://github.com/shukiv/jabali-panel/pull/2755))
- `3bcaef943` Docs: Services page alerts skip units of a module that is off; Disable clears a failed state (GH #2749) ([#2756](https://github.com/shukiv/jabali-panel/pull/2756))
- `a7603879a` Security: a daily malware scan that finds malware no longer marks its unit failed ([#2757](https://github.com/shukiv/jabali-panel/pull/2757))
- `98f857094` Security: a per-user malware scan that finds malware finishes as done, not failed ([#2758](https://github.com/shukiv/jabali-panel/pull/2758))
- `83006f6fe` PHP: merging a separate pool into the default keeps its INI overrides; the move says when the version is already the default (GH #2698) ([#2760](https://github.com/shukiv/jabali-panel/pull/2760))
- `b96f97bb3` Malware: switch off a signature with known false positives on wp-config.php ([#2761](https://github.com/shukiv/jabali-panel/pull/2761))
- `ffd795221` WordPress cache: purge after Elementor and update changes, heal stale cached options, and let PHP-FPM send purges under AppArmor ([#2763](https://github.com/shukiv/jabali-panel/pull/2763))
- `5554c0ef8` Backups: a refused or skipped backup no longer removes an old one first ([#2762](https://github.com/shukiv/jabali-panel/pull/2762))
- `8d135ff2d` Domains, DNS records, mail throttles: a value created as off stays off ([#2764](https://github.com/shukiv/jabali-panel/pull/2764))
- `4ab1d208e` Cache doctor: find and clear stale cached WordPress options ([#2765](https://github.com/shukiv/jabali-panel/pull/2765))
- `7ca397f77` Updates: the development channel follows a weekly development release ([#2766](https://github.com/shukiv/jabali-panel/pull/2766))
- `1dffcd67a` Cache doctor: stale option repair runs, no false positive on plain values ([#2767](https://github.com/shukiv/jabali-panel/pull/2767))
- `fd229c161` fix: notification dedupe matches the whole tag ([#2768](https://github.com/shukiv/jabali-panel/pull/2768))
- `5acab7f33` Users: only manage server accounts the panel created ([#2769](https://github.com/shukiv/jabali-panel/pull/2769))
- `889268e03` Users and Files: show when a server account or home folder is missing, and let admins reprovision it ([#2770](https://github.com/shukiv/jabali-panel/pull/2770))
- `f62389ff3` fix: guard per-user ssh and ftp verbs by tenant uid ([#2772](https://github.com/shukiv/jabali-panel/pull/2772))
- `33a00347f` Mail: mailbox users can't read other accounts' free/busy ([#2771](https://github.com/shukiv/jabali-panel/pull/2771))
- `67b48b5a8` Merge pull request #2773 from shukiv/merge-hotfix-user-os-account
- `43d6b94e8` Changelog: stable hotfix 519c020b2 ([#2774](https://github.com/shukiv/jabali-panel/pull/2774))
- `75b5f6674` Merge pull request #2775 from shukiv/merge-hotfix-mail-principal-lookup
- `d481e51e5` Changelog: stable hotfix 792dc8102 ([#2776](https://github.com/shukiv/jabali-panel/pull/2776))
- `26a46a9d4` Hardening: CrowdSec's local diagnostics ports stay closed to site code ([#2778](https://github.com/shukiv/jabali-panel/pull/2778))
- `f678edafc` Docs: Users pages match how server accounts are managed ([#2777](https://github.com/shukiv/jabali-panel/pull/2777))
- `b6d438f18` Apps: cloning copies only that app's folder and leaves other apps in place ([#2779](https://github.com/shukiv/jabali-panel/pull/2779))
- `9c8567209` Reseller lite L1b: carry the reseller role in claims without granting access ([#2780](https://github.com/shukiv/jabali-panel/pull/2780))
- `3324f46bb` Merge pull request #2781 from shukiv/merge-hotfix-crowdsec-diag-port
- `304384982` Changelog: stable hotfix 387c0ea4e ([#2782](https://github.com/shukiv/jabali-panel/pull/2782))
- `58874330c` Reseller lite L2a: admin CLI, attach with allocated totals, suspend cascade ([#2785](https://github.com/shukiv/jabali-panel/pull/2785))
- `b31625110` Users: deleting an account always finishes on the server, and an admin's root cron jobs go with it ([#2786](https://github.com/shukiv/jabali-panel/pull/2786))
- `37365cf80` Installer: phpMyAdmin runs on an installed PHP version, so a selection without 8.4 installs (GH #2783) ([#2787](https://github.com/shukiv/jabali-panel/pull/2787), copied from `de120c116`)
- `b19adfe01` Mail: Stalwart's default certificate moves to the renewed one, and its settings are valid from install (GH #2784) ([#2788](https://github.com/shukiv/jabali-panel/pull/2788), copied from `266e3cd33`)
- `f8ba08ef6` Agent: no needless systemd reloads, auto-update units 0644, and two noisy log lines quieted ([#2789](https://github.com/shukiv/jabali-panel/pull/2789), copied from `0cba7d022`)
- `153387b1e` fix: preserve deliberate reseller customer suspensions ([#2790](https://github.com/shukiv/jabali-panel/pull/2790), copied from `f1ca0b315`)
- `59685af08` Reseller lite: the admin manages resellers in the panel (L2c) ([#2791](https://github.com/shukiv/jabali-panel/pull/2791), copied from `3f786bf69`)
- `8b7270aa0` Quota enforcement restores uncapped accounts ([#2792](https://github.com/shukiv/jabali-panel/pull/2792))
- `baf2fa409` SSO key rotation re-seals every sealed value and installs the key safely ([#2793](https://github.com/shukiv/jabali-panel/pull/2793))
- `ab0ad29f5` UI: complete pickers, safe Docker app edits, egress drawer and logout fixes ([#2794](https://github.com/shukiv/jabali-panel/pull/2794))
- `bceb08436` Reseller lite: resellers manage their own customers (L2b, API) ([#2795](https://github.com/shukiv/jabali-panel/pull/2795))
- `d0250d961` Reseller lite: a reseller can log in as its own customers (L3, API) ([#2796](https://github.com/shukiv/jabali-panel/pull/2796))
- `c895b9d48` Reseller lite: the Customers page in the tenant panel (L4) ([#2797](https://github.com/shukiv/jabali-panel/pull/2797))

## 2026-12-14 — hotfix: `387c0ea4e`

`stable` moved from `792dc8102` to `387c0ea4e`: 1 change.

No migrations.

- `387c0ea4e` Hardening: CrowdSec's local diagnostics ports stay closed to site code ([#2778](https://github.com/shukiv/jabali-panel/pull/2778), copied from `26a46a9d4`)

## 2026-12-13 — hotfix: `792dc8102`

`stable` moved from `519c020b2` to `792dc8102`: 1 change.

No migrations.

- `792dc8102` Mail: mailbox users can't read other accounts' free/busy ([#2771](https://github.com/shukiv/jabali-panel/pull/2771), copied from `33a00347f`)

## 2026-12-13 — hotfix: `519c020b2`

`stable` moved from `6d8c5ddbf` to `519c020b2`: 1 change.

No migrations.

- `519c020b2` Users: only manage server accounts the panel created ([#2769](https://github.com/shukiv/jabali-panel/pull/2769), copied from `5acab7f33`)

## 2026-12-11 — hotfix: `6d8c5ddbf`

`stable` moved from `dd8cfa342` to `6d8c5ddbf`: 3 changes.

No migrations.

- `11d06d178` jabali-cache: sites get only the plugin's release files ([#2740](https://github.com/shukiv/jabali-panel/pull/2740), copied from `3ab044d80`)
- `738698944` jabali-cache: purge a site's page cache once its plugin dev files are gone ([#2741](https://github.com/shukiv/jabali-panel/pull/2741), copied from `63e6da126`)
- `6d8c5ddbf` Tests: AppSec block fixtures use a recent time, not a fixed date ([#2726](https://github.com/shukiv/jabali-panel/pull/2726), copied from `4781903eb`)

On the first update with this build:

- The update's cache-plugin sweep goes over every ready WordPress site. A site with the page cache on gets the jabali-cache plugin re-staged with only its release files; a site with the cache off has the plugin's `tests/`, `bin/` and other development files removed. When a site's development files go, its page cache is purged so nginx stops serving old copies of them (a site that takes the plugin from wordpress.org gets that purge with the next monthly release, #2744).

## 2026-12-08 — hotfix: `dd8cfa342`

`stable` moved from `b086e6e7a` to `dd8cfa342`: 1 change.

No migrations.

- `dd8cfa342` Page cache: the cookie gate regex can no longer backtrack into a 500 ([#2721](https://github.com/shukiv/jabali-panel/pull/2721), copied from `24ca90b90`)

On the first update with this build:

- Within about 15 minutes of the agent restarting, the panel rewrites every PHP site's nginx config with the new cookie rule and reloads nginx. Visitors with many tracking cookies stop getting 500s; which pages are cached does not change.

## 2026-12-02 — monthly cut: `b086e6e7a`

`stable` moved from `00a08131d` to `b086e6e7a`: 181 changes. Three of them ([#2574](https://github.com/shukiv/jabali-panel/pull/2574), [#2578](https://github.com/shukiv/jabali-panel/pull/2578), [#2581](https://github.com/shukiv/jabali-panel/pull/2581)) reached stable servers early, in the 2026-11-25 hotfix.

Migrations 000347–000356 (10). Changing rows: 000348, 000355.

- `84018a0d6` PHP: a domain whose owner changed moves to its owner's pool, so PHP works again (GH #2421) ([#2455](https://github.com/shukiv/jabali-panel/pull/2455))
- `a52de1397` Changelog: the November 8 hotfix (GH #2440) ([#2456](https://github.com/shukiv/jabali-panel/pull/2456))
- `026896bf1` Domains: an Aliases tab, and aliases under the name in the domain list (GH #1625) ([#2451](https://github.com/shukiv/jabali-panel/pull/2451))
- `f9d2b02ff` Mail: a server without Bulwark gets a mail vhost nginx accepts, so other vhost changes go live again ([#2457](https://github.com/shukiv/jabali-panel/pull/2457))
- `1d151c126` Domains: deleting a domain on a server without mail finishes, and its vhost goes (GH #357) ([#2458](https://github.com/shukiv/jabali-panel/pull/2458))
- `896de105e` Mail: distribution lists can deliver to outside addresses, with an admin cap (GH #1833) ([#2459](https://github.com/shukiv/jabali-panel/pull/2459))
- `88dd3d954` Install: Composer installs when install.sh runs without HOME, and an update brings it back ([#2460](https://github.com/shukiv/jabali-panel/pull/2460))
- `c5060f1ce` Mail: the internal-only list limit comment names where 20 comes from ([#2461](https://github.com/shukiv/jabali-panel/pull/2461))
- `3d750d27d` Install: a fresh install's first AppSec pass waits for the panel binary instead of warning ([#2462](https://github.com/shukiv/jabali-panel/pull/2462))
- `f867e0b9a` SSH keys: add a public key by uploading its .pub file (GH #2425) ([#2463](https://github.com/shukiv/jabali-panel/pull/2463))
- `8c73ded2d` Domains: nginx serves the default page, so a site has no placeholder index.html (GH #2422) ([#2464](https://github.com/shukiv/jabali-panel/pull/2464))
- `4c647be96` Updates: the panel version check works on the root-owned checkout, and says when it fails (GH #2467) ([#2468](https://github.com/shukiv/jabali-panel/pull/2468))
- `f273dcec8` Panel SSL: a rewritten self-signed cert shows on its row, and the agent logs it ([#2469](https://github.com/shukiv/jabali-panel/pull/2469))
- `2eaa500ef` Journal: less per-pass noise from the disclaimer check, cron status reads and Stalwart's debug feed ([#2470](https://github.com/shukiv/jabali-panel/pull/2470))
- `152cec7ce` PHP: a per-user FPM unit whose pool was removed is skipped, not restarted forever ([#2471](https://github.com/shukiv/jabali-panel/pull/2471))
- `ceaaaa902` Mail lists: a list with outside addresses delivers by redirect from the list address (GH #1833) ([#2472](https://github.com/shukiv/jabali-panel/pull/2472))
- `9cd50b798` PHP: a pool's OPcache size reaches its master (GH #2466) ([#2473](https://github.com/shukiv/jabali-panel/pull/2473))
- `40ae659d0` Migration: a cPanel/WHM pull brings the mail, and mail import stays inside the migrated user's domains ([#2477](https://github.com/shukiv/jabali-panel/pull/2477))
- `abdfb0eac` Webmail: a server without the webmail unit stops warning every minute (GH #2474) ([#2476](https://github.com/shukiv/jabali-panel/pull/2476))
- `4bc70c3fb` Migration: a root-dialed source copy runs as the account, and a partial copy is reported, not failed ([#2478](https://github.com/shukiv/jabali-panel/pull/2478))
- `fb1210549` Mail: sign with RSA as well as Ed25519, so Gmail and Outlook see an aligned DKIM signature (GH #2479) ([#2480](https://github.com/shukiv/jabali-panel/pull/2480))
- `5625b32f3` Mail: Rotate DKIM changes the keys the mail server signs with, and rotates the RSA key too ([#2481](https://github.com/shukiv/jabali-panel/pull/2481))
- `4014c55b6` Mail: a domain rotated before the DKIM fix signs with its published key again ([#2482](https://github.com/shukiv/jabali-panel/pull/2482))
- `9c356a544` Mail: a domain's DKIM key files follow a rename and go with a delete ([#2483](https://github.com/shukiv/jabali-panel/pull/2483))
- `883dd6fd0` Tests: neutral account names in the migration fixtures ([#2484](https://github.com/shukiv/jabali-panel/pull/2484))
- `bde71554d` Tests: neutral account name in two cPanel restore fixtures ([#2485](https://github.com/shukiv/jabali-panel/pull/2485))
- `814f05a39` Migration: a cPanel addon domain's site lands in its own docroot, with its PHP version ([#2486](https://github.com/shukiv/jabali-panel/pull/2486))
- `3275a4ed5` migrate import: resolve the destination password after the user lookup ([#2488](https://github.com/shukiv/jabali-panel/pull/2488))
- `56f185b9e` Migration: cPanel mailboxes keep their source password ([#2489](https://github.com/shukiv/jabali-panel/pull/2489))
- `fc3b89bfc` Tests and comments: neutral names for customer domains and servers ([#2490](https://github.com/shukiv/jabali-panel/pull/2490))
- `ad6047f39` htaccess: convert each PHP directive once, and only ones a site may set ([#2487](https://github.com/shukiv/jabali-panel/pull/2487))
- `e035b0cab` Mailboxes: send-only accounts on domains whose mail is hosted elsewhere ([#2491](https://github.com/shukiv/jabali-panel/pull/2491))
- `9341b3100` Migration: a cPanel account with no Maildir gets a row, and accounts where mail is hosted elsewhere are send-only ([#2492](https://github.com/shukiv/jabali-panel/pull/2492))
- `eaf4b1130` Migration: SSH accepts a pin of any of the source's host keys, and a PHP install waits for the dpkg lock ([#2493](https://github.com/shukiv/jabali-panel/pull/2493))
- `8cdb71036` Nginx rules: php_setting takes only plain PHP directives and values ([#2494](https://github.com/shukiv/jabali-panel/pull/2494))
- `ec314755b` Migration: copies from a source use the job's pinned host key ([#2495](https://github.com/shukiv/jabali-panel/pull/2495))
- `94c0688ae` Mailboxes: a create is held to the hosting package's email-account limit ([#2496](https://github.com/shukiv/jabali-panel/pull/2496))
- `c2bcbb2e9` Mail Domains: list a domain whose mail is hosted elsewhere once it has send-only accounts ([#2497](https://github.com/shukiv/jabali-panel/pull/2497))
- `c16afc138` Reconciler tests: read the fake agent's configured failures under its lock ([#2498](https://github.com/shukiv/jabali-panel/pull/2498))
- `7f6cc4ce3` Install log: one install.log instead of a file per run ([#2499](https://github.com/shukiv/jabali-panel/pull/2499))
- `57b9d9ed9` Apps: Rebuild builds a Node.js or Python app again after its code changes ([#2500](https://github.com/shukiv/jabali-panel/pull/2500))
- `4d08671d3` Webmail: per-domain branding on mail.<domain>, behind a package switch (GH #2502) ([#2504](https://github.com/shukiv/jabali-panel/pull/2504))
- `429c10f8b` Backups: carry the webmail branding and its pictures, in system and account backups (GH #2502) ([#2506](https://github.com/shukiv/jabali-panel/pull/2506))
- `c42959bd5` CI: release, nightly, monthly deps and catalog bump run on GitHub-hosted runners ([#2507](https://github.com/shukiv/jabali-panel/pull/2507))
- `f8096497c` Backups: the backups folder and restore staging are root's, and a system restore from a file stages there ([#2508](https://github.com/shukiv/jabali-panel/pull/2508))
- `6a3340334` Shared files: the folder is created as a Directory, so Stalwart 1.0 accepts it ([#2509](https://github.com/shukiv/jabali-panel/pull/2509))
- `4ae32bda9` Backups: lists honour page_size, so every backup shows, and the counters count the same rows (GH #2505) ([#2510](https://github.com/shukiv/jabali-panel/pull/2510))
- `be69367f0` Scanner drop folders: a scanner uploads by FTP/SFTP into a shared Files folder (GH #2503) ([#2511](https://github.com/shukiv/jabali-panel/pull/2511))
- `faf236b26` Docker apps: EuroOffice Docs, with WOPI on for the webmail's document editor (GH #2501, GH #248) ([#2512](https://github.com/shukiv/jabali-panel/pull/2512))
- `f388c887e` FTP accounts: a deleted isolated account's files go to its owner ([#2513](https://github.com/shukiv/jabali-panel/pull/2513))
- `f0e1d4172` FTP accounts: a deleted isolated account's files in the shared temporary folders go to its tenant ([#2514](https://github.com/shukiv/jabali-panel/pull/2514))
- `54bfa231a` install.sh: jabali update heals the Snuffleupagus rules path ([#2516](https://github.com/shukiv/jabali-panel/pull/2516))
- `d085df72e` Disk quota: an isolated FTP account's quota comes out of its account's own limit ([#2517](https://github.com/shukiv/jabali-panel/pull/2517))
- `57c946eb9` Webmail: the admin can set a document editor, so office files open from webmail's Files (GH #2501) ([#2519](https://github.com/shukiv/jabali-panel/pull/2519))
- `5eb6b0640` Docker apps: EuroOffice starts on a fresh install (GH #2501) ([#2520](https://github.com/shukiv/jabali-panel/pull/2520))
- `325e78090` Webmail: the sign-in page has no JMAP Server field (GH #2518) ([#2521](https://github.com/shukiv/jabali-panel/pull/2521))
- `539a41ae0` Webmail branding: a save shows at once, and says when (GH #2502) ([#2522](https://github.com/shukiv/jabali-panel/pull/2522))
- `67ab36a5a` DNS: an owner's own DMARC record stays on a domain whose mail is elsewhere (GH #2523) ([#2524](https://github.com/shukiv/jabali-panel/pull/2524))
- `1837c9480` Panel SSL: the tab rides out the panel restart after issuing its certificate ([#2525](https://github.com/shukiv/jabali-panel/pull/2525))
- `ae1d97ef9` DNS: a zone's mail A/AAAA and SPF follow the server's new address ([#2526](https://github.com/shukiv/jabali-panel/pull/2526))
- `341180eb6` Migration: a cPanel account's certificates carry over and serve until Let's Encrypt takes over ([#2527](https://github.com/shukiv/jabali-panel/pull/2527))
- `e813a291f` Panel SSL: a new install turns Let's Encrypt on by itself once its hostname resolves here ([#2528](https://github.com/shukiv/jabali-panel/pull/2528))
- `f579a2ee0` Migrations: restore a DirectAdmin user backup offline (jabali migrate restore --directadmin) ([#2529](https://github.com/shukiv/jabali-panel/pull/2529))
- `f0a46afa6` Mail import: forwarders and filters created inert are stored inert ([#2530](https://github.com/shukiv/jabali-panel/pull/2530))
- `97c8933bf` Migration: a DirectAdmin restore no longer creates the owner's mailbox when the domain had no mail ([#2531](https://github.com/shukiv/jabali-panel/pull/2531))
- `4ba5ef0fd` Tests: neutral names in the DirectAdmin restore fixtures ([#2532](https://github.com/shukiv/jabali-panel/pull/2532))
- `ec99fc2ad` Sites: a WordPress in a subfolder serves its own permalinks ([#2534](https://github.com/shukiv/jabali-panel/pull/2534))
- `43c082ef7` Jabali Cache 1.3.0: pages of a Jetpack site are cached again ([#2535](https://github.com/shukiv/jabali-panel/pull/2535))
- `384a695db` Docker apps: Invoice Ninja, installable by tenants (GH #2533) ([#2536](https://github.com/shukiv/jabali-panel/pull/2536))
- `54f840c4b` Migration: a cPanel SSH pull keeps each domain's mail, forwarders and catch-alls ([#2537](https://github.com/shukiv/jabali-panel/pull/2537))
- `5a5924506` Domains: accept IDN TLDs (punycode xn--) in every domain and e-mail check ([#2538](https://github.com/shukiv/jabali-panel/pull/2538))
- `c534feeee` Migration: a live pull copies a nested addon site once, not twice ([#2540](https://github.com/shukiv/jabali-panel/pull/2540))
- `99b1152ab` Migration: a cPanel database user keeps its grant and its app keeps working ([#2539](https://github.com/shukiv/jabali-panel/pull/2539))
- `726fe2b8e` SSL: a domain on a Let's Encrypt shared wildcard serves HTTPS (GH #2545) ([#2549](https://github.com/shukiv/jabali-panel/pull/2549))
- `78b7f36df` Domains: change owner moves the domain's whole folder (GH #2541) ([#2546](https://github.com/shukiv/jabali-panel/pull/2546))
- `105dc7eca` Domains: change a reverse-proxy domain's port after create (GH #2544) ([#2547](https://github.com/shukiv/jabali-panel/pull/2547))
- `abb3d2079` Mail: a mailbox user changes their own password at mail.<domain>/mailbox-password (GH #2543) ([#2548](https://github.com/shukiv/jabali-panel/pull/2548))
- `56db7db59` OS updates: refresh the package lists right before the daily security-update run ([#2550](https://github.com/shukiv/jabali-panel/pull/2550))
- `a6eef9424` Mail: the Stalwart WebAdmin on :8449 can sign in again (GH #2542) ([#2551](https://github.com/shukiv/jabali-panel/pull/2551))
- `f113d21b1` PHP: 8.6 can be installed and used by domains, with PHP Defense ([#2552](https://github.com/shukiv/jabali-panel/pull/2552))
- `b5f2bb757` PHP: ionCube Loader installs again (pin loader 15.5.1) ([#2553](https://github.com/shukiv/jabali-panel/pull/2553))
- `58d6a0c17` DNS: PowerDNS takes 200 TCP connections (50 per client), so LE checks after an IP change don't fail ([#2555](https://github.com/shukiv/jabali-panel/pull/2555))
- `5062f1d9a` Webmail: mail.<panel hostname> serves the panel mail certificate, not the self-signed placeholder ([#2556](https://github.com/shukiv/jabali-panel/pull/2556))
- `62c9849a2` IP change: default server, /etc/hosts, CrowdSec whitelist, ns glue and PowerDNS follow the new address ([#2557](https://github.com/shukiv/jabali-panel/pull/2557))
- `ef68c82e1` Mail: a domain imported again under its name gets its DKIM keys again ([#2558](https://github.com/shukiv/jabali-panel/pull/2558))
- `4d90a9e4c` Migration: imported WordPress and other CMS sites show up as apps ([#2559](https://github.com/shukiv/jabali-panel/pull/2559))
- `584d014c7` Migration: an imported WordPress stops writing uploads to the old server's folder ([#2560](https://github.com/shukiv/jabali-panel/pull/2560))
- `78e3e9c32` SSL: a certificate issued over DNS-01 carries the domain's verified aliases (GH #2561) ([#2562](https://github.com/shukiv/jabali-panel/pull/2562))
- `014b9ed79` Panel SSL: a new install on a free jabalihosted.com hostname turns Let's Encrypt on by itself too ([#2563](https://github.com/shukiv/jabali-panel/pull/2563))
- `bd0e7489a` Branding: brand text is the browser tab title and the sign-in page's name ([#2564](https://github.com/shukiv/jabali-panel/pull/2564))
- `1852996d2` Mail: a server without the mail module no longer starts a Stalwart unit an old update left behind ([#2565](https://github.com/shukiv/jabali-panel/pull/2565))
- `552954138` Mail: the installer no longer takes a Stalwart that refuses its admin token as ready, or a 401 as an idempotent apply ([#2566](https://github.com/shukiv/jabali-panel/pull/2566))
- `eb2885fa9` SSL: a box set to Let's Encrypt staging tops certificates up on staging too ([#2567](https://github.com/shukiv/jabali-panel/pull/2567))
- `d7fcb41c9` Migration: a Plesk import carries the owner's contact email and each domain's PHP version ([#2568](https://github.com/shukiv/jabali-panel/pull/2568))
- `20dc69b74` DNS: a zone write that loses a MariaDB deadlock is retried ([#2569](https://github.com/shukiv/jabali-panel/pull/2569))
- `c087d2716` Migration: refresh works for an account whose user name has an underscore ([#2570](https://github.com/shukiv/jabali-panel/pull/2570))
- `151f6ffd8` Email enable on a domain whose mail provider is "none" makes Jabali its provider ([#2571](https://github.com/shukiv/jabali-panel/pull/2571))
- `00c040a28` Footer: a "Translate Jabali into your language" link to the Weblate project ([#2572](https://github.com/shukiv/jabali-panel/pull/2572))
- `1e9992b74` Page cache: WooCommerce shops stay cacheable, and turning the cache on no longer 404s files the app serves ([#2573](https://github.com/shukiv/jabali-panel/pull/2573))
- `ab80eeb0b` CrowdSec: a fresh install's AppSec accepts the nginx bouncer's key again ([#2574](https://github.com/shukiv/jabali-panel/pull/2574))
- `b7eb1fa1e` Redirects: up to 2,000 page redirects with 303, keep-query and trailing slash; .htaccess Redirect lines import into the list; a domain's error_page beats the branded one ([#2575](https://github.com/shukiv/jabali-panel/pull/2575))
- `cc3ef3396` Vhost: WooCommerce downloads and logs, FunnelKit data and All-in-One WP Migration backups are never served as files ([#2576](https://github.com/shukiv/jabali-panel/pull/2576))
- `0174afe03` Installer: the panel admin's login username can be set ([#2577](https://github.com/shukiv/jabali-panel/pull/2577))
- `1998ed21d` Install/update: warn when CrowdSec AppSec refuses the nginx bouncer's key ([#2578](https://github.com/shukiv/jabali-panel/pull/2578))
- `ec9c07465` htaccess import: a catch-all RedirectMatch no longer shadows earlier Redirects, and [R=410] warns ([#2579](https://github.com/shukiv/jabali-panel/pull/2579))
- `3ddd752a4` Domains: www can be switched on or off after create ([#2580](https://github.com/shukiv/jabali-panel/pull/2580))
- `adf3139ff` Login allowlist: only sshd's own success message counts ([#2581](https://github.com/shukiv/jabali-panel/pull/2581))
- `17fd90272` Login IPs: kept off CrowdSec bans, WAF still applies ([#2582](https://github.com/shukiv/jabali-panel/pull/2582))
- `daff51638` Domains: a new main domain gets www by default, .co.il included ([#2583](https://github.com/shukiv/jabali-panel/pull/2583))
- `265d3a9ed` AppArmor: the panel may lock files in /run/jabali-panel (mail scan) ([#2584](https://github.com/shukiv/jabali-panel/pull/2584))
- `988286814` Login allowlist: start-up cleanup retries until every login entry is gone ([#2585](https://github.com/shukiv/jabali-panel/pull/2585))
- `4c2543ee8` Updates: a failed system-packages run names the package dpkg could not set up ([#2586](https://github.com/shukiv/jabali-panel/pull/2586))
- `bc2e8c62a` AppSec exclusions: an exclusion can apply only to logged-in WordPress saves ([#2587](https://github.com/shukiv/jabali-panel/pull/2587))
- `569b37808` AppSec: two built-in WordPress admin exclusions become per-site ([#2589](https://github.com/shukiv/jabali-panel/pull/2589))
- `1bb654b0e` CrowdSec: check that AppSec answers after a reload, and restart crowdsec when it does not ([#2588](https://github.com/shukiv/jabali-panel/pull/2588))
- `fe928e50c` WordPress cache: allow ECHO for the site's Redis user, so phpredis reuses its persistent connection ([#2592](https://github.com/shukiv/jabali-panel/pull/2592))
- `8146d7088` jabali-cache 1.3.1: say the key count is not available when Redis refuses SCAN, instead of 0 ([#2593](https://github.com/shukiv/jabali-panel/pull/2593))
- `f1959a91f` Page cache: Cloudflare's __cf_bm, _cfuvid and cf_clearance cookies no longer bypass it ([#2594](https://github.com/shukiv/jabali-panel/pull/2594))
- `858736edf` PHP pools: a pool with no request_terminate_timeout ends a request after 330 s instead of never ([#2595](https://github.com/shukiv/jabali-panel/pull/2595))
- `11e43754f` Limits: a change reaches a user's running processes at once, and the CLI says when it did not ([#2597](https://github.com/shukiv/jabali-panel/pull/2597))
- `aa06216c4` Migrations: an account a migration creates gets the default package, Tier 3 ([#2598](https://github.com/shukiv/jabali-panel/pull/2598))
- `094ddc514` Packages: a package that users are on can't be deleted ([#2599](https://github.com/shukiv/jabali-panel/pull/2599))
- `16d79e1fd` Domains: a switch that redirects www.<domain> to <domain> with a 301 (GH #2591) ([#2600](https://github.com/shukiv/jabali-panel/pull/2600))
- `c3bf78e5d` Merge hotfix/appsec-lapi-url into main's history ([#2601](https://github.com/shukiv/jabali-panel/pull/2601))
- `b26880c13` Changelog: the November 25 hotfix ([#2602](https://github.com/shukiv/jabali-panel/pull/2602))
- `13b3e7519` AppSec: WooCommerce's Order Attribution cookies no longer trip rule 932230 ([#2603](https://github.com/shukiv/jabali-panel/pull/2603))
- `a8af40fd0` Update: a re-cloned checkout starts from the build the server runs ([#2604](https://github.com/shukiv/jabali-panel/pull/2604))
- `89c055145` Page cache: PHP requests also go to the site's access log ([#2605](https://github.com/shukiv/jabali-panel/pull/2605))
- `7fc3e0166` PHP: an old PHP version's pool is removed only after nginx has moved off it and drained ([#2606](https://github.com/shukiv/jabali-panel/pull/2606))
- `0040c8817` DNS: an apex SPF saved without quotes no longer gets a second SPF added ([#2607](https://github.com/shukiv/jabali-panel/pull/2607))
- `e1f6178ad` DNS: a domain whose DNS moves elsewhere loses its local resolver forward ([#2608](https://github.com/shukiv/jabali-panel/pull/2608))
- `6b57c915e` SSL: a domain on a pool IP (Listen IP) is served here, not fronted ([#2609](https://github.com/shukiv/jabali-panel/pull/2609))
- `d6bc32bbe` Installer: the screen ends when install.sh does, even if a child keeps its output open ([#2610](https://github.com/shukiv/jabali-panel/pull/2610))
- `cdd270cfc` Migration: a domain's DNS and mail stay where the source had them ([#2613](https://github.com/shukiv/jabali-panel/pull/2613))
- `f12dd5ffb` Domains: an admin can block xmlrpc.php per domain ([#2614](https://github.com/shukiv/jabali-panel/pull/2614))
- `3b7140a53` Installer: a small disk stops a fresh install before it changes anything, and the build swap fits the free space ([#2615](https://github.com/shukiv/jabali-panel/pull/2615))
- `58560fbad` Automation: creating an account whose username or email is taken is a conflict ([#2616](https://github.com/shukiv/jabali-panel/pull/2616))
- `02bae419e` Reset 2FA also removes security keys, so a lost key no longer locks a user out ([#2617](https://github.com/shukiv/jabali-panel/pull/2617))
- `55f0b2f42` Installer: check the server before the first question (GH #2612) ([#2618](https://github.com/shukiv/jabali-panel/pull/2618))
- `2ea90792f` jabali-cache 1.3.2: saving a post with many large revisions no longer runs out of memory ([#2620](https://github.com/shukiv/jabali-panel/pull/2620))
- `208e3d61d` AppSec: faster checks for large requests ([#2622](https://github.com/shukiv/jabali-panel/pull/2622))
- `20bc624d9` Backups: a restore's kept staging copy is removed after 24 hours; account-restore doesn't print the account metadata ([#2621](https://github.com/shukiv/jabali-panel/pull/2621))
- `370cf3a12` Backups: warn when a server takes no backups ([#2623](https://github.com/shukiv/jabali-panel/pull/2623))
- `93d3a3cc3` AppSec: exclusions that share a host and path render as one rule ([#2624](https://github.com/shukiv/jabali-panel/pull/2624))
- `717fddb70` AppSec: the CLI refuses an exclusion that wouldn't render, and render-config warns when one is cut ([#2625](https://github.com/shukiv/jabali-panel/pull/2625))
- `108d769ff` Python apps: the CLI list says whose app each is, and the docs show restarting one without the panel (GH #2626) ([#2627](https://github.com/shukiv/jabali-panel/pull/2627))
- `e921bce3d` Installer: a security module run keeps the server's public IP in the CrowdSec self-whitelist ([#2628](https://github.com/shukiv/jabali-panel/pull/2628))
- `0ae3ea8d8` Installer: the CrowdSec self-whitelist keeps the IP pool's default address ([#2629](https://github.com/shukiv/jabali-panel/pull/2629))
- `aae1bbfef` Free hostname: release it, and claim a new one after an IP move ([#2630](https://github.com/shukiv/jabali-panel/pull/2630))
- `1774810e5` SSL: a new certificate is served right away, not after the next unrelated nginx reload ([#2631](https://github.com/shukiv/jabali-panel/pull/2631))
- `897bad68f` CLI: jabali settings set takes the server addresses and nameservers ([#2632](https://github.com/shukiv/jabali-panel/pull/2632))
- `aa2fb81c3` Backups: a database whose restic upload fails no longer wedges the whole backup ([#2633](https://github.com/shukiv/jabali-panel/pull/2633))
- `bb9534cec` Panel certificates: after a panel rename, the mail certificate is requested for the new mail hostname ([#2634](https://github.com/shukiv/jabali-panel/pull/2634))
- `d3a1ad2ca` Malware: LMD's own maldet.service no longer runs real-time scanning behind the panel's toggle (GH #2636) ([#2637](https://github.com/shukiv/jabali-panel/pull/2637))
- `ff1185e04` Backups: a database name with a hyphen is backed up, like restore already accepts it (GH #2638) ([#2639](https://github.com/shukiv/jabali-panel/pull/2639))
- `66f8004b7` Docs: AppSec operator controls name what exists (GH #2640) ([#2641](https://github.com/shukiv/jabali-panel/pull/2641))
- `da2a12b76` Docs: per-host AppSec detection-only needs render-config to apply (GH #2640) ([#2642](https://github.com/shukiv/jabali-panel/pull/2642))
- `85f818464` Automation API: add a domain or subdomain to an existing account ([#2643](https://github.com/shukiv/jabali-panel/pull/2643))
- `dab37223c` Modules: turning Security back on enables CrowdSec for boot again (GH #2640) ([#2644](https://github.com/shukiv/jabali-panel/pull/2644))
- `fe27ee400` Automation API: list, add, edit and delete DNS records ([#2646](https://github.com/shukiv/jabali-panel/pull/2646))
- `2f356315d` Docs: Server Settings → Modules → Security turns CrowdSec off server-wide (GH #2640) ([#2645](https://github.com/shukiv/jabali-panel/pull/2645))
- `86465a68c` Automation API: SSL status, issue and renew ([#2648](https://github.com/shukiv/jabali-panel/pull/2648))
- `9cc2240a4` Security off stays off through updates and WAF reloads (GH #2640) ([#2647](https://github.com/shukiv/jabali-panel/pull/2647))
- `3c05a9e93` Egress: FTP passive data replies are no longer dropped (GH #2650) ([#2651](https://github.com/shukiv/jabali-panel/pull/2651))
- `2d4d4b49c` Logs: tenants see recent WAF blocks on their own domains (GH #2640) ([#2652](https://github.com/shukiv/jabali-panel/pull/2652))
- `2127ea094` WAF: a failed CrowdSec reload puts the rule files back, so the next apply retries it ([#2653](https://github.com/shukiv/jabali-panel/pull/2653))
- `de293e58d` WAF: warn when the WordPress login gate excludes an injection rule ([#2654](https://github.com/shukiv/jabali-panel/pull/2654))
- `387c1cbbe` Bump actions/setup-go from 7.0.0 to 7.1.0 in the github-actions group ([#2649](https://github.com/shukiv/jabali-panel/pull/2649))
- `e7e947c33` chore(docker-apps): monthly catalog version bumps, December 2026 ([#2658](https://github.com/shukiv/jabali-panel/pull/2658))
- `a290b8aec` deps: monthly dependency bumps, December 2026 (GH #2656) ([#2659](https://github.com/shukiv/jabali-panel/pull/2659))
- `04355d6d5` Panel: build files under /assets/ get their own rate-limit bucket, and their errors aren't cached for a year ([#2661](https://github.com/shukiv/jabali-panel/pull/2661))
- `e2bc65a5b` Webmail: Bulwark 1.22.1 ([#2664](https://github.com/shukiv/jabali-panel/pull/2664))
- `7899275cc` CI: run the monthly deps and catalog workflows at 02:17 and 02:47 UTC ([#2665](https://github.com/shukiv/jabali-panel/pull/2665))
- `d7f62fa99` Mail: Stalwart 1.2.2 and stalwart-cli 2.0.1, with passkeys off for mailboxes ([#2660](https://github.com/shukiv/jabali-panel/pull/2660))
- `4eb6bf365` Mail queue: Retry and Delete pass stalwart-cli the arguments it takes ([#2662](https://github.com/shukiv/jabali-panel/pull/2662))
- `2000d3711` WordPress: wp-cli 3.0.1 ([#2666](https://github.com/shukiv/jabali-panel/pull/2666))
- `9ca3c8838` Databases: Adminer 6.3.1 ([#2667](https://github.com/shukiv/jabali-panel/pull/2667))
- `9b51d1332` Automation API: say whether a domain is live, and which TXT record proves it ([#2668](https://github.com/shukiv/jabali-panel/pull/2668))
- `596b43cc1` jabali-cache 1.3.3: wp-admin no longer loops on "No update required" after a core update ([#2672](https://github.com/shukiv/jabali-panel/pull/2672))
- `01fb90b87` Files: the folder tree shows new and removed folders without a page reload (GH #2669) ([#2670](https://github.com/shukiv/jabali-panel/pull/2670))
- `b086e6e7a` Webmail: the login page loads its settings again on hosts with AppArmor (GH #2671) ([#2673](https://github.com/shukiv/jabali-panel/pull/2673))

On the first update with this build:

- The mail server moves to Stalwart 1.2.2 and restarts once with the role permissions newer releases give added (mail rules, blocked and safe senders, calendar settings). What the panel turns off for mailbox users, such as passkeys, stays off. Mail is down for that restart only.
- The webmail moves to Bulwark 1.22.1 and restarts. Its telemetry state, which it keeps even with telemetry off, now lives in `/var/lib/jabali-webmail/telemetry`.
- Migration 000348: the admin cap on outside addresses in a distribution list drops to 20 where it was set above 20, because the mail server delivers at most 20 redirects per message. A lower value an admin chose stays.
- Migration 000355: the default package for migrated accounts (Server Settings → General) is set to "Tier 3" where that package still exists. A migration that names no package gives the new account this one; clear the setting to keep the old behaviour of no package.
- wp-cli moves to 3.0.1 and Adminer to 6.3.1; nothing restarts for them.

## 2026-11-25 — hotfix: `00a08131d`

`stable` moved from `a1f345aeb` to `00a08131d`: 3 changes.

No migrations.

- `2dc8721cb` Login allowlist: only sshd's own success message counts ([#2581](https://github.com/shukiv/jabali-panel/pull/2581), copied from `adf3139ff`)
- `4d1fded6f` CrowdSec: a fresh install's AppSec accepts the nginx bouncer's key again ([#2574](https://github.com/shukiv/jabali-panel/pull/2574), copied from `ab80eeb0b`)
- `00a08131d` Install/update: warn when CrowdSec AppSec refuses the nginx bouncer's key ([#2578](https://github.com/shukiv/jabali-panel/pull/2578), copied from `1998ed21d`)

On the first update with this build:

- When the agent first starts, it removes every `auto-whitelist: ssh` entry from the CrowdSec allowlist. The SSH half of the login allowlist now counts only sshd's own success message, read from the journal, so the next root SSH login from an address adds it again. Entries added by hand stay.
- If `url` in `/etc/crowdsec/local_api_credentials.yaml` is not `http://127.0.0.1:8081/`, the update sets it back and restarts CrowdSec. Until then AppSec refused the nginx bouncer's key and inspected no request, and pages loaded anyway. After the fix the WAF inspects requests again, so a request it blocks gets a 403 where it used to pass.
- The update then checks AppSec with the bouncer's key and prints a warning if AppSec still refuses it.

## 2026-11-08 — hotfix: `a1f345aeb`

`stable` moved from `5e6b69867` to `a1f345aeb`: 4 changes.

No migrations.

- `9ddb12928` Changelog: the November 8 early stable cut ([#2449](https://github.com/shukiv/jabali-panel/pull/2449))
- `db8178a87` Install: get.jabali-panel.com installs the stable release ([#2450](https://github.com/shukiv/jabali-panel/pull/2450))
- `52f3b6583` Update: put back a stub nspawn helper so released updates get past sync static assets (GH #2440) ([#2453](https://github.com/shukiv/jabali-panel/pull/2453))
- `a1f345aeb` Update: keep the checkout's owner, so root's git can read it again (GH #2440) ([#2454](https://github.com/shukiv/jabali-panel/pull/2454))

This hotfix lets `jabali update` finish again. Two changes from November 5 each stopped it:

- An update to any commit from November 5 on, `5e6b69867` included, stopped at "sync static assets". The update step of every release still copied the unused nspawn helper that one of those changes removed.
- An update run by `5e6b69867`, or any other build from November 5 on, stopped at "build panel-api + panel-agent (parallel)". The update gave the panel's checkout back to the service user, and root's git then refused to read it.

A server stuck at either step kept running its build. Its next `jabali update` goes through.

For a server already on `5e6b69867`, nothing else changes. The other changes are this file and the install commands, which only new servers run. A server coming from `db6d0f4da` gets everything in the `5e6b69867` entry below as well, Stalwart 1.0 included.

## 2026-11-08 — early cut: `5e6b69867`

`stable` moved from `db6d0f4da` to `5e6b69867`: 94 changes.

Migrations 000342–000346 (5). Changing rows: 000342.

- `0281aaf4b` Changelog: the November 2026 stable cut ([#2347](https://github.com/shukiv/jabali-panel/pull/2347))
- `e2a618387` Backups: Days to keep keeps every backup from those days, not one per day (GH #2300) ([#2329](https://github.com/shukiv/jabali-panel/pull/2329))
- `f5d8b89f8` Bot detection: paths of a domain that skip the challenge (GH #2328) ([#2348](https://github.com/shukiv/jabali-panel/pull/2348))
- `4c0503d12` Node.js apps on the Application Manager: backend (ADR-0175) ([#2232](https://github.com/shukiv/jabali-panel/pull/2232))
- `57558055f` DNS: zones are not sent NOTIFY to this server's own address ([#2349](https://github.com/shukiv/jabali-panel/pull/2349))
- `0fb22377a` Mail: a domain whose mail is off or hosted elsewhere gets its mail sent to its MX ([#2350](https://github.com/shukiv/jabali-panel/pull/2350))
- `cebbbd672` CLI: python-app list names a Node.js app's runtime ([#2351](https://github.com/shukiv/jabali-panel/pull/2351))
- `acde59f74` Node.js apps on the Application Manager: the UI (ADR-0175) ([#2352](https://github.com/shukiv/jabali-panel/pull/2352))
- `5f71e8589` Mail: ask before email goes off while mailboxes are left ([#2353](https://github.com/shukiv/jabali-panel/pull/2353))
- `2661c58ac` Docs: fix pages that disagree with each other or with the panel ([#2354](https://github.com/shukiv/jabali-panel/pull/2354))
- `eb40c4b12` Build(deps): bump the github-actions group with 2 updates ([#2342](https://github.com/shukiv/jabali-panel/pull/2342))
- `f1ad01390` Docs: keep a reverse-proxied app running; the mail tab is Accounts ([#2355](https://github.com/shukiv/jabali-panel/pull/2355))
- `2c276c93b` Deps: micro-key-producer 0.8.6 → 0.10.2 (browser SSH key generation) ([#2356](https://github.com/shukiv/jabali-panel/pull/2356))
- `4f7e7ce27` deps: Go 1.27.3 (GH #2338) ([#2357](https://github.com/shukiv/jabali-panel/pull/2357))
- `16228799c` deps: Stalwart 0.16.27 (GH #2338) ([#2358](https://github.com/shukiv/jabali-panel/pull/2358))
- `beb883749` CrowdSec: read Stalwart's mail log lines in any field order, and keep the log feed on every box ([#2359](https://github.com/shukiv/jabali-panel/pull/2359))
- `081a5ac17` Mail: new mail domains, mail statistics and DMARC reports work on Stalwart 1.0 as well as 0.16 ([#2360](https://github.com/shukiv/jabali-panel/pull/2360))
- `4e26e1fd7` Mail: a deleted alias, a removed group member or a changed catch-all applies at once on Stalwart 1.0 ([#2361](https://github.com/shukiv/jabali-panel/pull/2361))
- `897110dd8` Mail logs: the delivery log runs at debug, so delivered mail stays in Mail > Logs on Stalwart 1.0 ([#2362](https://github.com/shukiv/jabali-panel/pull/2362))
- `2189f3ecc` Install: the mail server plan and cache sizes fit Stalwart 1.0 as well as 0.16 ([#2363](https://github.com/shukiv/jabali-panel/pull/2363))
- `244437458` Mail: jabali update moves a host from Stalwart 0.16 to 1.0 ([#2364](https://github.com/shukiv/jabali-panel/pull/2364))
- `c2391d1f1` Mail: port 25 offers STARTTLS on hosts without IPv6 too ([#2365](https://github.com/shukiv/jabali-panel/pull/2365))
- `52ce87d81` CrowdSec: Stalwart events from port 25, 465 and 995 carry their protocol ([#2366](https://github.com/shukiv/jabali-panel/pull/2366))
- `7ccadea3c` Domains: each Add button on the Security tab sits above its list (GH #2328) ([#2367](https://github.com/shukiv/jabali-panel/pull/2367))
- `c8882d5c1` Mail: the move to Stalwart 1.0 skips a store on its own disk or with blobs elsewhere ([#2368](https://github.com/shukiv/jabali-panel/pull/2368))
- `bbc76d5eb` Docs: the Directory Privacy steps match the panel ([#2369](https://github.com/shukiv/jabali-panel/pull/2369))
- `be53f1a02` Updates: jabali update refreshes Jabali's CrowdSec parsers ([#2370](https://github.com/shukiv/jabali-panel/pull/2370))
- `aaddc3c3f` Mail: rotating the Stalwart admin login also updates webmail's copy ([#2371](https://github.com/shukiv/jabali-panel/pull/2371))
- `7f411b50e` Secrets: rotating the PowerDNS password also restarts jabali-agent ([#2372](https://github.com/shukiv/jabali-panel/pull/2372))
- `830e9f023` Docs: secret rotation says when to skip the root-password step, and why the mailhook token stays ([#2373](https://github.com/shukiv/jabali-panel/pull/2373))
- `c1b74fc15` TLS: jabali panel-cert new-key replaces a self-signed panel certificate's key ([#2375](https://github.com/shukiv/jabali-panel/pull/2375))
- `0c76301a1` CLI: panel-cert issue requests the certificate on the next pass, not after 10 minutes ([#2376](https://github.com/shukiv/jabali-panel/pull/2376))
- `3add03283` Agent: reconnect to the PowerDNS database instead of failing until restart (GH #2377) ([#2379](https://github.com/shukiv/jabali-panel/pull/2379))
- `a14f1b79b` DNS Zones: show whether the DNS server holds each zone (GH #2377) ([#2378](https://github.com/shukiv/jabali-panel/pull/2378))
- `6db4db7b0` Domains: Save limits gets its own row, and long values wrap in the Security lists (GH #2328) ([#2386](https://github.com/shukiv/jabali-panel/pull/2386))
- `92201cb47` chore(docker-apps): Forgejo 17.0.1 on track 17, 16 held (GH #2338) ([#2382](https://github.com/shukiv/jabali-panel/pull/2382))
- `85fb74555` chore(docker-apps): Memos 26.11.0 on a 26 track, 0.31 held (GH #2338) ([#2383](https://github.com/shukiv/jabali-panel/pull/2383))
- `b796ed61e` Logs: list every domain, not just the first 20 (GH #2381) ([#2387](https://github.com/shukiv/jabali-panel/pull/2387))
- `ad8d9d256` Webmail: AppSec skips every webmail host, including a new domain's and a custom mail hostname (GH #2380) ([#2388](https://github.com/shukiv/jabali-panel/pull/2388))
- `b6a73b223` Security: AppSec's panel-path allowlist names the panel by host name, port and address ([#2389](https://github.com/shukiv/jabali-panel/pull/2389))
- `5e25e01bb` Security: domain vhosts refuse a request that names the panel ([#2390](https://github.com/shukiv/jabali-panel/pull/2390))
- `9a942d783` Catalog: n8n 2.46.6 on track 2, n8n 3.x held (GH #2338) ([#2384](https://github.com/shukiv/jabali-panel/pull/2384))
- `453d2d8a8` Catalog: ONLYOFFICE Docs 10 for new installs, 9.4.0 held (GH #2338) ([#2385](https://github.com/shukiv/jabali-panel/pull/2385))
- `0caa24140` Security tab: narrow columns keep their width at Safari zoom (GH #2328) ([#2391](https://github.com/shukiv/jabali-panel/pull/2391))
- `c4d7b64dd` hostedsvc deploy: create secret and backup files owner-only ([#2392](https://github.com/shukiv/jabali-panel/pull/2392))
- `07ec6c5e4` Domains: restrict document root to plain path characters ([#2393](https://github.com/shukiv/jabali-panel/pull/2393))
- `110e0440c` Agent: open tenant paths through their directory descriptor ([#2394](https://github.com/shukiv/jabali-panel/pull/2394))
- `88ae282cf` Install: remove the nspawn sudo helper; retire it on update ([#2395](https://github.com/shukiv/jabali-panel/pull/2395))
- `a43100c3d` Catalog: ONLYOFFICE Update moves a 9 install to 10 (GH #2338) ([#2396](https://github.com/shukiv/jabali-panel/pull/2396))
- `41bb5ab39` Domains: a new owner's domain folders are 2750 again after an owner change ([#2397](https://github.com/shukiv/jabali-panel/pull/2397))
- `9a4e315e6` Domains: an owner change removes the old owner's emptied domain folder ([#2398](https://github.com/shukiv/jabali-panel/pull/2398))
- `fae2d2ff8` Panel checkout: root owns the whole tree ([#2399](https://github.com/shukiv/jabali-panel/pull/2399))
- `383fe8921` Agent: app installers keep a subdirectory inside the docroot ([#2400](https://github.com/shukiv/jabali-panel/pull/2400))
- `7be0dc4c5` Agent: domain.reown moves the docroot through directory descriptors ([#2401](https://github.com/shukiv/jabali-panel/pull/2401))
- `3dcbc97cb` Agent: login shells are set only for hosting users, and only to the SSH wrapper ([#2402](https://github.com/shukiv/jabali-panel/pull/2402))
- `2a8fe657c` Agent: a migration refresh writes only inside the dest user's home, from the staging folder ([#2403](https://github.com/shukiv/jabali-panel/pull/2403))
- `40f7aa1e1` Agent: a system restore loads only the panel's databases and refuses a staged tree with outside links ([#2404](https://github.com/shukiv/jabali-panel/pull/2404))
- `bbd221a4a` Docker apps: a port created without the reverse proxy, or disabled, is stored that way ([#2405](https://github.com/shukiv/jabali-panel/pull/2405))
- `443267c30` Logs: run the GoAccess report in an isolated frame ([#2406](https://github.com/shukiv/jabali-panel/pull/2406))
- `25ef1c960` Mail: say which groups, aliases and forwards a new mailbox did not get ([#2407](https://github.com/shukiv/jabali-panel/pull/2407))
- `fb27b134d` Open the tab before minting a one-time sign-in link ([#2408](https://github.com/shukiv/jabali-panel/pull/2408))
- `d7f4212cc` Domains: hold the package's domain limit at the insert ([#2409](https://github.com/shukiv/jabali-panel/pull/2409))
- `f262063f6` Databases: one maintenance run per engine, held at the insert ([#2410](https://github.com/shukiv/jabali-panel/pull/2410))
- `e9f0db7f0` Backups: refuse a second submit while the first is queued or running ([#2411](https://github.com/shukiv/jabali-panel/pull/2411))
- `28b6e8137` Agent: database statements with a password go to the client on stdin ([#2412](https://github.com/shukiv/jabali-panel/pull/2412))
- `9da4f2fd7` Free hostname service: one count per code try, hourly claim limits, IPv6 by /64 ([#2413](https://github.com/shukiv/jabali-panel/pull/2413))
- `d831b6d8a` Databases and database users: package limits hold when creates overlap ([#2414](https://github.com/shukiv/jabali-panel/pull/2414))
- `00178a71d` Backup restore upload: chunks land in order ([#2415](https://github.com/shukiv/jabali-panel/pull/2415))
- `b7b9794f6` Request body limit covers DELETE ([#2416](https://github.com/shukiv/jabali-panel/pull/2416))
- `a470b0d0b` Notifications: links stay inside the panel, and the email body is escaped ([#2417](https://github.com/shukiv/jabali-panel/pull/2417))
- `2c15f079b` Mail queue: a page past the end is an empty page, however large ([#2418](https://github.com/shukiv/jabali-panel/pull/2418))
- `c99ed34ee` Users: a password over 72 bytes gets a 400, not a 500 ([#2419](https://github.com/shukiv/jabali-panel/pull/2419))
- `159c4b77e` Apps: an install or clone counts against the package's database limits ([#2426](https://github.com/shukiv/jabali-panel/pull/2426))
- `2e1b40293` PHP versions: a background install takes the request's context before the handler returns ([#2427](https://github.com/shukiv/jabali-panel/pull/2427))
- `82fee3d4d` Domains: a hosting package that cannot be read refuses the create instead of lifting its domain limit ([#2428](https://github.com/shukiv/jabali-panel/pull/2428))
- `c7559f7f9` Docker apps: the package caps skip a tenant whose package cannot be read, and the allowlist applies within the disk quota ([#2429](https://github.com/shukiv/jabali-panel/pull/2429))
- `eca10bd5b` Agent: vhost renderers refuse a param that would change their nginx config ([#2430](https://github.com/shukiv/jabali-panel/pull/2430))
- `caf578037` Agent: app nginx snippets wait for the nginx lock, and InvoiceShelf checks its snippet values first ([#2431](https://github.com/shukiv/jabali-panel/pull/2431))
- `d1b5d5edc` Agent: a domain delete takes its app snippets with it, and waits for the nginx lock ([#2432](https://github.com/shukiv/jabali-panel/pull/2432))
- `de7c365ff` Reconciler: prune the snippet dirs of deleted domains once per start ([#2433](https://github.com/shukiv/jabali-panel/pull/2433))
- `3fe590f26` Agent: a full-server container's entries map to inner archives only for valid account names ([#2434](https://github.com/shukiv/jabali-panel/pull/2434))
- `fe1b8db84` SSO validate socket: request bodies are capped like the panel's other routes ([#2435](https://github.com/shukiv/jabali-panel/pull/2435))
- `eaa27ca21` Installer: panel.env, the SSO key and kratos.yml are created private ([#2436](https://github.com/shukiv/jabali-panel/pull/2436))
- `45ea9e606` Installer and free-hostname scripts: tokens go in the request body, not the command line ([#2437](https://github.com/shukiv/jabali-panel/pull/2437))
- `37288ce9c` Databases: phpMyAdmin and Adminer open through the shared sign-in tab helper ([#2438](https://github.com/shukiv/jabali-panel/pull/2438))
- `fe8aa2e05` Backups and audit prune: a malformed request body is refused, an empty one means the defaults ([#2439](https://github.com/shukiv/jabali-panel/pull/2439))
- `e75e23903` Installer: the one-time bootstrap passwords leave panel.env once the accounts exist ([#2441](https://github.com/shukiv/jabali-panel/pull/2441))
- `a0ef6593e` Backups: the CLI account restore sets up the agent client before it rebuilds the panel rows ([#2443](https://github.com/shukiv/jabali-panel/pull/2443))
- `0533e86dd` Restore: databases and database users keep to the account's package limits ([#2444](https://github.com/shukiv/jabali-panel/pull/2444))
- `3a537b938` SSO: a per-user limit on minting one-time sign-in links ([#2442](https://github.com/shukiv/jabali-panel/pull/2442))
- `28fdd88a4` Sign-in: login and recovery attempts are also counted per account ([#2445](https://github.com/shukiv/jabali-panel/pull/2445))
- `d440fc337` Install: a prebuilt release is installed from the commit it was built from ([#2446](https://github.com/shukiv/jabali-panel/pull/2446))
- `f1c6d190a` Install: install.sh --install-module turns the module on in the panel ([#2447](https://github.com/shukiv/jabali-panel/pull/2447))
- `5e6b69867` Install: the classic source install builds the stable release ([#2448](https://github.com/shukiv/jabali-panel/pull/2448))

This cut comes before the December 1 cut so that new servers install the stable release. From this cut on, the classic `install.sh` command installs `stable`, and get.jabali-panel.com does too once its own change follows. The December 1 cut still happens.

What servers do on the first update with it:

- Stalwart moves to 1.0 in this update. A server on 0.16.24 first gets 0.16.27, and its mail is then copied into a 1.0 store while 0.16.27 keeps serving. Mail stops for the final copy, about half a minute on a small server. The copy needs free space for about one and a half times the mail store, plus 1 GB. The 0.16 store stays at `/var/lib/stalwart-0.16` and its binary at `/opt/stalwart-0.16`. A server whose `/var/lib/stalwart` is a mount point or a symlink, or whose blob store is elsewhere, stays on 0.16.27, and the update says why. See [Moving to Stalwart 1.0](docs/site/mail.md#moving-to-stalwart-10).
- After the move, mail apps that signed in with OAuth sign in again once, and calendar and contact apps fetch their data again once. Search in mail is incomplete until Stalwart has rebuilt its index. A mailbox that turned on encryption at rest itself has to turn it on again.
- Jabali's CrowdSec parsers are rewritten where they differ from the release, and CrowdSec reloads if one changed. Without it, a server on Stalwart 1.0 would stop banning mail brute force.
- Port 25 offers STARTTLS where it didn't (servers without IPv6), and Stalwart's delivery log moves to debug, so delivered mail shows in Mail > Logs.
- Migration 000342 moves an account backup schedule's daily count to Days to keep, which now keeps every backup from those days.
- The admin password the installer wrote to `/etc/jabali/panel.env` is removed from it. `jabali user password <user>` sets a new one.
- The unused nspawn sudo helper and its sudoers grant are removed.

On the update after it, the first one run by the new `jabali update`: a panel checkout at `/opt/jabali-panel` whose `.git` isn't owned by root is moved to `/opt/jabali-panel.quarantine-<UTC>`, cloned again owned by root, and that update rebuilds everything. Remove the quarantined copy once the server works.

## 2026-11-01 — monthly cut: `db6d0f4da`

`stable` moved from `51fd7fc25` to `db6d0f4da`: 302 changes.

Migrations 000309–000341 (33). Changing rows: 000311, 000317, 000318, 000332, 000335, 000340.

- `9755a6aed` fix(mail): DMARC reports reach every domain; postmaster@ is the server admin's ([#1940](https://github.com/shukiv/jabali-panel/pull/1940))
- `35826ef14` feat(php): per-domain log_errors, file_uploads and short_open_tag, pinned so they cannot leak between domains — GH #1701 ([#1951](https://github.com/shukiv/jabali-panel/pull/1951))
- `bfa676212` feat(php): pin every per-domain PHP value on every PHP vhost, and show the value the pool really runs as the default — GH #1701 ([#1969](https://github.com/shukiv/jabali-panel/pull/1969))
- `393a37efa` feat(domains): a tenant domain goes live only after its owner proves the name — GH #1816 ([#1923](https://github.com/shukiv/jabali-panel/pull/1923))
- `1b51eba08` chore(db): drop the retired users.webmail_enabled column — GH #1817 ([#1970](https://github.com/shukiv/jabali-panel/pull/1970))
- `ad60c7788` fix(malware): "Update signatures" refreshes the signature-base YARA pack, not the removed PMF unit ([#1971](https://github.com/shukiv/jabali-panel/pull/1971))
- `8d121ac67` docs(ftp): isolated accounts re-mount on the first reconcile tick after a reboot; there is no boot unit ([#1972](https://github.com/shukiv/jabali-panel/pull/1972))
- `a05912544` feat(php): per-domain open_basedir and allow_url_fopen, pinned on every PHP vhost — GH #1701 Slice 3 ([#1974](https://github.com/shukiv/jabali-panel/pull/1974))
- `654a15a30` fix(php): app installs in a subfolder get the domain's PHP values — GH #1701 ([#1975](https://github.com/shukiv/jabali-panel/pull/1975))
- `29b19cebb` feat(php): PHP Settings shows each setting's state live and keeps unsaved changes safe — GH #1701 ([#1976](https://github.com/shukiv/jabali-panel/pull/1976))
- `f71a5eb91` fix(ui): sticky elements in tenant pages stay in view while the page scrolls ([#1977](https://github.com/shukiv/jabali-panel/pull/1977))
- `0dc8eaf3d` fix(backups): retention keeps or forgets whole backups, so no restore point is left partial — GH #1169 ([#1978](https://github.com/shukiv/jabali-panel/pull/1978))
- `e2d94d29f` fix(backups): retention works on rotated and default Local destinations and alerts when all fail; `backup retention verify` finds unrestorable backups — GH #1169 ([#1979](https://github.com/shukiv/jabali-panel/pull/1979))
- `2057dd0d0` fix(backups): retention keeps backups that lost only their manifest, and deletes rows with no snapshot left — GH #1169 ([#1980](https://github.com/shukiv/jabali-panel/pull/1980))
- `c7212ee34` fix(backups): retention alerts when a schedule's destinations cannot be loaded ([#1981](https://github.com/shukiv/jabali-panel/pull/1981))
- `b30e288ea` fix(backups): retention deletes the rows of old failed and cancelled backups ([#1982](https://github.com/shukiv/jabali-panel/pull/1982))
- `071da216b` fix(install): install systemd-timesyncd when it is missing, so the clock is synced ([#1983](https://github.com/shukiv/jabali-panel/pull/1983))
- `60c0f3b91` fix(crowdsec): the firewall bouncer no longer stays silently down ([#1984](https://github.com/shukiv/jabali-panel/pull/1984))
- `cfdb7e1c6` fix(backup): a timed-out restic command no longer leaves its lock behind ([#1985](https://github.com/shukiv/jabali-panel/pull/1985))
- `ae798731a` fix(backups): retention deletes the rows of backups whose manifest is gone — GH #1169 ([#1986](https://github.com/shukiv/jabali-panel/pull/1986))
- `0542d0314` fix(cron): System jobs shows the last run of a disabled job, and a disabled job as not scheduled — GH #1686 ([#1987](https://github.com/shukiv/jabali-panel/pull/1987))
- `616e48126` fix(update): switching to the stable channel never moves a box backwards ([#1988](https://github.com/shukiv/jabali-panel/pull/1988))
- `7feffc412` fix(backups): the retention sweep runs after the panel self-update, not alongside it ([#1989](https://github.com/shukiv/jabali-panel/pull/1989))
- `623f697e8` fix(php): a package that allows PHP exec functions really allows them, and picks disabled functions one by one — GH #1701 ([#1990](https://github.com/shukiv/jabali-panel/pull/1990))
- `1d50e7c8a` feat(mail): the catch-all is set on the mail domain's Settings tab — GH #1916 ([#1991](https://github.com/shukiv/jabali-panel/pull/1991))
- `f3e633ba8` chore: land the work stale branches still held — a serve wiring test and three blueprints ([#1994](https://github.com/shukiv/jabali-panel/pull/1994))
- `ef64db270` feat(files): the File Manager sorts by Name, Size or Modified when you click a header — GH #1184 ([#1995](https://github.com/shukiv/jabali-panel/pull/1995))
- `1f45e3c60` fix(backup): account-restore --apply=false really leaves the live system alone ([#1996](https://github.com/shukiv/jabali-panel/pull/1996))
- `71bcef49c` feat(mail): mail apps find calendars and contacts on their own, so the per-mailbox URL modal is gone — GH #1917 ([#1998](https://github.com/shukiv/jabali-panel/pull/1998))
- `012038bb6` feat(dns): one zone list — the name opens its records, and DNSSEC lives in the row's ⋯ menu — GH #1918 ([#2000](https://github.com/shukiv/jabali-panel/pull/2000))
- `189db834e` fix(php): a function this PHP-FPM build does not have is no longer shown as Allowed — GH #1701 ([#2002](https://github.com/shukiv/jabali-panel/pull/2002))
- `ed392219f` feat(nginx): a Front controller rule sets where requests that match no file go — GH #1999 ([#2005](https://github.com/shukiv/jabali-panel/pull/2005))
- `15642a648` fix(php): PHP Settings says when AppArmor lets exec functions start only the shell and cat — GH #2001 ([#2006](https://github.com/shukiv/jabali-panel/pull/2006))
- `fc5d78938` fix(php): say when an allowed exec function can start any program because PHP's AppArmor profile is not enforcing — GH #2001 ([#2007](https://github.com/shukiv/jabali-panel/pull/2007))
- `45806c1e6` fix(security): phpMyAdmin and Adminer can no longer start programs — their PHP pool disables the exec functions ([#2008](https://github.com/shukiv/jabali-panel/pull/2008))
- `89058a2f3` chore(apps): new ITFlow installs get v26.10 — GH #1973 ([#2009](https://github.com/shukiv/jabali-panel/pull/2009))
- `cda7a8307` fix(domains): deleting a domain on a server without mail finishes its teardown — GH #357 ([#2010](https://github.com/shukiv/jabali-panel/pull/2010))
- `807638655` fix(php): a failed PHP-FPM reload or restart says why, instead of "%!w(<nil>)" — GH #1820 ([#2011](https://github.com/shukiv/jabali-panel/pull/2011))
- `340b42ac8` fix(limits): a pool or Python app that cannot start because the account is at its Max tasks limit says so — GH #1820 ([#2012](https://github.com/shukiv/jabali-panel/pull/2012))
- `c28a1ce95` fix(python-apps): a first build no longer dies at the panel's 120s deadline — pip runs in the background — GH #357 ([#2013](https://github.com/shukiv/jabali-panel/pull/2013))
- `fa848b0d0` ux(dns): DNS Zones no longer shows the "provisioned automatically" callout — GH #1919 ([#2014](https://github.com/shukiv/jabali-panel/pull/2014))
- `56cf38a80` fix(dns): DNS records are managed only under DNS > Zones — GH #1920 ([#2015](https://github.com/shukiv/jabali-panel/pull/2015))
- `a596617fa` fix(services): restarting nginx from the panel no longer cuts off its own request — GH #1992 ([#2016](https://github.com/shukiv/jabali-panel/pull/2016))
- `c4a9b08f4` fix(backups): restoring an account backup into an account made on this server keeps its domains — GH #1993 ([#2018](https://github.com/shukiv/jabali-panel/pull/2018))
- `0c1e7196b` fix(security): restoring an uploaded backup can't write outside the target account or restore admin-level settings — GH #1993 ([#2019](https://github.com/shukiv/jabali-panel/pull/2019))
- `1d55a8bff` GH #1993: uploaded account backups stay on the server, listed in Backups with a retention choice ([#2020](https://github.com/shukiv/jabali-panel/pull/2020))
- `d4f50d572` GH #1993: a restore attaches mail, grants and apps to the account's own domain, mailbox or database of the same name ([#2022](https://github.com/shukiv/jabali-panel/pull/2022))
- `0938c607a` fix(update): re-render the AppSec config after the migrations, not before ([#2024](https://github.com/shukiv/jabali-panel/pull/2024))
- `700e1d728` fix(backups): a restore reports an app install or cron job that is already there as skipped, not "Error 1062" — GH #1993 ([#2027](https://github.com/shukiv/jabali-panel/pull/2027))
- `d5dd5db1d` fix(security): restoring an uploaded backup no longer imports the sign-in identity it carries — GH #1993 ([#2026](https://github.com/shukiv/jabali-panel/pull/2026))
- `6452c698e` fix(backups): a domain restored onto another server gets a new SSL certificate instead of staying on plain HTTP — GH #1993 ([#2028](https://github.com/shukiv/jabali-panel/pull/2028))
- `d49ccfcd7` feat(backups): a restore from an uploaded backup shows its progress by step — GH #1993 ([#2021](https://github.com/shukiv/jabali-panel/pull/2021))
- `aad13631a` fix(ssl): tenants no longer see Renew and Retry buttons that always fail with 403 ([#2030](https://github.com/shukiv/jabali-panel/pull/2030))
- `f464bdf5b` Creating an account that reuses an existing sign-in identity sets that identity's password ([#2031](https://github.com/shukiv/jabali-panel/pull/2031))
- `630a244cb` fix(backups): a restore recreates each database user's MariaDB account, grants and password — GH #1993 ([#2023](https://github.com/shukiv/jabali-panel/pull/2023))
- `4cb0f6643` GH #1993: a restore brings back the domains' custom DNS records ([#2025](https://github.com/shukiv/jabali-panel/pull/2025))
- `572cee827` fix(security): restores and migrations re-own a tenant's files without following a link swapped in mid-walk ([#2033](https://github.com/shukiv/jabali-panel/pull/2033))
- `13904d8bb` fix(backups): a restore from an uploaded backup follows no symlink outside a home or an app's data — GH #1993 ([#2035](https://github.com/shukiv/jabali-panel/pull/2035))
- `44cf076f3` GH #1993: a restore into an existing account keeps its home directory's owner and mode, so its sites stay up ([#2034](https://github.com/shukiv/jabali-panel/pull/2034))
- `a1910b390` feat(backups): a restore from an uploaded backup adds only what the account is missing, unless "Overwrite existing items with the backup" is checked — GH #1993 ([#2036](https://github.com/shukiv/jabali-panel/pull/2036))
- `2d5799d8e` fix(security): a restored domain's PHP limits reach its web server config only when the PHP settings page would accept them — GH #1993 ([#2037](https://github.com/shukiv/jabali-panel/pull/2037))
- `355b5b762` fix(security): a PHP pool restored from an uploaded backup keeps to the limits of the PHP pool page and the account's package — GH #1993 ([#2039](https://github.com/shukiv/jabali-panel/pull/2039))
- `04bc4f22e` fix(security): an uploaded backup's database users get access only to a database that holds nothing but the backup's data — GH #1993 ([#2040](https://github.com/shukiv/jabali-panel/pull/2040))
- `bca3e4dcc` feat(backups): with Overwrite on, a restore from an uploaded backup gives the account's existing mailboxes and database users the backup's settings — GH #1993 ([#2042](https://github.com/shukiv/jabali-panel/pull/2042))
- `ef762e730` fix(security): a domain restored from an uploaded backup takes a PHP limit only when the account's package lets a tenant set it — GH #1993 ([#2043](https://github.com/shukiv/jabali-panel/pull/2043))
- `b18cc13de` GH #1993: with Overwrite, a restore updates the account's own PHP pools ([#2044](https://github.com/shukiv/jabali-panel/pull/2044))
- `90058cb48` fix(installer): a failed download is tried once more over IPv4 — GH #2041 ([#2045](https://github.com/shukiv/jabali-panel/pull/2045))
- `7201968fb` GH #1993: with Overwrite, a restore updates the account's own domains ([#2046](https://github.com/shukiv/jabali-panel/pull/2046))
- `c09134876` fix(mail): a mail domain's Forwarders and Shared Folders tabs list that domain only — GH #1997 ([#2047](https://github.com/shukiv/jabali-panel/pull/2047))
- `ee9ae6e19` GH #1993: a restore recreates each PostgreSQL database user's role and grants ([#2048](https://github.com/shukiv/jabali-panel/pull/2048))
- `2967fe00c` GH #1993: a backup job restored into a recreated account rebuilds its panel rows ([#2049](https://github.com/shukiv/jabali-panel/pull/2049))
- `fc6b75727` GH #1993: a restore from an uploaded backup checks the backup against this server first ([#2050](https://github.com/shukiv/jabali-panel/pull/2050))
- `7ddb95a19` GH #1993: restored PostgreSQL objects belong to the account's database user, not to postgres ([#2051](https://github.com/shukiv/jabali-panel/pull/2051))
- `0de6deb92` test: the pdnsutil and certbot test stubs reuse one directory per user ([#2052](https://github.com/shukiv/jabali-panel/pull/2052))
- `86dc6b7c6` GH #1993: a restore from an uploaded backup brings FTP passwords back into an account it created ([#2053](https://github.com/shukiv/jabali-panel/pull/2053))
- `287eb77b6` GH #1993: a restore from an uploaded backup brings SSH keys back only into an account it created ([#2054](https://github.com/shukiv/jabali-panel/pull/2054))
- `101abcfdc` fix(ftp): an account restored under the same username gets its FTP subaccounts on the next pass ([#2055](https://github.com/shukiv/jabali-panel/pull/2055))
- `5eb4bd0b8` GH #1993: an account restore brings back each domain's nginx rules, redirects and web settings ([#2057](https://github.com/shukiv/jabali-panel/pull/2057))
- `11748d69a` GH #1993: an account restore can bring the backup's SSL certificates back ([#2060](https://github.com/shukiv/jabali-panel/pull/2060))
- `3446c131d` chore(docker-apps): n8n 2.42.2, zitadel 4.19.4, and fresh openemr and peertube digests ([#2061](https://github.com/shukiv/jabali-panel/pull/2061))
- `f4a82c47b` GH #1956: Docker app Update never crosses a major the app can't take in place (Gitea 28, Nextcloud 35, Odoo 20) ([#2062](https://github.com/shukiv/jabali-panel/pull/2062))
- `925d799be` GH #1993: a restore brings back a domain's PHP settings, mail settings and web domain aliases ([#2063](https://github.com/shukiv/jabali-panel/pull/2063))
- `069f565f5` fix(mta-sts): deleting a domain removes its MTA-STS vhost, so nginx -t keeps passing ([#2064](https://github.com/shukiv/jabali-panel/pull/2064))
- `b3f3b9ad7` fix(security): a box without CrowdSec no longer gets an agent call and a warning on every admin request ([#2065](https://github.com/shukiv/jabali-panel/pull/2065))
- `05a53bea4` GH #2001: a failed AppArmor mode switch says why, and apparmor-utils gets installed ([#2066](https://github.com/shukiv/jabali-panel/pull/2066))
- `25c662737` GH #2003: a tenant can flush its own Redis keys (panel-run, scoped to its prefix) ([#2067](https://github.com/shukiv/jabali-panel/pull/2067))
- `2b340336b` jabali-cache 1.2.0: flushes bump a generation counter; jabali update syncs the bundled plugin ([#2068](https://github.com/shukiv/jabali-panel/pull/2068))
- `f7b043912` WP cache: the panel cleans up old cache generations; disabling or deleting a site removes its Redis user ([#2069](https://github.com/shukiv/jabali-panel/pull/2069))
- `ca85d4cb1` WP cache: a site's Redis user no longer gets SCAN (least privilege) ([#2070](https://github.com/shukiv/jabali-panel/pull/2070))
- `83cac19de` GH #2001: jabali-sendmail gets its own AppArmor profile file; an update keeps each profile's mode ([#2071](https://github.com/shukiv/jabali-panel/pull/2071))
- `0b12ddea7` GH #2056: the Modules card shows why a module install failed, and Mail waits for DNS ([#2074](https://github.com/shukiv/jabali-panel/pull/2074))
- `3e18489b9` GH #2056: website mail can go out through a smarthost ([#2075](https://github.com/shukiv/jabali-panel/pull/2075))
- `d094b7726` GH #2004: the update hands objects earlier restores left to postgres to the database's user ([#2076](https://github.com/shukiv/jabali-panel/pull/2076))
- `b69ff5f3f` docs: a mailbox's password is changed in the panel, not in webmail (GH #2072) ([#2080](https://github.com/shukiv/jabali-panel/pull/2080))
- `3eb1dbe8f` Mail: app passwords and API keys follow the panel's password change, disable and suspend ([#2081](https://github.com/shukiv/jabali-panel/pull/2081))
- `4939ccd7c` Mail: the spam filter thresholds are set in the panel, and an update keeps them (GH #2017) ([#2083](https://github.com/shukiv/jabali-panel/pull/2083))
- `1ddf4c5a9` Mail: a mailbox can trust senders, so their mail stays out of Junk (GH #2017) ([#2084](https://github.com/shukiv/jabali-panel/pull/2084))
- `1f7c8be9f` Agent tests no longer depend on the free disk space of the machine ([#2085](https://github.com/shukiv/jabali-panel/pull/2085))
- `eb9fb043c` Disk usage matches df: blocks reserved for root are not counted as used (GH #2029) ([#2086](https://github.com/shukiv/jabali-panel/pull/2086))
- `ba855d772` UserPHPPerformanceCard test: no toast can render after the test environment is gone ([#2087](https://github.com/shukiv/jabali-panel/pull/2087))
- `ab6619fab` GH #2032: a tenant can use their own Cloudflare token for DNS-01 ([#2088](https://github.com/shukiv/jabali-panel/pull/2088))
- `44b690612` GH #2032: users save their own Cloudflare token on the SSL page ([#2090](https://github.com/shukiv/jabali-panel/pull/2090))
- `f63af486c` GH #1249: admin Dashboard takes the community-mix layout (Option 7) ([#2092](https://github.com/shukiv/jabali-panel/pull/2092))
- `632823b1a` GH #2082: mail.<domain> gets its Let's Encrypt certificate when the site and DNS are elsewhere ([#2094](https://github.com/shukiv/jabali-panel/pull/2094))
- `3462ba9fb` GH #2082: mail.<domain> keeps answering Let's Encrypt with webmail off ([#2095](https://github.com/shukiv/jabali-panel/pull/2095))
- `731e9a9d0` GH #2082: mail apps keep autoconfig, calendars and contacts with webmail off ([#2096](https://github.com/shukiv/jabali-panel/pull/2096))
- `98ee194de` GH #2093: jabali says it must run as root, and names each cron job's account ([#2097](https://github.com/shukiv/jabali-panel/pull/2097))
- `1bfd30b45` GH #2093 follow-up: deleting or disabling a cron job stops its timer ([#2098](https://github.com/shukiv/jabali-panel/pull/2098))
- `f8dddcbb4` GH #1993: a restore brings back every PHP pool of the account, and an account with no email ([#2099](https://github.com/shukiv/jabali-panel/pull/2099))
- `d38e9d45c` Deleting an account no longer fails when its PHP pool is started again mid-delete ([#2100](https://github.com/shukiv/jabali-panel/pull/2100))
- `48b541c53` GH #2101: the Modules card says when it couldn't read the settings ([#2102](https://github.com/shukiv/jabali-panel/pull/2102))
- `1bcd29be7` docs: OPcache and JIT are set on the account's OPcache & JIT tab (GH #2091) ([#2103](https://github.com/shukiv/jabali-panel/pull/2103))
- `d5aca63d6` GH #2058: Reset password also sets the SSH/SFTP password and the stored hash ([#2104](https://github.com/shukiv/jabali-panel/pull/2104))
- `bb315e035` GH #2077: a destination test answers instead of the connection closing ([#2105](https://github.com/shukiv/jabali-panel/pull/2105))
- `a6aadc5fc` GH #2079: AIDE rebuild works, checks and rebuilds run in the background, and big reports aren't read as clean ([#2107](https://github.com/shukiv/jabali-panel/pull/2107))
- `ca1c2c23e` GH #2059: the Redis socket works from the SSH shell and cron jobs ([#2108](https://github.com/shukiv/jabali-panel/pull/2108))
- `d85d79c03` GH #2056, #2101: turning DNS on no longer runs `jabali update` and breaks PowerDNS ([#2109](https://github.com/shukiv/jabali-panel/pull/2109))
- `bd735ff96` Rotated install logs are deleted after 8 weeks ([#2110](https://github.com/shukiv/jabali-panel/pull/2110))
- `2d628745c` GH #2089: backup downloads are named for the account and time, and the list names the account and destination ([#2111](https://github.com/shukiv/jabali-panel/pull/2111))
- `8bf71c268` GH #1993: a restore from an uploaded backup converts an admin's nginx directives to rules ([#2112](https://github.com/shukiv/jabali-panel/pull/2112))
- `4ac415c4f` GH #2101: turning DNS on works when an earlier update masked PowerDNS ([#2113](https://github.com/shukiv/jabali-panel/pull/2113))
- `ee7f8fbf8` GH #2077: a failed connection test keeps its reason behind Cloudflare ([#2114](https://github.com/shukiv/jabali-panel/pull/2114))
- `c382c464f` Errors that say why keep their reason behind Cloudflare (GH #2077 follow-up) ([#2115](https://github.com/shukiv/jabali-panel/pull/2115))
- `3d0ef7efa` An agent failure keeps its message behind Cloudflare (GH #2077 follow-up) ([#2116](https://github.com/shukiv/jabali-panel/pull/2116))
- `829eb326b` GH #2077: an SFTP-only account can be a backup destination ([#2117](https://github.com/shukiv/jabali-panel/pull/2117))
- `6cf080a33` Backup key repair keeps a repository path one argument on the backup host ([#2118](https://github.com/shukiv/jabali-panel/pull/2118))
- `4f5ed1c51` GH #2101: the Modules card follows an install to its end ([#2119](https://github.com/shukiv/jabali-panel/pull/2119))
- `38b3b5a41` GH #2078: acknowledge an AppArmor profile kept in complain mode ([#2121](https://github.com/shukiv/jabali-panel/pull/2121))
- `a6f8a6833` CLI: a declined confirmation fails instead of exiting 0 ([#2123](https://github.com/shukiv/jabali-panel/pull/2123))
- `f05b25d81` GH #2122: Run now leaves a long job running instead of killing it ([#2124](https://github.com/shukiv/jabali-panel/pull/2124))
- `5fc0c9853` Root cron jobs run, and Run now, the log and Last run reach them ([#2125](https://github.com/shukiv/jabali-panel/pull/2125))
- `20825883d` Discussion #1032: Nextcloud one-click PHP app ([#2127](https://github.com/shukiv/jabali-panel/pull/2127))
- `addd6fa7f` One-click installers: pass credentials on stdin ([#2128](https://github.com/shukiv/jabali-panel/pull/2128))
- `1e251239b` AppArmor: tenant PHP gets no system D-Bus ([#2129](https://github.com/shukiv/jabali-panel/pull/2129))
- `2013ea77a` Python apps: no system D-Bus ([#2130](https://github.com/shukiv/jabali-panel/pull/2130))
- `df5f979ab` One-click installs refuse admin credentials the app would reject ([#2132](https://github.com/shukiv/jabali-panel/pull/2132))
- `cf569dd9a` panel-ui tests: toasts unmount with the test; DNS-template wait ([#2133](https://github.com/shukiv/jabali-panel/pull/2133))
- `953a16886` App snippets pass PHP to the domain's pool, not the default one ([#2134](https://github.com/shukiv/jabali-panel/pull/2134))
- `596efc187` Deleting a PHP pool removes that pool on the host, not the default one ([#2135](https://github.com/shukiv/jabali-panel/pull/2135))
- `9ad8cf8dd` Server Settings → Nginx reaches nginx on every panel start, not only on a save ([#2136](https://github.com/shukiv/jabali-panel/pull/2136))
- `8c40f7cf5` "Show nginx version: off" reaches nginx when nginx.conf has it commented out ([#2137](https://github.com/shukiv/jabali-panel/pull/2137))
- `d31440e09` A Moodle install's course files are the account's alone ([#2138](https://github.com/shukiv/jabali-panel/pull/2138))
- `3974bef45` Existing Moodle installs: the web server's group loses its way into the course files ([#2139](https://github.com/shukiv/jabali-panel/pull/2139))
- `bb322d97a` `jabali appsec exclusion list` says which rows an app install manages ([#2140](https://github.com/shukiv/jabali-panel/pull/2140))
- `cb2bed281` GH #2126: the panel hostname gets no per-domain certificate ([#2141](https://github.com/shukiv/jabali-panel/pull/2141))
- `3e0b0cc74` GH #2131: secondary DNS servers (AXFR + NOTIFY), and NOTIFY that is actually sent ([#2142](https://github.com/shukiv/jabali-panel/pull/2142))
- `f9c37f252` GH #2120: a tenant cron job's output shows on a volatile journal ([#2143](https://github.com/shukiv/jabali-panel/pull/2143))
- `aec341cb9` Fix logo display for light and dark modes ([#2106](https://github.com/shukiv/jabali-panel/pull/2106))
- `93ffecf28` GH #2120: a tenant cron job's last line shows when it has no newline ([#2144](https://github.com/shukiv/jabali-panel/pull/2144))
- `5b30d15c2` Login: a session with no panel account offers to sign out ([#2145](https://github.com/shukiv/jabali-panel/pull/2145))
- `34a787f20` Opt-in "Ask Jabali" AI support chat for the admin and client panels ([#2146](https://github.com/shukiv/jabali-panel/pull/2146))
- `c2bc8d4da` Updates page: cards stack in two columns, no hole under the shorter card ([#2147](https://github.com/shukiv/jabali-panel/pull/2147))
- `91a471878` Support chat: load the one hosted Ask Jabali script tag ([#2148](https://github.com/shukiv/jabali-panel/pull/2148))
- `cfe03cbde` WP cache: stage the bundled plugin by file descriptor, inside the account's home ([#2149](https://github.com/shukiv/jabali-panel/pull/2149))
- `1b51e0088` jabali settings set: support_chat_admin and support_chat_clients ([#2150](https://github.com/shukiv/jabali-panel/pull/2150))
- `3bce4e8df` docs: fix four claims that contradict the code ([#2151](https://github.com/shukiv/jabali-panel/pull/2151))
- `3831057c2` Docker-app domains get their Let's Encrypt certificate from the shared ACME root ([#2153](https://github.com/shukiv/jabali-panel/pull/2153))
- `e2e440445` A docker-app domain's vhost and certificate go with its domain row ([#2154](https://github.com/shukiv/jabali-panel/pull/2154))
- `ba71ca39e` Remove a Docker app vhost left without its domain row ([#2155](https://github.com/shukiv/jabali-panel/pull/2155))
- `3e90c4b22` Docker apps: never give out a host port that is already in use ([#2157](https://github.com/shukiv/jabali-panel/pull/2157))
- `063f8469a` Docker apps: status and domain stay right after a CLI start/stop or an edit ([#2158](https://github.com/shukiv/jabali-panel/pull/2158))
- `3cdfc3008` Python Apps: add sic (GH #2156) ([#2160](https://github.com/shukiv/jabali-panel/pull/2160))
- `a7f151d07` Docker apps: a refused domain edit keeps the app's domain; the CLI checks the name (GH #2158) ([#2161](https://github.com/shukiv/jabali-panel/pull/2161))
- `a1533c313` Docker apps: a removed Docker app domain takes its mail with it ([#2162](https://github.com/shukiv/jabali-panel/pull/2162))
- `d79a84ac0` Docker apps: a deleted app's recreated containers leave no anonymous volumes ([#2163](https://github.com/shukiv/jabali-panel/pull/2163))
- `df82ed080` API tokens follow act-as; Redis access refuses admin accounts (GH #2159) ([#2167](https://github.com/shukiv/jabali-panel/pull/2167))
- `b37c15f86` One panel clock: server timezone and admin date format for every time shown (GH #2164) ([#2168](https://github.com/shukiv/jabali-panel/pull/2168))
- `45bb8674c` Sign-in lands on the dashboard again, not a blank shell ([#2169](https://github.com/shukiv/jabali-panel/pull/2169))
- `7ade464eb` Tenants can list and delete their own Redis keys (GH #2165) ([#2170](https://github.com/shukiv/jabali-panel/pull/2170))
- `22b04e8cb` Panel SSL: the public DNS check no longer reads /etc/hosts (GH #2166) ([#2171](https://github.com/shukiv/jabali-panel/pull/2171))
- `2956895bb` Panel hostname change: /etc/hosts, config.toml and all three doors ([#2172](https://github.com/shukiv/jabali-panel/pull/2172))
- `1084a2fe7` GH #2165: Redis keys per call is a hosting package setting ([#2174](https://github.com/shukiv/jabali-panel/pull/2174))
- `23cc21879` GH #2166: with Let's Encrypt off, Panel SSL regenerates the self-signed cert ([#2175](https://github.com/shukiv/jabali-panel/pull/2175))
- `ac3aa612f` GH #2166: Panel SSL tab in SSL Manager ([#2176](https://github.com/shukiv/jabali-panel/pull/2176))
- `63cbf323a` GH #2166: the mail certificate follows the Let's Encrypt toggle ([#2177](https://github.com/shukiv/jabali-panel/pull/2177))
- `7094b76a6` AppArmor flip-mature: the soak gate reads the audit log and counts complain-mode ALLOWED ([#2178](https://github.com/shukiv/jabali-panel/pull/2178))
- `c9904c151` GH #2166: no mail certificate, and no Stalwart start, without the mail module ([#2181](https://github.com/shukiv/jabali-panel/pull/2181))
- `9bf0c9c65` Installer: Docker, Docker apps and PostgreSQL install when chosen; mail needs DNS ([#2183](https://github.com/shukiv/jabali-panel/pull/2183))
- `3281958a4` Fresh install: the panel's mail repair waits for the installer ([#2185](https://github.com/shukiv/jabali-panel/pull/2185))
- `3f30d18b1` Fresh install: start the cache-doctor timer after the panel's first boot ([#2186](https://github.com/shukiv/jabali-panel/pull/2186))
- `510d752e8` GH #2166: with Let's Encrypt off, Panel SSL shows the certificate in use ([#2187](https://github.com/shukiv/jabali-panel/pull/2187))
- `e860de823` Docs: install.sh --uninstall exists; say what it removes and what it keeps ([#2188](https://github.com/shukiv/jabali-panel/pull/2188))
- `cf535c3ce` Nginx: switch to allow proxy_pass to local / private addresses ([#2189](https://github.com/shukiv/jabali-panel/pull/2189))
- `feec1052e` Database users: one engine account, one panel row, in creates, imports and restores ([#2201](https://github.com/shukiv/jabali-panel/pull/2201))
- `dcb988815` HestiaCP import: a PostgreSQL dump is not restored into MariaDB ([#2202](https://github.com/shukiv/jabali-panel/pull/2202))
- `770585630` Bandwidth suspension leaves manual disables alone; docs for bandwidth limits and the CrowdSec blocklist ([#2191](https://github.com/shukiv/jabali-panel/pull/2191))
- `80c41429f` Domain statistics: daily traffic and visitors by country ([#2192](https://github.com/shukiv/jabali-panel/pull/2192))
- `38e590dd7` Bot blocking: per-domain "Block AI crawlers", a server-wide blocked user-agent list, admin rate limits ([#2193](https://github.com/shukiv/jabali-panel/pull/2193))
- `bbb70bada` Usernames with "-": the account can be deleted, and has database users and phpMyAdmin/Adminer ([#2197](https://github.com/shukiv/jabali-panel/pull/2197))
- `0b5d00f3a` Docker apps: baseline hardening for admin installs; icc off on the default bridge ([#2195](https://github.com/shukiv/jabali-panel/pull/2195))
- `ed11af263` CrowdSec: optional FireHOL blocklists and the admin's own lists on top of the community list ([#2194](https://github.com/shukiv/jabali-panel/pull/2194))
- `c54ada336` Docker apps: a generated password never starts with "-" ([#2196](https://github.com/shukiv/jabali-panel/pull/2196))
- `81c63fe5d` Docker apps: 16 catalog apps that could never start now install healthy ([#2199](https://github.com/shukiv/jabali-panel/pull/2199))
- `e9e51a4a7` Rocket.Chat: MongoDB 8.0, with a one-time copy of an older install's 6.0 database ([#2203](https://github.com/shukiv/jabali-panel/pull/2203))
- `9764b7f04` Kratos: its MariaDB session runs in UTC ([#2204](https://github.com/shukiv/jabali-panel/pull/2204))
- `016396201` Docker apps: a catalog entry can be retired; Bigcapital is ([#2205](https://github.com/shukiv/jabali-panel/pull/2205))
- `50a41cb09` Extra blocklists: whole networks in the agent's own nftables table, plus IPsum level 3 and Spamhaus DROP for IPv6 ([#2206](https://github.com/shukiv/jabali-panel/pull/2206))
- `a121fcddc` CI: secret scan of each PR's commits (gitleaks) ([#2207](https://github.com/shukiv/jabali-panel/pull/2207))
- `438d1974b` CI: fail a PR that adds a vulnerable dependency (OSV-Scanner) ([#2208](https://github.com/shukiv/jabali-panel/pull/2208))
- `b103f56a6` CI: static analysis with gosec and Semgrep, advisory ([#2209](https://github.com/shukiv/jabali-panel/pull/2209))
- `a706a649e` PHP security releases reach the box, and FPM then runs the patched PHP ([#2210](https://github.com/shukiv/jabali-panel/pull/2210))
- `6709a5426` AppArmor: every profile includes its /etc/apparmor.d/local file ([#2211](https://github.com/shukiv/jabali-panel/pull/2211))
- `dc495aa84` nginx: refuse a Host header that names another host than the request line ([#2213](https://github.com/shukiv/jabali-panel/pull/2213))
- `7acf9bc97` AppSec exclusions can name a CrowdSec rule (crowdsecurity/vpatch-…) ([#2214](https://github.com/shukiv/jabali-panel/pull/2214))
- `ad510d89f` WAF exclusions by path never follow a ".." segment out of their prefix ([#2215](https://github.com/shukiv/jabali-panel/pull/2215))
- `9750ada24` Vendor security updates install by themselves, and exposed services run them ([#2216](https://github.com/shukiv/jabali-panel/pull/2216))
- `6324fdad2` Hotfix releases: stable servers get a fix as a prebuilt release ([#2217](https://github.com/shukiv/jabali-panel/pull/2217))
- `17aceeb5e` Security advisories reach every server within the hour ([#2218](https://github.com/shukiv/jabali-panel/pull/2218))
- `6760caebe` Merge stable 51fd7fc25 into main's history ([#2219](https://github.com/shukiv/jabali-panel/pull/2219))
- `1367a2c9a` Security advisories apply themselves, even with self-update off ([#2220](https://github.com/shukiv/jabali-panel/pull/2220))
- `1242b55d6` PHP errors go to a log file, not to nginx: no 502 on noisy pages ([#2222](https://github.com/shukiv/jabali-panel/pull/2222))
- `46f73d214` Logs page: PHP Errors, a live view of a domain's PHP error log ([#2223](https://github.com/shukiv/jabali-panel/pull/2223))
- `ddb038f8b` Egress: an app's loopback port opens only for the account that owns it ([#2225](https://github.com/shukiv/jabali-panel/pull/2225))
- `05b8a50d2` Egress: only a Python app's own process answers on its port ([#2226](https://github.com/shukiv/jabali-panel/pull/2226))
- `252d6fc55` ADR-0175: Node.js apps on the Application Manager (accepted) ([#2227](https://github.com/shukiv/jabali-panel/pull/2227))
- `5a97e4851` Agent: an app command changes into its directory as the account ([#2228](https://github.com/shukiv/jabali-panel/pull/2228))
- `df2b574c1` Agent: a Python app's build runs in the owner's slice ([#2229](https://github.com/shukiv/jabali-panel/pull/2229))
- `e87d8f994` Docs: a Python app's build runs in the account's slice ([#2230](https://github.com/shukiv/jabali-panel/pull/2230))
- `e2620e5a8` Python apps: the env file is the same on every apply, so an app with several variables doesn't restart every minute ([#2231](https://github.com/shukiv/jabali-panel/pull/2231))
- `a0132ed6f` SSL: a domain waiting for proof of ownership says so, instead of offering a retry that can't help ([#2233](https://github.com/shukiv/jabali-panel/pull/2233))
- `35d7d468d` Updates: install only releases signed with the release key (ADR-0162) ([#2234](https://github.com/shukiv/jabali-panel/pull/2234))
- `1305de327` Updates: Automatic Updates saves each switch when you change it (GH #2221) ([#2235](https://github.com/shukiv/jabali-panel/pull/2235))
- `a4a91a69d` Egress: learning mode counts each new connection and lists it as allowed (GH #2224) ([#2236](https://github.com/shukiv/jabali-panel/pull/2236))
- `ae219af25` Repair Center: Delete orphans deletes them and lists any site left (GH #2237) ([#2239](https://github.com/shukiv/jabali-panel/pull/2239))
- `faa070d4b` Updates: the development channel streams main without the release signature (GH #2240) ([#2241](https://github.com/shukiv/jabali-panel/pull/2241))
- `113801c60` View as: the sidebar and the File Manager selection bar stay below the banner (GH #2243) ([#2247](https://github.com/shukiv/jabali-panel/pull/2247))
- `21b8d2661` API docs: pick a section from a list, search every endpoint, and jump works in the admin panel (GH #2244) ([#2249](https://github.com/shukiv/jabali-panel/pull/2249))
- `34e4923d5` Alerts: explanations fold to their title and stay as you left them (GH #2242) ([#2248](https://github.com/shukiv/jabali-panel/pull/2248))
- `2def5d2ce` Alerts: the rest of the panel's explanations fold too (GH #2242) ([#2250](https://github.com/shukiv/jabali-panel/pull/2250))
- `b3343c452` Alerts: an arrow at the end of the title folds and opens them (GH #2242) ([#2252](https://github.com/shukiv/jabali-panel/pull/2252))
- `672330205` API docs: the Personal API Tokens page is one card laid out like Notifications > Events (GH #2244) ([#2253](https://github.com/shukiv/jabali-panel/pull/2253))
- `39a001441` Backups: Cancel stops the backup, and a backup that failed stops showing as running (GH #2245) ([#2254](https://github.com/shukiv/jabali-panel/pull/2254))
- `62505cab2` Backups: an SFTP destination that is down fails in 30s, stall bounds follow the agent's limits, clearer 401 for the wrong token (GH #2245) ([#2255](https://github.com/shukiv/jabali-panel/pull/2255))
- `dba7be0b9` Backups: an SFTP destination stored as a bare URL gets the ssh timeouts too (GH #2245) ([#2256](https://github.com/shukiv/jabali-panel/pull/2256))
- `b783b3c26` Backups: an account's own schedule opens in Schedules with its type and interval, and saving it keeps them (GH #2246) ([#2257](https://github.com/shukiv/jabali-panel/pull/2257))
- `b7a309301` Backups: admins add an account's own schedule, admin schedules run hourly (GH #2246) ([#2258](https://github.com/shukiv/jabali-panel/pull/2258))
- `f763c95a4` API tokens: pin admin backups out of the backups scope (GH #2245) ([#2259](https://github.com/shukiv/jabali-panel/pull/2259))
- `af72ba1a5` Backups: every account schedule in the list says what it backs up, Full account too (GH #2246) ([#2260](https://github.com/shukiv/jabali-panel/pull/2260))
- `dc62527cb` Backups: Cancel answers once the backup has stopped, tenants can cancel their own (GH #2245) ([#2263](https://github.com/shukiv/jabali-panel/pull/2263))
- `cda44c76a` Pages: Logs, Cron Jobs, Databases and Migrations are laid out like Security and Backups (GH #2251) ([#2264](https://github.com/shukiv/jabali-panel/pull/2264))
- `ff571a3f2` Cache: the hourly check and the cache cleanup idle on a server with no cached WordPress site (GH #2261) ([#2265](https://github.com/shukiv/jabali-panel/pull/2265))
- `11c46a1b1` Pages: PHP Settings keeps its tabs in one card; Disk Usage, Python Apps, Mail, Notifications and Cache get page headings (GH #2251) ([#2268](https://github.com/shukiv/jabali-panel/pull/2268))
- `f8d64391f` Repair Center: Auto-Repair fixes docroot permissions, and a row it leaves says why (GH #2266) ([#2269](https://github.com/shukiv/jabali-panel/pull/2269))
- `5a24ed6cb` PHP Defense: disabling a rule sticks, Recent incidents pages and counts right, shows the PHP version, and can be cleared (GH #2262) ([#2270](https://github.com/shukiv/jabali-panel/pull/2270))
- `7bdc3198e` Firewall: a disabled firewall shows as disabled, so it can be enabled again from the page (GH #2271) ([#2272](https://github.com/shukiv/jabali-panel/pull/2272))
- `dd17d4f0a` Mail: a Can send as grant is kept only once the mail server takes it (GH #2267) ([#2274](https://github.com/shukiv/jabali-panel/pull/2274))
- `b48a6a7a3` Free hostname: a claim retried from the same server gets its label back ([#2275](https://github.com/shukiv/jabali-panel/pull/2275))
- `79e96322e` Free hostname: claim over IPv4, keep a claim on Back, check in once set up ([#2278](https://github.com/shukiv/jabali-panel/pull/2278))
- `72e62eaf5` Mail: the send-as list reaches the mail server after any mailbox change (GH #2267) ([#2279](https://github.com/shukiv/jabali-panel/pull/2279))
- `eab3178c9` PHP Defense: incidents from websites show the visitor's address, not 0.0.0.0 (GH #2262) ([#2281](https://github.com/shukiv/jabali-panel/pull/2281))
- `8a1360b6c` Free hostname: preview URLs get a real certificate ([#2280](https://github.com/shukiv/jabali-panel/pull/2280))
- `51e842968` SSL: a failed certbot run is reported as failed, not as the old certificate ([#2282](https://github.com/shukiv/jabali-panel/pull/2282))
- `6ffa1186a` Drupal installer: Composer and drush run on the domain's PHP ([#2283](https://github.com/shukiv/jabali-panel/pull/2283))
- `17b2320fd` Composer runs: users run Composer for a domain from the panel API (GH #2276) ([#2284](https://github.com/shukiv/jabali-panel/pull/2284))
- `7d06cd82c` Composer runs: a Composer tab on each domain, the Composer package switch, and the ssh scope for tokens (GH #2276) ([#2285](https://github.com/shukiv/jabali-panel/pull/2285))
- `9bab34d72` CrowdSec: count SSH login failures only from the SSH server itself ([#2287](https://github.com/shukiv/jabali-panel/pull/2287))
- `e4d13410e` SSH sandbox: an admin can let PHP Defense blocks from shell and cron PHP reach Incidents (ADR-0177) ([#2286](https://github.com/shukiv/jabali-panel/pull/2286))
- `eb1894cdf` Git deploy: connect a domain to a Git repository and list its branches through the API (GH #2277) ([#2291](https://github.com/shukiv/jabali-panel/pull/2291))
- `64e345dd1` Outbound address checks refuse more non-public ranges ([#2292](https://github.com/shukiv/jabali-panel/pull/2292))
- `d6cc3c95f` Migrations: the source host check refuses the same ranges as the panel's other outbound checks ([#2293](https://github.com/shukiv/jabali-panel/pull/2293))
- `e88d40058` Git deploy: deploy a domain's branch into releases, with deploy commands and rollback (GH #2277) ([#2294](https://github.com/shukiv/jabali-panel/pull/2294))
- `aba73bf56` Composer runs: a domain can name its project folder, shared by several domains (GH #2276) ([#2295](https://github.com/shukiv/jabali-panel/pull/2295))
- `f6f3d6f35` Git deploy: a push to the domain's branch deploys it, through a signed webhook (GH #2277) ([#2296](https://github.com/shukiv/jabali-panel/pull/2296))
- `8e2ce2fbd` Python apps: a deleted app's unit no longer keeps running on its port (GH #2289) ([#2297](https://github.com/shukiv/jabali-panel/pull/2297))
- `87104e89d` Python apps: deleting a domain deletes its Python apps (GH #2289) ([#2298](https://github.com/shukiv/jabali-panel/pull/2298))
- `a1e1e7d0c` Backups: the schedule drawer tests wait for the drawer's values ([#2299](https://github.com/shukiv/jabali-panel/pull/2299))
- `6ac1eba8e` Git deploy: a Git tab on the domain's page (GH #2277) ([#2301](https://github.com/shukiv/jabali-panel/pull/2301))
- `b111cbfff` Domains: changing a domain's owner deletes its Python apps (GH #2289) ([#2302](https://github.com/shukiv/jabali-panel/pull/2302))
- `e1f1f944d` Domains: changing a domain's owner unlinks another account's Docker app (GH #2289) ([#2304](https://github.com/shukiv/jabali-panel/pull/2304))
- `4892cd960` Backups: an account's schedules keep their times of day, like cron (GH #2300) ([#2305](https://github.com/shukiv/jabali-panel/pull/2305))
- `27d4c910b` Translations: Russian, Romanian and Portuguese strings from Weblate ([#2306](https://github.com/shukiv/jabali-panel/pull/2306))
- `29b395a05` Cron: an account whose plan includes SSH can schedule its own shell scripts (GH #2290) ([#2307](https://github.com/shukiv/jabali-panel/pull/2307))
- `167d61242` Backups: restore any domain's files and see every domain's DNS (GH #2303) ([#2309](https://github.com/shukiv/jabali-panel/pull/2309))
- `e9f41eef3` Docs: no internal codes in the published pages; password-reset-confirm slug ([#2308](https://github.com/shukiv/jabali-panel/pull/2308))
- `420d20137` Translations: Russian covers every string in the panel ([#2310](https://github.com/shukiv/jabali-panel/pull/2310))
- `e3b3fdac3` Git deploy: a web directory the repository doesn't have is created (GH #2277) ([#2312](https://github.com/shukiv/jabali-panel/pull/2312))
- `e48333b0f` Translations: Russian strings pass Weblate's checks ([#2313](https://github.com/shukiv/jabali-panel/pull/2313))
- `24802add3` Cron: the command help is a section you open, grouped by command type (GH #2290) ([#2311](https://github.com/shukiv/jabali-panel/pull/2311))
- `be4279f2c` i18n: Russian, Ukrainian and Arabic counts use their own plural forms ([#2314](https://github.com/shukiv/jabali-panel/pull/2314))
- `1a90a037a` i18n: Russian "from N IPs" in the AppSec card inflects with the count ([#2316](https://github.com/shukiv/jabali-panel/pull/2316))
- `98b35e5ec` Docs: Directory Privacy pages use a dash where it was lost ([#2315](https://github.com/shukiv/jabali-panel/pull/2315))
- `d41b882ab` Tests: the restore drawer test clicks a domain until antd takes it ([#2317](https://github.com/shukiv/jabali-panel/pull/2317))
- `5b66762cf` PHP: session upload progress is off in every PHP pool (CVE-2026-115560) ([#2321](https://github.com/shukiv/jabali-panel/pull/2321))
- `ea4d121be` Docs: Ubuntu 24.04 is a supported install target ([#2322](https://github.com/shukiv/jabali-panel/pull/2322))
- `335373a13` Tests: the server_names_hash update test reads each function before matching ([#2323](https://github.com/shukiv/jabali-panel/pull/2323))
- `2e1e40822` Timezones: the lists use current zone names, so India, Ukraine and 16 more can be saved (GH #2320) ([#2324](https://github.com/shukiv/jabali-panel/pull/2324))
- `ac170e9d4` Mail: an update keeps a newer Stalwart instead of downgrading it (GH #2318) ([#2325](https://github.com/shukiv/jabali-panel/pull/2325))
- `be10d3064` Backups: deleting or auto-removing an account's backup removes it from its own destination ([#2326](https://github.com/shukiv/jabali-panel/pull/2326))
- `bf0694a6f` Backups: a schedule at the plan's limit removes its own oldest backup instead of stopping (GH #2300) ([#2327](https://github.com/shukiv/jabali-panel/pull/2327))
- `13846c712` README: link the documentation, and list every CLI command ([#2330](https://github.com/shukiv/jabali-panel/pull/2330))
- `f43cb4a14` AppSec: rule exclusions by name match paths the way rule-id exclusions do ([#2332](https://github.com/shukiv/jabali-panel/pull/2332))
- `5f2a7c48a` Free hostname: the verification code mail carries a Date and a Message-ID (GH #2319) ([#2333](https://github.com/shukiv/jabali-panel/pull/2333))
- `1408badbc` Free hostname: the verification code mail says who asked for it (GH #2319) ([#2334](https://github.com/shukiv/jabali-panel/pull/2334))
- `46076c5bc` Free hostname: the verification code mail names no domain in its text (GH #2319) ([#2335](https://github.com/shukiv/jabali-panel/pull/2335))
- `565b1d1dd` Changelog: one entry per move of stable, from the October cut on ([#2336](https://github.com/shukiv/jabali-panel/pull/2336))
- `8e92d7cb7` Free hostname: the retired 6to4 relay block gets no hostname ([#2337](https://github.com/shukiv/jabali-panel/pull/2337))
- `ceb56962e` deps: monthly dependency bumps, November 2026 (GH #2338) ([#2340](https://github.com/shukiv/jabali-panel/pull/2340))
- `58d5ed806` deps: panel-ui on React 19 (GH #2338) ([#2341](https://github.com/shukiv/jabali-panel/pull/2341))
- `52b250eea` Root terminal: connects on hosts in AppArmor enforce mode, and shows an error when it can't ([#2343](https://github.com/shukiv/jabali-panel/pull/2343))
- `6334cfc8a` deps: Go 1.26.10 (GH #2338) ([#2344](https://github.com/shukiv/jabali-panel/pull/2344))
- `fd601a7b2` chore(docker-apps): monthly catalog version bumps, November 2026 ([#2345](https://github.com/shukiv/jabali-panel/pull/2345))
- `db6d0f4da` deps: Bulwark webmail 1.19.1 (GH #2338) ([#2346](https://github.com/shukiv/jabali-panel/pull/2346))

#2210 and #2211 are listed because #2219 joined the hotfix line to main's history. They shipped to stable in the Oct 21 hotfix, not in this cut.

Stable releases are signed from this cut on. Servers on `51fd7fc25` take this one without checking a signature, because their build predates the key. After it, every move of `stable` needs a signature.

What servers do on the first update with it:

- Migration 000332 turns security auto-apply on, on every server. Hourly signed advisory checks start, and servers apply listed fixes and run `jabali update` on their own.
- Migration 000335 deletes duplicate PHP Defense incidents and keeps the first of each. A down migration does not bring them back.
- Migrations 000311, 000317, 000318 and 000340 fill new columns on existing rows: domains and aliases marked ownership `verified`, packages `website_sends_email = 1`, mailboxes `password_changed_at`, composer runs `work_dir`.
- Vendor security updates cover more sources, and nginx, pdns, pdns-recursor and webmail restart once wherever they still run a replaced library.
- PHP Defense is rebuilt once and every `jabali-fpm@` reloads. `session.upload_progress` goes off in every PHP pool.
- Webmail downloads Bulwark 1.19.1 (60 MB), swaps it in and restarts once.
- AIDE tamper alerts may fire after the update.
- Servers whose wildcard renewal was failing without saying so start logging "acme shared certs: issue failed".
- Extra blocklists move to the agent's own nftables table. Old CrowdSec decisions from those lists expire within 48 hours.
- Rocket.Chat installs need an admin to press Update once.

## 2026-10-21 — hotfix: `51fd7fc25`

`stable` moved from `7715b0dc5` to `51fd7fc25`: 2 changes.

No migrations.

- `21cb1f638` PHP security releases reach the box, and FPM then runs the patched PHP
- `51fd7fc25` AppArmor: every profile includes its /etc/apparmor.d/local file (copied from `e88a3a5ee`)

Both changes are copies of fixes merged to main as [#2210](https://github.com/shukiv/jabali-panel/pull/2210) and [#2211](https://github.com/shukiv/jabali-panel/pull/2211).

## 2026-10-01 — monthly cut: `7715b0dc5`

`stable` moved from `075419db9` to `7715b0dc5`: 184 changes.

Migrations 000299–000308 (10). Changing rows: 000300, 000307.

- `28816ca1e` docs(nginx): correct the redosNestedQuantRE comment — PCRE match_limit is the backstop — GH #1624 ([#1742](https://github.com/shukiv/jabali-panel/pull/1742))
- `46cf5a3cd` harden(nginx): close proxy_pass target + location-path directive injection — GH #1624 ([#1743](https://github.com/shukiv/jabali-panel/pull/1743))
- `19af74644` refactor(dbops): route account + application db-user/role teardown through a shared DropDatabaseUserHost (JAB-275 AC6) ([#1744](https://github.com/shukiv/jabali-panel/pull/1744))
- `8abf204c1` fix(nginx-rules): scroll the freshly added rule's field into view — GH #1624 ([#1745](https://github.com/shukiv/jabali-panel/pull/1745))
- `81e58b282` feat(ssl): make CLI `ssl enable` idempotent on a valid issued certificate (JAB-356 AC3) ([#1746](https://github.com/shukiv/jabali-panel/pull/1746))
- `381fcd638` refactor(ssl): guard the HTTP TLS doors — protected-domain disable refusal + operator-lineage enable no-op (JAB-356 AC1+AC2) ([#1741](https://github.com/shukiv/jabali-panel/pull/1741))
- `f97afea01` fix(nav): align tenant sidebar collapsible section headers with group headers — GH #1626 ([#1747](https://github.com/shukiv/jabali-panel/pull/1747))
- `fc739c453` feat(packages): add a webmail entitlement to Hosting Packages (default ON) — GH #1628 ([#1748](https://github.com/shukiv/jabali-panel/pull/1748))
- `72bbbb998` feat(ssl): make CLI `ssl disable` idempotent when TLS is already off (JAB-356 AC4 disable-side) ([#1749](https://github.com/shukiv/jabali-panel/pull/1749))
- `1e1a74448` feat(ssl): make HTTP disableSSL idempotent when TLS is already off (JAB-356 AC4 disable-side, meaningful half) ([#1750](https://github.com/shukiv/jabali-panel/pull/1750))
- `8e6100f6a` fix(nav): pull tenant sidebar Tools/Account child items left to match group children — GH #1626 ([#1751](https://github.com/shukiv/jabali-panel/pull/1751))
- `e2eca1319` fix(backups): default the admin backup Compression select to Auto — GH #1646 ([#1753](https://github.com/shukiv/jabali-panel/pull/1753))
- `ceae18d51` feat(server-status): stale-serve last-good slices + per-slice cache metrics (JAB-373 AC5+AC7) ([#1755](https://github.com/shukiv/jabali-panel/pull/1755))
- `95867b873` feat(webmail): AND the hosting-package webmail entitlement into the mail-vhost reconciler — GH #1628 (slice 2) ([#1757](https://github.com/shukiv/jabali-panel/pull/1757))
- `b60c78be4` feat(dashboard): load recent mailboxes via one /me/mailboxes request, not a per-domain fan-out (JAB-370 Recent projection) ([#1756](https://github.com/shukiv/jabali-panel/pull/1756))
- `e886006ac` feat(mail): load mailbox group memberships via one owner-scoped request, not a per-domain fan-out (JAB-370 Selection projection) ([#1758](https://github.com/shukiv/jabali-panel/pull/1758))
- `a97d3f1bc` feat(mail): load mailbox autoresponders via one owner-scoped request, not a per-domain fan-out (JAB-370 Selection projection) ([#1759](https://github.com/shukiv/jabali-panel/pull/1759))
- `379e0a60d` feat(webmail): retire the per-user webmail toggle; gate webmail on the hosting package + per-domain flag — GH #1628 (slice 3) ([#1760](https://github.com/shukiv/jabali-panel/pull/1760))
- `bc12ea529` feat(webmail): tenant per-domain webmail Settings tab — GH #1628 (slice 4) ([#1761](https://github.com/shukiv/jabali-panel/pull/1761))
- `98933726e` JAB-279 back-half: CLI `domain create` shared-cert auto-attach + one shared SAN matcher ([#1752](https://github.com/shukiv/jabali-panel/pull/1752))
- `fbf2369c1` feat(domains): apply domain-config writes atomically on both doors — JAB-318 AC4 ([#1762](https://github.com/shukiv/jabali-panel/pull/1762))
- `d4eca2dec` feat(mail): add optional mail_hostname setting + one shared resolver (JAB-390 foundation) ([#1754](https://github.com/shukiv/jabali-panel/pull/1754))
- `1ee70b5e1` refactor(webmail): stop writing the retired users.webmail_enabled column — GH #1628 follow-up ([#1763](https://github.com/shukiv/jabali-panel/pull/1763))
- `cd0cb8e57` docs(adr): revise ADR-0168 to adopt Variant B — central authoritative DNS + API push — GH #1632
- `3ec146c0e` fix(cron): populate tenant cron Edit form on open — GH #1686 ([#1767](https://github.com/shukiv/jabali-panel/pull/1767))
- `0381126b4` feat(ftp): one shared effective-access projection for both FTP sync sites — JAB-276 ([#1768](https://github.com/shukiv/jabali-panel/pull/1768))
- `e2ff562f0` fix(cron): make the admin cron drawer target-aware and show command restrictions — GH #1686 ([#1769](https://github.com/shukiv/jabali-panel/pull/1769))
- `32e5c6785` fix(ftp): land isolated FTP subaccounts in /data, not the empty jail root — GH #1720 ([#1770](https://github.com/shukiv/jabali-panel/pull/1770))
- `9460e31fe` refactor(db-console): extract engine dispatch into shared dbconsoleops leaf — JAB-348 AC3 ([#1771](https://github.com/shukiv/jabali-panel/pull/1771))
- `bd3716b5c` feat(ftp): immediate sshd sync on suspend/unsuspend/teardown — JAB-276 AC4/AC5 ([#1772](https://github.com/shukiv/jabali-panel/pull/1772))
- `05c89f9e5` fix(db): relieve the server_settings row-size ceiling in migration 301 + self-heal stuck hosts — GH #1766 ([#1775](https://github.com/shukiv/jabali-panel/pull/1775))
- `5cd511344` fix(docker): let a tenant reinstall a docker app under a name they deleted — GH #1776 ([#1777](https://github.com/shukiv/jabali-panel/pull/1777))
- `a7b13be3e` fix(security): converge jabali-webmail out of the broad `jabali` group on every update — JAB-357 AC2/AC5 ([#1774](https://github.com/shukiv/jabali-panel/pull/1774))
- `7d464881f` ci(db): gate PRs and releases on applying the full migration chain to a real MariaDB — GH #1766 / #1773 ([#1778](https://github.com/shukiv/jabali-panel/pull/1778))
- `bbcc5d39c` fix(update): keep /usr/sbin on PATH so `jabali update` can't abort before the binary swap — GH #1773 ([#1779](https://github.com/shukiv/jabali-panel/pull/1779))
- `ad27b43c1` fix(php): show the real inherited default for error_reporting and timezone — GH #1705 ([#1783](https://github.com/shukiv/jabali-panel/pull/1783))
- `c49140d8d` fix(backups): count admin Backups badge by runs + manual, not per-account jobs — GH #1784 ([#1786](https://github.com/shukiv/jabali-panel/pull/1786))
- `3deadda9f` refactor(db-console): extract SSO redirect construction into the shared dbconsoleops leaf — JAB-348 AC1/AC3 ([#1787](https://github.com/shukiv/jabali-panel/pull/1787))
- `d8109a7dd` fix(domains): block cross-tenant DNS subdomain hijack on domain claim — GH #1789 ([#1791](https://github.com/shukiv/jabali-panel/pull/1791))
- `d0796b05a` fix(docker): run the GH #1625 alias-collision guard on the tenant docker-install door — GH #1789 follow-up ([#1792](https://github.com/shukiv/jabali-panel/pull/1792))
- `2e1264d8b` feat(db-console): audit CLI SSO issuance via the shared token-hash-prefix leaf — JAB-348 AC5 ([#1788](https://github.com/shukiv/jabali-panel/pull/1788))
- `02ef84de5` fix(docker): reject non-FQDN domains before they reach the compose renderer — GH #1790 ([#1793](https://github.com/shukiv/jabali-panel/pull/1793))
- `88355e04b` test(db-console): door-level regression for the unified SSO redirect + guards — JAB-348 AC4 seed ([#1794](https://github.com/shukiv/jabali-panel/pull/1794))
- `4dc0aa20d` fix(mail): self-heal the Stalwart Principal in forwarder.apply — GH #1795 ([#1799](https://github.com/shukiv/jabali-panel/pull/1799))
- `bfa6a044a` feat(appsec): per-host detection-only mode for AppSec — GH #1641 ([#1797](https://github.com/shukiv/jabali-panel/pull/1797))
- `da662bdf4` refactor(ftp): route both sshd_sync dispatch sites through one shared renderer — JAB-276 AC3 ([#1800](https://github.com/shukiv/jabali-panel/pull/1800))
- `ab524d908` fix(ftp): make the admin FTP access-update database-first + cancellation-safe — JAB-276 AC2 ([#1803](https://github.com/shukiv/jabali-panel/pull/1803))
- `e728db367` fix(appsec): make `exclusion rm` fail loudly on an unknown id — GH #1641 follow-up ([#1801](https://github.com/shukiv/jabali-panel/pull/1801))
- `de26c9652` feat(mail): one shared forwarder-convergence path; wire cPanel/backup restore — GH #1795 follow-up ([#1802](https://github.com/shukiv/jabali-panel/pull/1802))
- `2cb391848` fix(mail): cPanel external-forwarder import — NULL local_part + split multi-target lines — GH #1795 follow-up ([#1805](https://github.com/shukiv/jabali-panel/pull/1805))
- `a8c4e5d1e` fix(api): clamp an over-max page_size to the endpoint max, not the default — GH #1796 ([#1809](https://github.com/shukiv/jabali-panel/pull/1809))
- `4196ba1cd` feat(agent): bind admin_root to the connecting peer (SO_PEERCRED) — JAB-357 AC4 ([#1806](https://github.com/shukiv/jabali-panel/pull/1806))
- `943af2a02` fix(ssl): confirm a DNS-01 cert after a panel→agent read timeout instead of backing off — JAB-407 ([#1807](https://github.com/shukiv/jabali-panel/pull/1807))
- `cf4ba5f1d` fix(nav): remove the gray band behind expanded tenant sidebar sections — GH #1626 ([#1811](https://github.com/shukiv/jabali-panel/pull/1811))
- `618259799` feat(domains): per-domain subdomain delegation — owner-consented cross-tenant subdomains — GH #1812 ([#1814](https://github.com/shukiv/jabali-panel/pull/1814))
- `14715b9e2` fix(mail): surface a failed forwarder.apply instead of reporting success — GH #1795 ([#1819](https://github.com/shukiv/jabali-panel/pull/1819))
- `f423ed0ab` fix(ssl): confirm a shared wildcard cert after a panel→agent read timeout instead of backing off — JAB-407 follow-up ([#1813](https://github.com/shukiv/jabali-panel/pull/1813))
- `405d86196` feat(reconciler): coalescing typed dirty set for out-of-band scheduling (JAB-369) ([#1764](https://github.com/shukiv/jabali-panel/pull/1764))
- `868742d61` refactor(db-console): one issuance leaf owns mint→prefix→redirect for all four SSO doors — JAB-348 AC1/AC2 ([#1821](https://github.com/shukiv/jabali-panel/pull/1821))
- `e5f4bc44f` fix(mail): resolve group@domain recipients — add mail-group expansion to the queryRecipient converger — GH #1818 ([#1822](https://github.com/shukiv/jabali-panel/pull/1822))
- `0813c9ae9` fix(db-console): audit phpMyAdmin issuance failures with the canonical outcome taxonomy — JAB-348 AC5 ([#1823](https://github.com/shukiv/jabali-panel/pull/1823))
- `a405ac088` feat(server-status): surface stale-serve slices on the Server Status page + document the cache in ADR-0065 — JAB-373 ([#1825](https://github.com/shukiv/jabali-panel/pull/1825))
- `bcc3ac7e3` test(ftp): lock admin/tenant access-update transcript parity — JAB-276 AC1 ([#1824](https://github.com/shukiv/jabali-panel/pull/1824))
- `8a07d19b1` fix(domains): enforce the protected-TLS invariant on the CLI ssl-mode door + pin the HTTP/CLI config parity matrix — JAB-318 AC3/AC5 ([#1826](https://github.com/shukiv/jabali-panel/pull/1826))
- `051905e03` test(db-console): pin the DB-Console SSO adapter contract matrix — JAB-348 AC4 ([#1827](https://github.com/shukiv/jabali-panel/pull/1827))
- `bc69f90d0` feat(egress): per-package outbound SSH + ICMP allowances for the M34 firewall — GH #1798 ([#1828](https://github.com/shukiv/jabali-panel/pull/1828))
- `2df9d9ef2` follow-ups: unify the privileged Adminer SSO door onto the issuance leaf + correct the CLI --ssl-mode error message — JAB-348 / JAB-318 ([#1829](https://github.com/shukiv/jabali-panel/pull/1829))
- `172faac2a` refactor(domains): one shared domainops FQDN gate for every create door — JAB-279 AC2/AC6 ([#1830](https://github.com/shukiv/jabali-panel/pull/1830))
- `07460b29b` GH #1795 deliver external forwards + autoresponders via the standard Sieve store ([#1831](https://github.com/shukiv/jabali-panel/pull/1831))
- `66e619e43` fix(cron): surface structured validation codes + unify the error-message map — GH #1686 item 5 ([#1832](https://github.com/shukiv/jabali-panel/pull/1832))
- `43c17724a` refactor(db-console): drive the tenant SSO doors through the AC4 contract matrix — JAB-348 ([#1837](https://github.com/shukiv/jabali-panel/pull/1837))
- `930ddda77` GH #1795 adopt an externally-set (webmail) vacation reply into the composite
- `2c0adacb1` refactor(db-console): collapse the privileged door's duplicate mint interfaces onto the dbconsoleops leaf — JAB-348 ([#1839](https://github.com/shukiv/jabali-panel/pull/1839))
- `c2037d524` feat(cron): admins can edit a tenant's cron job — GH #1686 item 2 ([#1840](https://github.com/shukiv/jabali-panel/pull/1840))
- `117974997` refactor(db-console): give `jabali db sso` an injection seam and drive it through the AC4 contract matrix — JAB-348 ([#1841](https://github.com/shukiv/jabali-panel/pull/1841))
- `2cecde6a8` fix(cron): a root cron job must be owned by an admin — found in GH #1686 ([#1842](https://github.com/shukiv/jabali-panel/pull/1842))
- `f32ad3f38` refactor(ftp): route admin and tenant access-update + delete through one FTP Account Lifecycle Module — JAB-276 ([#1843](https://github.com/shukiv/jabali-panel/pull/1843))
- `c419e0948` fix(ftp): a deleted FTP account could reappear after a disconnect; finish the FTP Account Lifecycle Module — JAB-276 ([#1844](https://github.com/shukiv/jabali-panel/pull/1844))
- `d66c01656` Deliver distribution mail groups to their members as Stalwart mailing lists — GH #1818 / GH #1834 ([#1845](https://github.com/shukiv/jabali-panel/pull/1845))
- `64902c3e9` refactor(domains): one reverse-proxy port reservation + persist step for every create door; fix a port leak on client disconnect — JAB-279 ([#1846](https://github.com/shukiv/jabali-panel/pull/1846))
- `6bde4c06b` fix(mail): the per-domain mailbox list no longer selects password hashes or SSO ciphertext — JAB-370 AC4 ([#1847](https://github.com/shukiv/jabali-panel/pull/1847))
- `b8616d23b` fix(mail): deleting a domain's mail or a mailbox refreshes every mail inventory view — JAB-370 AC7 ([#1848](https://github.com/shukiv/jabali-panel/pull/1848))
- `52fe8c4fa` refactor(domains): one shared-certificate auto-attach step for every create door — JAB-279 AC1/AC6 ([#1849](https://github.com/shukiv/jabali-panel/pull/1849))
- `b742191b5` test(mail): characterize both Mail Inventory adapters — JAB-370 AC8 ([#1850](https://github.com/shukiv/jabali-panel/pull/1850))
- `859eeb5ea` refactor(domains): one service-matrix and mail-posture step for every create door — JAB-279 AC1/AC2 ([#1851](https://github.com/shukiv/jabali-panel/pull/1851))
- `128fadf3c` fix(domains): a domain delete never strands its reverse-proxy port — JAB-279 AC4 ([#1852](https://github.com/shukiv/jabali-panel/pull/1852))
- `c668fa0dd` refactor(domains): one package domain-quota check for every create door — JAB-279 AC1/AC2 ([#1853](https://github.com/shukiv/jabali-panel/pull/1853))
- `66b51580c` fix(domains): the preview-slug collision check sees every preview-enabled domain — JAB-279 ([#1854](https://github.com/shukiv/jabali-panel/pull/1854))
- `92956bab6` fix(domains): an explicit ssl_mode self or none wins over the create-time shared-cert attach — JAB-279 ([#1855](https://github.com/shukiv/jabali-panel/pull/1855))
- `4c86b0d60` fix(domains): the REST domain delete logs a stranded reverse-proxy port — JAB-279 AC4 ([#1856](https://github.com/shukiv/jabali-panel/pull/1856))
- `8a58e3272` refactor(domains): the cross-tenant name guards live in the domain module — JAB-279 AC1 ([#1857](https://github.com/shukiv/jabali-panel/pull/1857))
- `c1841db49` refactor(domains): one domainops.Create entrypoint behind the REST create door — JAB-279 AC1 ([#1858](https://github.com/shukiv/jabali-panel/pull/1858))
- `028b84161` refactor(domains): jabali domain create runs the domainops.Create entrypoint — JAB-279 AC1/AC2 ([#1859](https://github.com/shukiv/jabali-panel/pull/1859))
- `7c002d05d` refactor(dbconsole): one dbconsoleops.Issue entrypoint for every DB-console SSO door — JAB-348 AC1/AC2 ([#1862](https://github.com/shukiv/jabali-panel/pull/1862))
- `f4181ba62` refactor(files): one Upload Intake module behind the File Manager upload routes — JAB-365 AC1 ([#1863](https://github.com/shukiv/jabali-panel/pull/1863))
- `be9182b19` feat(cli): jabali files upload stages through the Upload Intake module — JAB-365 AC2/AC3 ([#1864](https://github.com/shukiv/jabali-panel/pull/1864))
- `6eab408e0` Package egress toggles and tenant subdomain-delegation switch — GH #1798, GH #1812 ([#1860](https://github.com/shukiv/jabali-panel/pull/1860))
- `962c9b845` Scope the phpMyAdmin and Adminer shadow users to the tenant's own databases (security) ([#1861](https://github.com/shukiv/jabali-panel/pull/1861))
- `d3307b934` refactor(domains): domain delete moves into the domain lifecycle module — JAB-279 ([#1865](https://github.com/shukiv/jabali-panel/pull/1865))
- `6f85425ec` fix(security): a system restore never adds members to the panel's privileged groups — JAB-357 ([#1866](https://github.com/shukiv/jabali-panel/pull/1866))
- `455d0d906` test(security): socket identity matrix on a live host, and a group guard for every identity — JAB-357 ([#1867](https://github.com/shukiv/jabali-panel/pull/1867))
- `eca054616` feat(reconciler): run modes, one apply ledger and a per-run report — JAB-369 ([#1868](https://github.com/shukiv/jabali-panel/pull/1868))
- `4c251fd36` feat(reconciler): a steady tick sends no projection the Agent already has — JAB-369 ([#1869](https://github.com/shukiv/jabali-panel/pull/1869))
- `a4f8ece4c` test(reconciler): the planner's phase dependency graph, enforced — JAB-369 ([#1870](https://github.com/shukiv/jabali-panel/pull/1870))
- `dc88f4c84` perf(reconciler): a tick reads each global row once, however many domains — JAB-369 ([#1872](https://github.com/shukiv/jabali-panel/pull/1872))
- `c0d0da5bc` fix(mail): mailbox sharing sends the mail capability; domain deletes leave no Stalwart leftovers ([#1871](https://github.com/shukiv/jabali-panel/pull/1871))
- `7dcabf3a6` feat(mail): webmail URL and Panel SSL follow the applied mail hostname — JAB-390 ([#1876](https://github.com/shukiv/jabali-panel/pull/1876))
- `a03f7d68f` fix(mail): a renewed panel mail cert reaches IMAPS/SMTPS without a manual restart ([#1877](https://github.com/shukiv/jabali-panel/pull/1877))
- `bdb8f0257` fix(migrations): the daily reaper removes orphaned source credentials and can clean staging ([#1878](https://github.com/shukiv/jabali-panel/pull/1878))
- `27099d6b1` feat(security): `jabali secrets rotate kratos` replaces the exposed Kratos secrets — JAB-357 ([#1879](https://github.com/shukiv/jabali-panel/pull/1879))
- `a14ce8072` fix(mail): panel mail cert renewals deploy whatever the lineage is named, and replace the old Stalwart entry — JAB-389/390 ([#1880](https://github.com/shukiv/jabali-panel/pull/1880))
- `3b7e4325e` feat(mail): install.sh renders the applied panel mail hostname, not a derived one — JAB-390 ([#1881](https://github.com/shukiv/jabali-panel/pull/1881))
- `1b58312d1` feat(mail): webmail vhosts follow the panel mail hostname, not a derived one — JAB-390 ([#1882](https://github.com/shukiv/jabali-panel/pull/1882))
- `0dece69fc` feat(mail): agent verb points Bulwark's JMAP URL at the panel mail hostname — JAB-390 ([#1883](https://github.com/shukiv/jabali-panel/pull/1883))
- `5a2589e7b` fix(security): a tenant forwarder warning no longer carries the agent error ([#1884](https://github.com/shukiv/jabali-panel/pull/1884))
- `7680705d3` fix(agent): user.slice.remove reports a unit file it could not remove ([#1885](https://github.com/shukiv/jabali-panel/pull/1885))
- `51d85fcba` fix(security): `jabali user delete` removes the Linux account before exiting ([#1875](https://github.com/shukiv/jabali-panel/pull/1875))
- `b1b895456` fix(mail): mailbox shares reach Stalwart, same account only ([#1873](https://github.com/shukiv/jabali-panel/pull/1873))
- `b12f3bfaa` fix(egress): ping works from the SSH shell on packages that allow it — GH #1798 ([#1874](https://github.com/shukiv/jabali-panel/pull/1874))
- `bed072a4e` feat(mail): switch the shared panel mail hostname — JAB-390 ([#1887](https://github.com/shukiv/jabali-panel/pull/1887))
- `da38685b1` fix(mail): a renamed panel keeps mail on the name its certificate serves — JAB-389/390 ([#1892](https://github.com/shukiv/jabali-panel/pull/1892))
- `364dc058d` fix(secrets): every rotate command records its audit event — JAB-357 ([#1893](https://github.com/shukiv/jabali-panel/pull/1893))
- `2817122d6` fix(agent): the nspawn pin accepts usernames with `_`; bot-challenge opt-in rule pinned ([#1889](https://github.com/shukiv/jabali-panel/pull/1889))
- `d1d69d980` fix(mail): share and forwarder toasts show the API's reason, not its error code ([#1890](https://github.com/shukiv/jabali-panel/pull/1890))
- `271a9919d` fix(egress): a tenant's SSH shell goes through its egress firewall ([#1891](https://github.com/shukiv/jabali-panel/pull/1891))
- `dd7fcfe99` fix(security): a MariaDB database grant no longer covers a sibling tenant's database ([#1886](https://github.com/shukiv/jabali-panel/pull/1886))
- `dc593a590` fix(security): a tenant's Postgres role can no longer connect to other tenants' databases ([#1888](https://github.com/shukiv/jabali-panel/pull/1888))
- `05ee52ee1` fix(domains): the panel hostname and mail.<hostname> are never a tenant's — JAB-390 ([#1894](https://github.com/shukiv/jabali-panel/pull/1894))
- `257323f39` fix(migrations): an auto-detected destination domain runs the tenant create rules ([#1895](https://github.com/shukiv/jabali-panel/pull/1895))
- `7a19fc029` docs(adr): record the shipped mail hostname lifecycle and its decisions — JAB-390 ([#1896](https://github.com/shukiv/jabali-panel/pull/1896))
- `75a87bc15` fix(migrations): cancelling or destroying a job wipes its source credentials — JAB-357 ([#1900](https://github.com/shukiv/jabali-panel/pull/1900))
- `9e6bdabc9` fix(security): every hosting user is behind the egress firewall; the soak ends ([#1897](https://github.com/shukiv/jabali-panel/pull/1897))
- `1510f09c5` fix(cli): jabali db backup/restore work on Postgres databases and on any dump path ([#1899](https://github.com/shukiv/jabali-panel/pull/1899))
- `015da2381` fix(php-settings): the domain PHP settings show the real default, not "Use pool default" ([#1901](https://github.com/shukiv/jabali-panel/pull/1901))
- `cd5770284` fix(docker-apps): every env value reaches the container exactly as typed ([#1902](https://github.com/shukiv/jabali-panel/pull/1902))
- `8d83fd51c` fix(mail): /webmail follows a mail hostname switchover at once — JAB-390 ([#1904](https://github.com/shukiv/jabali-panel/pull/1904))
- `962c39b5c` feat(mail): Settings → Email lists the DNS records a new mail hostname needs — JAB-390 ([#1905](https://github.com/shukiv/jabali-panel/pull/1905))
- `8931777bb` docs(security): the admin password and 2FA reset steps after rotating Kratos — JAB-357 ([#1907](https://github.com/shukiv/jabali-panel/pull/1907))
- `e06368c5b` fix(mail): a switchover checks the served certificate and cleans up the old custom lineage — JAB-408 ([#1909](https://github.com/shukiv/jabali-panel/pull/1909))
- `e462aec14` fix(apps): Flarum forums stop being blocked by the WAF — GH #1650 ([#1908](https://github.com/shukiv/jabali-panel/pull/1908))
- `149ed8f02` chore(docker-apps): immich 3.2.2, with the ML image matched to the server ([#1906](https://github.com/shukiv/jabali-panel/pull/1906))
- `d165d3335` fix(docker-apps): pin a tenant compose's project, networks and service set — GH #1903 ([#1911](https://github.com/shukiv/jabali-panel/pull/1911))
- `6ccc01366` fix(docker-apps): every tenant bring-up runs the tenant compose gate — GH #1903 ([#1913](https://github.com/shukiv/jabali-panel/pull/1913))
- `c60eccbed` fix(backups): a restored domain passes the checks its create door runs — GH #1898 ([#1912](https://github.com/shukiv/jabali-panel/pull/1912))
- `03036b6bc` feat(security): WAF exclusions tab — AppSec FP triage and live CRS exclusions — GH #1649 ([#1921](https://github.com/shukiv/jabali-panel/pull/1921))
- `a8eae06c8` docs: the agent's socket checks and verbs, and the panel mail certificate runbook ([#1922](https://github.com/shukiv/jabali-panel/pull/1922))
- `4e6101359` feat(mail): each mail domain gets a read-only directory of its mailboxes — GH #1637 ([#1926](https://github.com/shukiv/jabali-panel/pull/1926))
- `43d313b9c` fix(domains): deleting a domain removes the box's recursor forward for it ([#1924](https://github.com/shukiv/jabali-panel/pull/1924))
- `411b3c234` fix(mail): an old password or a disabled mailbox no longer keeps webmail access ([#1925](https://github.com/shukiv/jabali-panel/pull/1925))
- `21c9984bd` fix(mail): a suspended user's mailboxes stop signing in and keep their mail ([#1927](https://github.com/shukiv/jabali-panel/pull/1927))
- `36e0f3dbe` fix(cron): a cron job can run WP-CLI on a chosen PHP version ([#1928](https://github.com/shukiv/jabali-panel/pull/1928))
- `bfe1daf86` fix(api): the OpenAPI spec documents only routes that exist ([#1929](https://github.com/shukiv/jabali-panel/pull/1929))
- `3af8702c0` docs(api): the OpenAPI spec documents every route and passes an OpenAPI validator ([#1930](https://github.com/shukiv/jabali-panel/pull/1930))
- `5f4af50cf` docs: platform and admin pages name the units, sockets and endpoints a box really has ([#1932](https://github.com/shukiv/jabali-panel/pull/1932))
- `091503109` fix(cli): jabali service action refuses stop and disable on the same six units as the admin API ([#1934](https://github.com/shukiv/jabali-panel/pull/1934))
- `09848e487` docs: every jabali command the docs name exists, with a test that keeps it so ([#1933](https://github.com/shukiv/jabali-panel/pull/1933))
- `76ac59757` fix(mail): a mailbox password set through the API needs 8+ characters ([#1931](https://github.com/shukiv/jabali-panel/pull/1931))
- `bb737c2c6` docs(notifications): the event catalog, routing and channel pages describe the real dispatcher ([#1935](https://github.com/shukiv/jabali-panel/pull/1935))
- `9505924fc` fix(mail): outbound throttles reach Stalwart, written by the panel with its own admin token ([#1936](https://github.com/shukiv/jabali-panel/pull/1936))
- `3b4e6f85c` fix(mail): DMARC, TLS and abuse reports reach the deliverability page ([#1937](https://github.com/shukiv/jabali-panel/pull/1937))
- `fbbdf874e` fix(mail): a new mailbox no longer signs in to the account that once had its address as an alias ([#1941](https://github.com/shukiv/jabali-panel/pull/1941))
- `e46e8a434` fix(mail): a refused mailbox create leaves the address's alias on its account ([#1942](https://github.com/shukiv/jabali-panel/pull/1942))
- `6d5ac6633` fix(users): creating an admin works again — GH #1938 ([#1943](https://github.com/shukiv/jabali-panel/pull/1943))
- `2b42db801` fix(mail): the API and CLI no longer create a shared mailbox that takes no mail — GH #1914 ([#1944](https://github.com/shukiv/jabali-panel/pull/1944))
- `42d890af2` feat(mail): the disclaimer is set on the mail domain's Settings tab — GH #1915 ([#1945](https://github.com/shukiv/jabali-panel/pull/1945))
- `c903a302d` fix(dns): a box with the DNS module off stops pushing zones and recursor forwards every minute — GH #1820 ([#1946](https://github.com/shukiv/jabali-panel/pull/1946))
- `cf800e8dc` feat(cache): low-traffic WordPress pages stay cached, and an edited page is cached again right away ([#1947](https://github.com/shukiv/jabali-panel/pull/1947))
- `86b6b2e56` feat(php): each hosting package decides which PHP settings its tenants may change — GH #1701 ([#1948](https://github.com/shukiv/jabali-panel/pull/1948))
- `fef45cc80` fix(cache): the panel can read Redis INFO, so the eviction warning and admin cache stats show ([#1949](https://github.com/shukiv/jabali-panel/pull/1949))
- `96a42b021` feat(redis): size Redis maxmemory to host RAM instead of a fixed 128 MB ([#1950](https://github.com/shukiv/jabali-panel/pull/1950))
- `c56e55009` chore(mcp): remove the jabali-db MCP server ([#1952](https://github.com/shukiv/jabali-panel/pull/1952))
- `6c5b80a8a` test(ssl): match "port 465", not the bare number, so a random certificate hash cannot fail the mail-served test ([#1953](https://github.com/shukiv/jabali-panel/pull/1953))
- `f2f5c5ba8` fix(php): refuse control characters in pool ini override values, so a value cannot add a line to the pool file ([#1954](https://github.com/shukiv/jabali-panel/pull/1954))
- `7b497e9fa` chore(docker-apps): October catalog bumps, with gitea, nextcloud and odoo held on their current major ([#1957](https://github.com/shukiv/jabali-panel/pull/1957))
- `a64ce0391` chore(deps): safe monthly bumps for October — Go modules, signature-base, yara-x, patch npm (GH #1955) ([#1958](https://github.com/shukiv/jabali-panel/pull/1958))
- `cee2de3ba` deps: bump Stalwart to 0.16.24 and stalwart-cli to 1.0.13 (GH #1955) ([#1960](https://github.com/shukiv/jabali-panel/pull/1960))
- `c711001ee` deps: bump Bulwark webmail to 1.12.0 (GH #1955) ([#1961](https://github.com/shukiv/jabali-panel/pull/1961))
- `1008930ca` fix(php-defense): Snuffleupagus 0.14 on every PHP version with the rules boxes enforce today; Adminer 6.1.1 (GH #1955) ([#1959](https://github.com/shukiv/jabali-panel/pull/1959))
- `81df6e20e` deps: Go toolchain 1.26.8; jabali update installs the pinned Go (GH #1955) ([#1962](https://github.com/shukiv/jabali-panel/pull/1962))
- `971bf2bac` feat(php): Reset OPcache on a domain's PHP Settings; saves and version switches apply now — GH #1701 ([#1963](https://github.com/shukiv/jabali-panel/pull/1963))
- `0d93809a1` docs(ftp): runbook covers isolated (separate-uid) subaccounts ([#1964](https://github.com/shukiv/jabali-panel/pull/1964))
- `79592676f` fix(update): stay on the current build when the release channel can't be read ([#1966](https://github.com/shukiv/jabali-panel/pull/1966))
- `caec273ed` feat(php): "View error log" on PHP Settings opens the domain's error log in place — GH #1701 ([#1967](https://github.com/shukiv/jabali-panel/pull/1967))
- `7715b0dc5` feat(cron): System jobs under Admin → Cron Jobs — the scheduled jobs Jabali installs, with status, Run now and log — GH #1686 ([#1968](https://github.com/shukiv/jabali-panel/pull/1968))
