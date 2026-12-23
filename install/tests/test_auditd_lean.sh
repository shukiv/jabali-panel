#!/usr/bin/env bash
# install/tests/test_auditd_lean.sh
#
# converge_auditd_conf pins auditd's log limits and failure actions;
# converge_auditd_lean_rules writes zz-jabali-base.rules + jabali-watch.rules;
# render_audit_watch_rules emits a line only for paths that exist.
# Behavioural: extracts the functions from install.sh and runs them against a
# temp root with fake auditctl/augenrules/systemctl/id/chown on PATH.
#
# Run from repo root:
#     bash install/tests/test_auditd_lean.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
fail=0
for fn in converge_auditd_conf converge_auditd_critical_plugin converge_auditd_lean_rules render_audit_watch_rules check_auditd_rules_loaded; do
  src=$(awk -v f="$fn" '$0 ~ "^"f"\\(\\) \\{$" {p=1} p {print} p && /^\}$/ {exit}' install.sh)
  if [[ -z "$src" ]]; then echo "FAIL: $fn() not found in install.sh"; exit 1; fi
  eval "$src"
done

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export FAKE_DIR="$tmp"
mkdir -p "$tmp/bin" "$tmp/etc/audit/rules.d"
_log() { :; }
_ok() { :; }
_warn() { printf '%s\n' "$*" >>"$tmp/warnings"; }
is_container() { return 1; }

mkfake() { printf '#!/usr/bin/env bash\necho "$(basename "$0") $*" >>"$FAKE_DIR/calls.log"\n%s\n' "${2:-exit 0}" >"$tmp/bin/$1"; chmod +x "$tmp/bin/$1"; }
mkfake auditctl
mkfake augenrules
mkfake systemctl 'exit 0'
mkfake chown
mkfake pgrep 'exit "${FAKE_PGREP_RC:-0}"'
# install -d would chown to root: the fake only creates the directory.
mkfake install 'if [[ "$1" == -d ]]; then mkdir -p "${@: -1}"; else exec /usr/bin/install "$@"; fi'
mkfake id 'echo "${FAKE_JABALI_UID:-990}"'
export PATH="$tmp/bin:$PATH"

export AUDITD_CONF="$tmp/etc/audit/auditd.conf"
export AUDIT_RULES_DIR="$tmp/etc/audit/rules.d"
export AUDIT_WATCH_ROOT="$tmp/root"
export AUDIT_CRITICAL_WAIT=0
export AUDIT_PLUGINS_DIR="$tmp/etc/audit/plugins.d"
export AUDIT_CRITICAL_LOG_DIR="$tmp/var/log/jabali"
export JABALI_AGENT_BIN="$tmp/bin/jabali-agent"

cat >"$AUDITD_CONF" <<'CONF'
#
# This file controls the configuration of the audit daemon
#

local_events = yes
write_logs = yes
log_file = /var/log/audit/audit.log
log_group = adm
log_format = ENRICHED
flush = INCREMENTAL_ASYNC
freq = 50
max_log_file = 8
num_logs = 5
priority_boost = 4
name_format = NONE
max_log_file_action = ROTATE
space_left = 75
space_left_action = SYSLOG
verify_email = yes
action_mail_acct = root
admin_space_left = 50
admin_space_left_action = SUSPEND
disk_full_action = SUSPEND
disk_error_action = SUSPEND
use_libwrap = yes
tcp_listen_queue = 5
CONF
cp "$AUDITD_CONF" "$tmp/orig.conf"

want() { grep -qxF "$2" "$1" || { echo "FAIL: $1 lacks line: $2"; fail=1; }; }

# 1. stock conf: pinned keys set, others untouched.
out=$(converge_auditd_conf)
[[ "$out" == CHANGED ]] || { echo "FAIL: first run printed '$out'"; fail=1; }
for l in "max_log_file = 32" "num_logs = 8" "max_log_file_action = ROTATE" "space_left = 512" \
  "space_left_action = SYSLOG" "admin_space_left = 256" "admin_space_left_action = SUSPEND" \
  "disk_full_action = SUSPEND" "disk_error_action = SYSLOG" "q_depth = 8192" "overflow_action = SYSLOG"; do want "$AUDITD_CONF" "$l"; done
pinned='^(max_log_file|num_logs|max_log_file_action|space_left|space_left_action|admin_space_left|admin_space_left_action|disk_full_action|disk_error_action|q_depth|overflow_action) ='
if ! diff <(grep -vE "$pinned" "$tmp/orig.conf") <(grep -vE "$pinned" "$AUDITD_CONF") >/dev/null; then
  echo "FAIL: non-pinned lines changed"; fail=1
fi
grep -q 'auditctl --signal reload' "$tmp/calls.log" || { echo "FAIL: no reload after change"; fail=1; }
[[ $(stat -c %a "$AUDITD_CONF") == 640 ]] || { echo "FAIL: mode not 0640"; fail=1; }
grep -q 'chown root:root' "$tmp/calls.log" || { echo "FAIL: chown root:root not called"; fail=1; }
if compgen -G "$tmp/etc/audit/.auditd.conf.*" >/dev/null; then echo "FAIL: temp file left behind"; fail=1; fi

# 2. second run: UNCHANGED, no write, no reload.
: >"$tmp/calls.log"
before=$(stat -c '%i %Y' "$AUDITD_CONF")
out=$(converge_auditd_conf)
[[ "$out" == UNCHANGED ]] || { echo "FAIL: second run printed '$out'"; fail=1; }
[[ "$before" == "$(stat -c '%i %Y' "$AUDITD_CONF")" ]] || { echo "FAIL: second run rewrote the file"; fail=1; }
if grep -q reload "$tmp/calls.log"; then echo "FAIL: second run reloaded"; fail=1; fi

# 3. dangerous values replaced; a missing key is appended.
sed -i 's/^disk_full_action = .*/disk_full_action = HALT/; s/^max_log_file_action = .*/max_log_file_action = KEEP_LOGS/; /^num_logs/d' "$AUDITD_CONF"
out=$(converge_auditd_conf)
[[ "$out" == CHANGED ]] || { echo "FAIL: HALT conf printed '$out'"; fail=1; }
want "$AUDITD_CONF" "disk_full_action = SUSPEND"
want "$AUDITD_CONF" "max_log_file_action = ROTATE"
want "$AUDITD_CONF" "num_logs = 8"
if grep -qE '= *(HALT|SINGLE|EXEC)' "$AUDITD_CONF"; then echo "FAIL: HALT/SINGLE/EXEC action present"; fail=1; fi

# 4. failed reload is a warning, not an abort.
sed -i 's/^num_logs = .*/num_logs = 2/' "$AUDITD_CONF"
mkfake auditctl 'exit 1'
: >"$tmp/warnings"
converge_auditd_conf >/dev/null || { echo "FAIL: failed reload aborted"; fail=1; }
grep -q 'signal reload' "$tmp/warnings" || { echo "FAIL: failed reload gave no warning"; fail=1; }
mkfake auditctl

# 5. rules: base file exact, never -e 2 / -f 2; warns on other files.
printf -- '-D\n-e 2\n' >"$AUDIT_RULES_DIR/99-finalize.rules"
printf -- '-f 2\n' >"$AUDIT_RULES_DIR/10-panic.rules"
mkdir -p "$tmp/root/etc/ssh" "$tmp/root/etc/cron.d" "$tmp/root/tmp"
touch "$tmp/root/etc/passwd" "$tmp/root/etc/shadow"
: >"$tmp/warnings"; : >"$tmp/calls.log"
converge_auditd_lean_rules
[[ $(cat "$AUDIT_RULES_DIR/zz-jabali-base.rules") == $'-b 16384\n--backlog_wait_time 60000\n-f 1' ]] || { echo "FAIL: base rules content"; fail=1; }
grep -q '99-finalize.rules' "$tmp/warnings" || { echo "FAIL: no warning naming the -e 2 file"; fail=1; }
grep -q '10-panic.rules' "$tmp/warnings" || { echo "FAIL: no warning naming the -f 2 file"; fail=1; }
if grep -qE -- '^-[ef] 2' "$AUDIT_RULES_DIR/zz-jabali-base.rules" "$AUDIT_RULES_DIR/jabali-watch.rules"; then echo "FAIL: our files set -e 2/-f 2"; fail=1; fi
grep -q 'augenrules --load' "$tmp/calls.log" || { echo "FAIL: no augenrules --load after change"; fail=1; }
: >"$tmp/calls.log"
converge_auditd_lean_rules
if grep -q augenrules "$tmp/calls.log"; then echo "FAIL: unchanged rules reloaded"; fail=1; fi

# 6. render: missing paths skipped, present ones keyed.
out=$(render_audit_watch_rules)
has() { grep -qxF -- "$1" <<<"$out"; }
has '-w /etc/passwd -p wa -k jabali_identity' || { echo "FAIL: passwd watch missing"; fail=1; }
has '-w /etc/shadow -p wa -k jabali_identity' || { echo "FAIL: shadow watch missing"; fail=1; }
has '-w /etc/ld.so.preload -p wa -k jabali_preload' || { echo "FAIL: preload watch missing although /etc exists"; fail=1; }
has '-w /etc/cron.d -p wa -k jabali_cron' || { echo "FAIL: cron.d watch missing"; fail=1; }
if has '-w /etc/ssh/sshd_config.d -p wa -k jabali_login_config'; then echo "FAIL: missing path got a line"; fail=1; fi
if grep -q -- '-w /etc/group ' <<<"$out"; then echo "FAIL: /etc/group (missing) got a line"; fail=1; fi
if grep -q -- '-w /etc/sudoers' <<<"$out"; then echo "FAIL: sudoers (missing) got a line"; fail=1; fi
has '-a always,exit -F arch=b64 -S init_module,finit_module,delete_module -k jabali_modules' || { echo "FAIL: b64 modules rule"; fail=1; }
has '-a always,exit -F arch=b32 -S init_module,finit_module,delete_module -k jabali_modules' || { echo "FAIL: b32 modules rule"; fail=1; }
grep -q -- 'dir=/tmp ' <<<"$out" || { echo "FAIL: /tmp exec rule missing"; fail=1; }
if grep -q -- 'dir=/var/tmp' <<<"$out"; then echo "FAIL: missing /var/tmp got a rule"; fail=1; fi
if grep -qE -- '-S all|-S execve' <<<"$out"; then echo "FAIL: forbidden syscall selector"; fail=1; fi
if grep -v '^#' <<<"$out" | grep -vE -- '^-w [^ ]+ -p wa -k jabali_|-k jabali_(modules|tmp_exec)$'; then echo "FAIL: unexpected rule line"; fail=1; fi

# 7. jabali uid filter.
# Render into a variable first: `render | grep -q` under pipefail fails at
# random when grep exits early and render gets SIGPIPE.
export FAKE_JABALI_UID=1001
r=$(render_audit_watch_rules)
grep -q -- '-F uid!=1001 -k jabali_tmp_exec' <<<"$r" || { echo "FAIL: uid>=1000: no uid!= filter"; fail=1; }
export FAKE_JABALI_UID=990
r=$(render_audit_watch_rules)
if grep -- 'jabali_tmp_exec' <<<"$r" | grep -qE 'uid!=(990|1001)'; then echo "FAIL: uid<1000: filter present"; fail=1; fi
for a in b64 b32; do
  grep -qx -- "-a always,exit -F arch=$a -F dir=/tmp -F perm=x -F uid>=1000 -k jabali_tmp_exec" <<<"$r" || { echo "FAIL: tmp_exec $a rule"; fail=1; }
done
if grep -q '4294967295' <<<"$r"; then echo "FAIL: uid!=4294967295 still rendered"; fail=1; fi
[[ $(render_audit_watch_rules | grep -c 'dir=/tmp ') == 2 ]] || { echo "FAIL: want 2 rules for /tmp"; fail=1; }

# 7b. partial load is noticed.
rm -f "$AUDIT_RULES_DIR"/*.rules
printf -- '-w /etc/passwd -p wa -k jabali_identity\n-a always,exit -F arch=b64 -S execve -k jabali_susp_exec\n# c\n' >"$AUDIT_RULES_DIR/jabali-x.rules"
mkfake auditctl 'if [[ "$1" == "-l" ]]; then for i in $(seq 1 "${FAKE_LOADED:-0}"); do echo "-w /x -p wa -k jabali_$i"; done; fi'
: >"$tmp/warnings"; FAKE_LOADED=1 check_auditd_rules_loaded
grep -q 'only 1 of 2' "$tmp/warnings" || { echo "FAIL: partial load: no warning with both counts"; fail=1; }
: >"$tmp/warnings"; FAKE_LOADED=2 check_auditd_rules_loaded
[[ ! -s "$tmp/warnings" ]] || { echo "FAIL: full load warned"; fail=1; }
mkfake auditctl

# 8b. critical plugin: written only when the agent supports the filter.
conf="$AUDIT_PLUGINS_DIR/jabali-critical.conf"
mkfake jabali-agent 'if [[ "$*" == "--audit-critical-filter --probe" ]]; then echo "audit-critical-filter ok"; else exit 2; fi'
: >"$tmp/calls.log"; : >"$tmp/warnings"
out=$(converge_auditd_critical_plugin)
[[ "$out" == CHANGED ]] || { echo "FAIL: plugin first run printed '$out'"; fail=1; }
[[ "$(cat "$conf")" == "active = yes
direction = out
path = $JABALI_AGENT_BIN
type = always
args = --audit-critical-filter
format = string" ]] || { echo "FAIL: plugin conf content"; fail=1; }
[[ $(stat -c %a "$conf") == 640 ]] || { echo "FAIL: plugin conf mode not 0640"; fail=1; }
grep -q 'chown root:root' "$tmp/calls.log" || { echo "FAIL: plugin conf chown root:root not called"; fail=1; }
grep -q 'auditctl --signal reload' "$tmp/calls.log" || { echo "FAIL: no reload after plugin change"; fail=1; }
if grep -qE 'systemctl (restart|stop)|service auditd' "$tmp/calls.log"; then echo "FAIL: auditd restarted"; fail=1; fi
[[ -d "$AUDIT_CRITICAL_LOG_DIR" ]] || { echo "FAIL: log dir not created"; fail=1; }
if compgen -G "$AUDIT_PLUGINS_DIR/.jabali-critical.conf.*" >/dev/null; then echo "FAIL: plugin temp file left behind"; fail=1; fi
: >"$tmp/calls.log"
before=$(stat -c '%i %Y' "$conf")
out=$(converge_auditd_critical_plugin)
[[ "$out" == UNCHANGED ]] || { echo "FAIL: plugin second run printed '$out'"; fail=1; }
[[ "$before" == "$(stat -c '%i %Y' "$conf")" ]] || { echo "FAIL: plugin second run rewrote the conf"; fail=1; }
if grep -q reload "$tmp/calls.log"; then echo "FAIL: plugin second run reloaded"; fail=1; fi
[[ ! -s "$tmp/warnings" ]] || { echo "FAIL: supporting binary warned"; fail=1; }

# after a reload the filter process must exist, else a warning says so.
rm -f "$conf"; : >"$tmp/warnings"
FAKE_PGREP_RC=0 converge_auditd_critical_plugin >/dev/null
[[ ! -s "$tmp/warnings" ]] || { echo "FAIL: filter running but warned: $(cat "$tmp/warnings")"; fail=1; }
rm -f "$conf"; : >"$tmp/warnings"
out=$(FAKE_PGREP_RC=1 converge_auditd_critical_plugin)
[[ "$out" == CHANGED ]] || { echo "FAIL: no filter process: printed '$out'"; fail=1; }
grep -q 'filter is not running yet' "$tmp/warnings" || { echo "FAIL: no warning when the filter is not running"; fail=1; }
# no wait and no warning when auditd is not active.
rm -f "$conf"; : >"$tmp/warnings"
mkfake systemctl 'exit 3'
FAKE_PGREP_RC=1 converge_auditd_critical_plugin >/dev/null
[[ ! -s "$tmp/warnings" ]] || { echo "FAIL: warned though auditd is not active"; fail=1; }
mkfake systemctl 'exit 0'
FAKE_PGREP_RC=0 converge_auditd_critical_plugin >/dev/null

# an old agent (probe exits 2): the conf is removed and a warning names it.
mkfake jabali-agent 'exit 2'
: >"$tmp/warnings"
converge_auditd_critical_plugin >/dev/null || { echo "FAIL: old agent aborted"; fail=1; }
[[ ! -e "$conf" ]] || { echo "FAIL: conf kept for an agent without the filter"; fail=1; }
grep -q 'audit-critical-filter' "$tmp/warnings" || { echo "FAIL: old agent gave no warning"; fail=1; }
rm -f "$AUDIT_PLUGINS_DIR"/jabali-critical.conf
: >"$tmp/warnings"
out=$(converge_auditd_critical_plugin)
[[ -z "$out" && ! -e "$conf" ]] || { echo "FAIL: old agent, no conf: wrote '$out'"; fail=1; }
mkfake jabali-agent 'echo "something else"'
converge_auditd_critical_plugin >/dev/null
[[ ! -e "$conf" ]] || { echo "FAIL: conf written for a wrong probe answer"; fail=1; }
rm -f "$JABALI_AGENT_BIN"
converge_auditd_critical_plugin >/dev/null
[[ ! -e "$conf" ]] || { echo "FAIL: conf written for a missing binary"; fail=1; }

# 8. container: nothing happens.
is_container() { return 0; }
sed -i 's/^num_logs = .*/num_logs = 3/' "$AUDITD_CONF"
[[ -z "$(converge_auditd_conf)" ]] || { echo "FAIL: container printed a result"; fail=1; }
grep -qx 'num_logs = 3' "$AUDITD_CONF" || { echo "FAIL: container: conf touched"; fail=1; }
mkfake jabali-agent 'echo "audit-critical-filter ok"'
[[ -z "$(converge_auditd_critical_plugin)" && ! -e "$conf" ]] || { echo "FAIL: container: plugin conf written"; fail=1; }
is_container() { return 1; }

# 9. wiring.
grep -q 'converge_auditd_conf)"' install.sh || { echo "FAIL: install_audit_exec never calls converge_auditd_conf"; fail=1; }
grep -q '^  converge_auditd_lean_rules$' install.sh || { echo "FAIL: install_audit_exec never calls converge_auditd_lean_rules"; fail=1; }
grep -q 'converge_auditd_critical_plugin)"' install.sh || { echo "FAIL: install_audit_exec never calls converge_auditd_critical_plugin"; fail=1; }
grep -q 'rm -f  /etc/audit/plugins.d/jabali-critical.conf' install.sh || { echo "FAIL: uninstall misses jabali-critical.conf"; fail=1; }
grep -q 'rm -f  /etc/audit/rules.d/jabali-watch.rules' install.sh || { echo "FAIL: uninstall misses jabali-watch.rules"; fail=1; }
grep -q 'rm -f  /etc/audit/rules.d/zz-jabali-base.rules' install.sh || { echo "FAIL: uninstall misses zz-jabali-base.rules"; fail=1; }

# logrotate must not rotate audit-critical.log: the filter rotates it itself.
if grep -qE '^/var/log/jabali/\*\.log' install/logrotate/jabali; then echo "FAIL: logrotate globs /var/log/jabali/*.log (would rotate audit-critical.log)"; fail=1; fi

bash -n install.sh || { echo "FAIL: bash -n install.sh"; fail=1; }

if (( fail )); then echo "FAIL: test_auditd_lean"; exit 1; fi
echo "PASS: test_auditd_lean"
