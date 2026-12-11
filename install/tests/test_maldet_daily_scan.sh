#!/usr/bin/env bash
# install/tests/test_maldet_daily_scan.sh — the scheduled daily malware scan
# actually finishes its scan, and reports the result before the unit exits.
#
# jabali-maldet-scan-daily.service is a Type=oneshot with Nice/IOScheduling
# idle. With maldet's -b it forks the scan into the background and exits at
# once; systemd then marks the oneshot done and kills every process left in
# the unit's cgroup, scan included (GH #2715). The unit therefore runs maldet
# in the foreground and carries TimeoutStartSec so a hung scan cannot wedge
# every later daily run.
#
# The post-scan hook must be sync for the same reason: a scan inside a systemd
# unit (the daily timer, and the panel's per-user "Scan now" via systemd-run
# transient units) ends when maldet exits, and systemd kills leftover
# processes, so an async hook can die before it POSTs the result. Monitor mode
# still forces async itself, so real-time monitoring is unchanged.
#
# The upstream /etc/cron.daily/maldet scans docroot layouts Jabali does not
# have; Jabali's own timer scans /home, so the upstream scan is turned off
# (its maintenance still runs).
#
# Run from repo root:  bash install/tests/test_maldet_daily_scan.sh
# INSTALL_SH=<path> tests another copy of install.sh. Exit 0 = pass.
set -euo pipefail
cd "$(dirname "$0")/../.."
INSTALL_SH="${INSTALL_SH:-install.sh}"

fail=0
pass() { echo "PASS: $*"; }
bad() { echo "FAIL: $*"; fail=1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# --- The scan unit heredoc. ---
awk "/<<'SCAN_UNIT'/{p=1; next} p && /^SCAN_UNIT\$/{exit} p" "$INSTALL_SH" >"$tmp/scan-unit"
if [[ ! -s "$tmp/scan-unit" ]]; then
  echo "FAIL: jabali-maldet-scan-daily.service heredoc not found in $INSTALL_SH"
  exit 1
fi

execstart="$(grep -m1 '^ExecStart=' "$tmp/scan-unit" || true)"
if [[ -z "$execstart" ]]; then
  bad "the scan unit has no ExecStart line"
else
  exec_ok=1
  if [[ "$execstart" == *" -b "* || "$execstart" == *" -b" ]]; then
    bad "ExecStart still backgrounds the scan with -b: $execstart"
    exec_ok=0
  fi
  if [[ "$execstart" != *"maldet -r /home 1"* ]]; then
    bad "ExecStart does not run maldet -r /home 1 in the foreground: $execstart"
    exec_ok=0
  fi
  if [[ $exec_ok -eq 1 ]]; then
    pass "ExecStart runs maldet in the foreground"
  fi
fi

if ! grep -q '^TimeoutStartSec=' "$tmp/scan-unit"; then
  bad "the scan unit has no TimeoutStartSec= line"
else
  pass "the scan unit bounds a hung scan with TimeoutStartSec"
fi

# maldet 2.x exits 2 for a run that found hits; without this the unit shows
# failed every day the scan finds malware. Exit 1 (error) must still fail it.
if ! grep -qx 'SuccessExitStatus=2' "$tmp/scan-unit"; then
  bad "the scan unit does not set SuccessExitStatus=2 (a scan with hits marks the unit failed)"
else
  pass "the scan unit counts maldet's exit 2 (hits found) as success"
fi

# --- The maldet drop-in heredoc. ---
awk "/<<'MALDET_DROPIN'/{p=1; next} p && /^MALDET_DROPIN\$/{exit} p" "$INSTALL_SH" >"$tmp/dropin"
if [[ ! -s "$tmp/dropin" ]]; then
  echo "FAIL: 00-jabali.conf heredoc not found in $INSTALL_SH"
  exit 1
fi

if ! grep -qx 'post_scan_hook_exec="sync"' "$tmp/dropin"; then
  bad 'the drop-in does not set post_scan_hook_exec="sync"'
else
  pass 'the drop-in sets post_scan_hook_exec="sync"'
fi

if grep -qx 'post_scan_hook_exec="async"' "$tmp/dropin"; then
  bad 'the drop-in still sets post_scan_hook_exec="async"'
else
  pass 'the drop-in no longer sets post_scan_hook_exec="async"'
fi

if ! grep -qx 'cron_daily_scan="0"' "$tmp/dropin"; then
  bad 'the drop-in does not set cron_daily_scan="0"'
else
  pass 'the drop-in sets cron_daily_scan="0"'
fi

if [[ $fail -ne 0 ]]; then
  exit 1
fi
echo "PASS: the daily malware scan runs in the foreground and its hook reports before the unit exits (GH #2715)"