# Snuffleupagus (PHP Defense)

Security → PHP Defense. Snuffleupagus is a PHP extension that stops dangerous function calls inside PHP itself. The panel builds it for every installed PHP version and loads it into PHP-FPM and the PHP command line, so cron jobs and shell users get the same rules as web requests.

## Modes

| Mode | Effect |
|---|---|
| **Off** (default) | The extension is loaded with only the [upload scan](#upload-scan). |
| **Simulation** | Each rule logs what it would have stopped; nothing is stopped, except by the upload scan. |
| **Enforce** | A matching call ends the request or script with an error. |

The upload scan runs in every mode and stops a matching upload in each of them.

Change it on the page or with `jabali php-defense mode <off|simulation|enforce>`. Every PHP-FPM pool reloads to pick up the change.

Before new rules go live, the agent loads them with each installed PHP version that has Snuffleupagus. If PHP rejects the file, the agent keeps the current rules in use and reports the affected PHP version and the line PHP flagged.

## Loaded rules

- Session hardening: SameSite=Lax on the session cookie, an HMAC on `unserialize()` data, a hardened random-number generator, and XXE protection when the XML extension is loaded.
- Command execution: `system`, `exec`, `shell_exec`, `passthru`, `popen`, `proc_open`, `pcntl_exec`.
- `assert` (evaluates a string as code), and the information leaks `show_source`, `highlight_file`, `phpinfo`.
- Upload scan: every file uploaded to a PHP site is scanned with YARA-X before the site's code sees it, see [Upload scan](#upload-scan).

In enforce mode these also stop code that calls them for harmless reasons. Symfony Console reads the terminal size through `proc_open`, so Composer and the command-line installers that use it (Drupal, phpBB) stop with an error. A Composer run started from the panel loads rules without these bans (see [Composer runs from the panel](#composer-runs-from-the-panel)).

## Upload scan

For each uploaded file, PHP runs `/usr/local/libexec/jabali/jabali-upload-scan` as the site's user. The script scans the file with the public YARA rules: LMD's rfxn pack and signature-base (see [YARA rules](./malware.md#yara-rules)). This covers every file in the request, also files sent under an array field name such as `files[]`. Upstream Snuffleupagus skipped those; Jabali's build patches it. A scan takes about 0.3 seconds per file.

A match stops the request in every PHP Defense mode, Off included, so the upload never reaches the site. The visitor gets a 502 error. To turn the scan off, turn its rule, `sp.upload_validation`, off (see [Turning one rule off](#turning-one-rule-off)); a rule turned off stays off in every mode.

A match shows under Incidents as `sp.upload_validation`. The matched rule names are in `journalctl -t jabali-upload-scan`.

The scan never blocks an upload for its own problems. A file over 16 MiB, a scan longer than 10 seconds, or a missing rule set or `yr` lets the upload through. Such a file still can't run as PHP from the uploads folders, and LMD's scans check it later. Your own uploaded YARA rules are not used here: the site's user would be able to read them.

Under the `jabali-fpm-app` AppArmor profile the script runs in a child profile, `jabali-fpm-app//upload_scan`. That child alone may start `yr` and `logger`, and it can only read the upload and the rule set.

If the script is not installed, the rule is left out of the rendered rules: with the script missing, Snuffleupagus would reject the whole rules file and apply no rule at all.

## Trial rules

Eligible pending rules load after the active rules in Simulation and Enforce mode. They only log. Off mode omits them. The four `ini_set` rules for `memory_limit`, `error_log`, `error_reporting`, and `display_errors` are marked `# trial: no` and stay out of the trial.

A hit appears under **Recent incidents** on the PHP Defense page as `trial:<file>#<line> <function>` and raises no alert. Use the toggle in **Manage rules** to mute a trial rule. Eval checks cannot carry a rule name, so a trial eval hit appears as a regular simulated `sp.eval` incident with the function name.

Pending rules include checks for `putenv`, writing `.php` files, `eval`, uploads, `mail()` parameters, `curl` with `file://`, `extract`, `include`/`require`, `ini_set` and `call_user_func`, plus overlays for WordPress, Drupal, Joomla, PrestaShop and Magento. From July 2026 a character in a comment stopped Snuffleupagus 0.13 from reading them, so no box ran them. They stay in `install/snuffleupagus/rules/pending/` until they pass testing for enforcement.

## Packages that allow command execution

A hosting package can allow some command-execution functions (**Disabled PHP functions** on the package). For the sites on that package, PHP Defense does not ban the functions the package allows: each of their PHP pools loads its own copy of the rules, `/etc/jabali/snuffleupagus/pools/<pool>.rules`, with only those bans commented out. Every other rule, including the `eval` blacklist, still applies, and the server-wide rules apply to every other site. The copies are rebuilt whenever the mode or a rule changes. A domain's PHP Settings page shows, read-only, which functions PHP Defense blocks or logs for that domain. Command-line PHP (cron, SSH) keeps the server-wide rules.

## Composer runs from the panel

A Composer run that a user starts from the panel loads its own copy of the rules, `/etc/jabali/snuffleupagus/composer.rules`.
- **Lifted bans:** the copy comments out the seven command-execution bans and the `phpinfo` ban. Composer runs `git`, `unzip` and composer.json scripts through `proc_open`. Symfony Process calls `phpinfo()` before it starts any process.
- **Logging:** the copy logs to PHP's error log instead of syslog, so a blocked call shows in the run's own log. The run is then marked failed.
- **Selection:** an ini in `/etc/jabali/snuffleupagus/composer.d/` selects the copy. The run sets `PHP_INI_SCAN_DIR`, so the PHP processes that Composer starts load it too.
- **Rebuilds:** the agent rebuilds both files from `active.rules` before every run.

Every other rule still applies, and cron and SSH PHP keep the server-wide rules. Composer runs only for a user whose hosting package includes it (**Composer**, off by default). The run executes in that user's SSH sandbox, as their own user.

## Turning one rule off

Open the rules list, choose **Disable** on a rule and give a reason. The panel comments that rule out of `/etc/jabali/snuffleupagus/active.rules` and reloads every pool. The CLI equivalent is `jabali php-defense rule-toggle`.

## A pool that keeps the old rules

When the panel pushes new rules, a pool whose config test fails (or whose reload fails) is not restarted and keeps the old rules. The other pools take the new ones. The failed pool shows status **error** on the PHP pools page, with the reason in its message, and you get one notification, "PHP Defense rules not applied to N PHP pool(s)". The panel does not push again: the pool reconciler retries the pool on its next pass and the pool loads the rules on disk. A system pool (phpMyAdmin and Adminer) has no row on that page and is not retried; see the runbook "PHP-FPM Pools".

## Incidents

Stopped and simulated calls appear under **Recent incidents** within a minute, with the rule and the full log line. `jabali php-defense incidents` lists them on the command line.

PHP in SSH sessions and cron jobs runs in the SSH sandbox, which has no system log socket, so its blocks leave no line by default. Turn on **Log PHP Defense blocks from the sandbox** (Server Settings → SSH → Shell Sandbox) to list them too. With it on, any program in the sandbox can write to the system log. Each line carries the user's ID: an incident counts for a site only when it comes from that site's owner (or root), and CrowdSec's SSH detection counts only the SSH server's own lines. Composer runs keep their blocks in the run's own log either way.

## Related

- [PHP Manager](./php-manager.md) for per-version PHP configuration.
