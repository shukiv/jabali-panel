#!/usr/bin/env bash
# Verify the LMD monitor unit caps and one-time default-on migration without
# touching host paths or calling the real systemctl.
set -euo pipefail

cd "$(dirname "$0")/../.."

body=$(awk '/^install_malware_stack\(\)/{f=1} f{print} f&&/^\}/{exit}' install.sh)
if [[ -z "$body" ]]; then
  echo "FAIL: install_malware_stack() not found"
  exit 1
fi

unit=$(awk '/cat >\/etc\/systemd\/system\/jabali-maldet-monitor.service <<'"'"'MONITOR_UNIT'"'"'/{f=1;next} f&&/^MONITOR_UNIT$/{exit} f{print}' install.sh)
for cap in 'CPUQuota=50%' 'MemoryMax=512M'; do
  if ! grep -qxF "$cap" <<<"$unit"; then
    echo "FAIL: rendered monitor unit lacks $cap"
    exit 1
  fi
done

block=$(awk '/^[[:space:]]*local mon_default_on_marker=/{f=1} f{print} f&&/^  fi$/{exit}' install.sh)
if [[ -z "$block" ]]; then
  echo "FAIL: one-time default-on marker block not found"
  exit 1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
block=${block//\/etc\/jabali\/maldet/$tmp/maldet}
mkdir -p "$tmp/maldet"

run_block() {
  local calls_file="$1" fail_systemctl="${2:-false}"
  systemctl() {
    printf '%s\n' "$*" >>"$calls_file"
    [[ "$fail_systemctl" == false ]]
  }
  _warn() { :; }
  eval "run_marker_block() { $block; }"
  run_marker_block
}

calls="$tmp/calls"
run_block "$calls"
if ! grep -qx 'enable --now jabali-maldet-monitor.service' "$calls"; then
  echo "FAIL: missing marker did not enable the monitor"
  exit 1
fi
if [[ ! -f "$tmp/maldet/.monitor-default-on-applied" ]]; then
  echo "FAIL: marker was not created"
  exit 1
fi

: >"$calls"
run_block "$calls"
if [[ -s "$calls" ]]; then
  echo "FAIL: existing marker still called systemctl"
  exit 1
fi

rm -f "$tmp/maldet/.monitor-default-on-applied"
run_block "$calls" true
if [[ ! -f "$tmp/maldet/.monitor-default-on-applied" ]]; then
  echo "FAIL: marker was not created after systemctl failure"
  exit 1
fi

echo "PASS: monitor caps and one-time default-on marker use only temporary paths"
