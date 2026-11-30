#!/usr/bin/env bash
# install/tests/test_lmd_monitor_unit_masked.sh — real-time scanning is
# jabali-maldet-monitor.service alone (the panel's toggle). LMD's installer
# adds and enables its own maldet.service, which ran `maldet --monitor`
# after every reboot whatever the toggle said (GH #2636).
#
# install_malware_stack must stop, disable and mask it:
#   - at the function's top level, so boxes whose LMD is already installed
#     (version marker present, installer skipped) are fixed by `jabali update`;
#   - after LMD's installer, so its `systemctl enable` can't undo it.
#
# Run from repo root:
#     bash install/tests/test_lmd_monitor_unit_masked.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

body=$(awk '/^install_malware_stack\(\)/{f=1} f{print} f&&/^\}/{exit}' install.sh)
if [[ -z "$body" ]]; then
  echo "FAIL: install_malware_stack() not found in install.sh"
  exit 1
fi

line_of() { grep -n -m1 -- "$1" <<<"$body" | cut -d: -f1 || true; }

fail=0
installer=$(line_of 'bash ./install.sh')
for cmd in 'systemctl disable --now maldet.service' 'systemctl mask maldet.service'; do
  n=$(line_of "^  $cmd")
  if [[ -z "$n" ]]; then
    echo "FAIL: install_malware_stack does not run '$cmd' at its top level"
    fail=1
  elif [[ -z "$installer" || "$n" -lt "$installer" ]]; then
    echo "FAIL: '$cmd' runs before LMD's installer, which enables the unit again"
    fail=1
  fi
done

if [[ "$fail" -ne 0 ]]; then
  exit 1
fi
echo "PASS: install_malware_stack masks LMD's maldet.service on every run"
