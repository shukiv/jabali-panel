#!/usr/bin/env bash
# The Node.js majors added for apps stay on their latest release (ADR-0182).
#
# jabali-node-runtime.timer runs `jabali node version update` daily.
# ensure_node_runtime_timer installs the units on fresh installs and on every
# `jabali update`, never starts a run itself (it runs before the update
# restarts the agent), and makes sure gpgv is there. This checks the converger,
# the units, both call sites, the uninstall and the Cron Jobs catalog entry.
#
# Run from repo root:
#     bash install/tests/test_node_runtime_timer.sh
set -uo pipefail

fail=0
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fn_src=$(awk '/^ensure_node_runtime_timer\(\) \{$/,/^\}$/' install.sh)
if [[ -z "$fn_src" ]]; then
  echo "FAIL: ensure_node_runtime_timer not defined in install.sh"
  echo "RESULT: FAIL"
  exit 1
fi
units="$tmp/etc/systemd/system"
mkdir -p "$units"
fn_tmp="${fn_src//local unit_dir=\/etc\/systemd\/system/local unit_dir=$units}"
grep -qF "local unit_dir=$units" <<<"$fn_tmp" || { echo "FAIL: could not re-point the unit dir"; exit 1; }

export REPO_DIR="$tmp/repo"
mkdir -p "$REPO_DIR/install/systemd"
cp install/systemd/jabali-node-runtime.service install/systemd/jabali-node-runtime.timer "$REPO_DIR/install/systemd/"
calls="$tmp/calls"
run_converger() {
  : >"$calls"
  (
    _ok() { echo "ok $*" >>"$calls"; }
    _warn() { echo "warn $*" >>"$calls"; }
    install() { local a=("$@"); cp "${a[-2]}" "${a[-1]}"; }
    systemctl() { echo "systemctl $*" >>"$calls"; }
    apt-get() { echo "apt-get $*" >>"$calls"; }
    gpgv() { :; }
    [[ -n "${NO_GPGV:-}" ]] && unset -f gpgv && PATH="$tmp/bin"
    eval "$fn_tmp"
    ensure_node_runtime_timer
  )
}

# Units in, timer on, no run started.
run_converger
for u in jabali-node-runtime.service jabali-node-runtime.timer; do
  cmp -s "install/systemd/$u" "$units/$u" || { echo "FAIL: $u was not installed"; fail=1; }
done
grep -qx "systemctl daemon-reload" "$calls" || { echo "FAIL: no daemon-reload after installing the units"; fail=1; }
grep -qx "systemctl enable --now jabali-node-runtime.timer" "$calls" || { echo "FAIL: the timer was not enabled"; fail=1; }
if grep -q "systemctl start" "$calls"; then echo "FAIL: started a run before the update restarts the agent"; fail=1; fi
if grep -q "^apt-get" "$calls"; then echo "FAIL: installed gpgv although it is there"; fail=1; fi

# Unchanged units: no daemon-reload, but the timer is still enabled.
run_converger
if grep -qx "systemctl daemon-reload" "$calls"; then echo "FAIL: daemon-reload on every run"; fail=1; fi
grep -qx "systemctl enable --now jabali-node-runtime.timer" "$calls" || { echo "FAIL: second run did not enable the timer"; fail=1; }

# gpgv missing: install it.
mkdir -p "$tmp/bin"
ln -s "$(command -v cmp)" "$tmp/bin/cmp"
ln -s "$(command -v cp)" "$tmp/bin/cp"
NO_GPGV=1 run_converger
grep -q "^apt-get install .*gpgv" "$calls" || { echo "FAIL: gpgv missing and not installed"; fail=1; }

# A unit missing from the checkout: warn, install nothing.
rm -f "$units"/jabali-node-runtime.*
rm -f "$REPO_DIR/install/systemd/jabali-node-runtime.timer"
run_converger
if compgen -G "$units/jabali-node-runtime.*" >/dev/null; then echo "FAIL: installed a half pair"; fail=1; fi
grep -q "^warn jabali-node-runtime.timer missing" "$calls" || { echo "FAIL: no warning for a missing unit"; fail=1; }
if grep -q "^systemctl" "$calls"; then echo "FAIL: touched systemd with a unit missing"; fail=1; fi

# The units.
svc=install/systemd/jabali-node-runtime.service
tmr=install/systemd/jabali-node-runtime.timer
grep -qx "ExecStart=/usr/local/bin/jabali node version update" "$svc" || { echo "FAIL: $svc does not run the update"; fail=1; }
grep -qx "Type=oneshot" "$svc" || { echo "FAIL: $svc is not oneshot"; fail=1; }
grep -qE "^After=.*jabali-autoupdate\.service" "$svc" || { echo "FAIL: $svc does not wait for the auto-update"; fail=1; }
grep -qE "^After=.*jabali-update-oneshot\.service" "$svc" || { echo "FAIL: $svc does not wait for an update the Updates page started"; fail=1; }
grep -qF 'updateUnitName = "jabali-update-oneshot.service"' panel-agent/internal/commands/system_update_run.go \
  || { echo "FAIL: the Updates page's update unit was renamed; fix After= in $svc"; fail=1; }
grep -qx "OnCalendar=daily" "$tmr" || { echo "FAIL: $tmr is not daily"; fail=1; }
grep -qE "^RandomizedDelaySec=[0-9]+h$" "$tmr" || { echo "FAIL: $tmr fires on every server at once"; fail=1; }
grep -qx "Persistent=true" "$tmr" || { echo "FAIL: $tmr skips a run missed while the server was off"; fail=1; }
grep -qx "Unit=jabali-node-runtime.service" "$tmr" || { echo "FAIL: $tmr does not start the service"; fail=1; }

# Both call sites, uninstall, and the Cron Jobs catalog.
pns=$(awk '/^provision_new_software\(\) \{$/,/^\}$/' install.sh)
grep -qE '^  ensure_node_runtime_timer$' <<<"$pns" || { echo "FAIL: jabali update does not install the timer"; fail=1; }
mainfn=$(awk '/^main\(\) \{$/,/^\}$/' install.sh)
grep -qE '^  ensure_node_runtime_timer( |$)' <<<"$mainfn" || { echo "FAIL: a fresh install does not install the timer"; fail=1; }
for line in '  rm -f  /etc/systemd/system/jabali-node-runtime.service' '  rm -f  /etc/systemd/system/jabali-node-runtime.timer' \
            '    jabali-node-runtime.timer \' '    jabali-node-runtime.service \'; do
  grep -qxF -- "$line" install.sh || { echo "FAIL: uninstall lacks: $line"; fail=1; }
done
grep -qF 'Timer: "jabali-node-runtime.timer", Service: "jabali-node-runtime.service"' internal/systemjobs/systemjobs.go \
  || { echo "FAIL: the timer is not in the Cron Jobs catalog"; fail=1; }

if ((fail == 0)); then
  echo "PASS: the Node.js majors added for apps are updated daily"
  exit 0
fi
echo "RESULT: FAIL"
exit 1
