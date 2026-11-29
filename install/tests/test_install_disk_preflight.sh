#!/usr/bin/env bash
# install/tests/test_install_disk_preflight.sh — GH #2612: on a VM with a small
# disk the installer's 2 GB build swap file failed half-written and was left
# behind, filling the disk; the next write (sed -i /etc/hosts) died with exit 4.
#
# Asserts install.sh ships:
#   1. _swap_fit_mb, run here: the swap shrinks until 8 GB stays free, or is 0.
#   2. check_install_disk, run against a stub df: under 10 GB free on / or /var
#      stops the install; enough room, or an unreadable df, does not.
#   3. ensure_swap sizes the file with _swap_fit_mb, removes it when dd fails,
#      and skips a file that is already on (its 2 GB reads 4 KiB short).
#   4. preflight runs first in main(), and checks the disk only on a fresh
#      install (no checkout yet).
#   5. --preflight-only (run by the interactive installer before its first
#      screen) runs the checks and nothing else.
#
# Run from repo root:
#     bash install/tests/test_install_disk_preflight.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
fn() { awk -v F="$1" '$0 ~ ("^" F "\\(\\) \\{$") {f=1} f {print} f && /^}$/ {exit}' install.sh; }

# --- 1. _swap_fit_mb ---
src=$(fn _swap_fit_mb)
if [[ -z "$src" ]]; then
  echo "FAIL: _swap_fit_mb not defined in install.sh"
  fail=1
else
  eval "$src"
  check_fit() {
    local got
    got=$(_swap_fit_mb 2048 "$1" 8192 512)
    [[ "$got" == "$2" ]] || { echo "FAIL: _swap_fit_mb 2048 free=$1 -> $got, want $2"; fail=1; }
  }
  check_fit 50000 2048
  check_fit 10240 2048
  check_fit 9500 1024
  check_fit 8800 512
  check_fit 8500 0
  check_fit 0 0
fi

# --- 2. check_install_disk against a stub df ---
src=$(fn check_install_disk)
if [[ -z "$src" ]]; then
  echo "FAIL: check_install_disk not defined in install.sh"
  fail=1
else
  eval "$src"
  _die() { echo "DIE: $*"; exit 3; }
  # df -Pm MOUNT: FREE_ROOT for /, FREE_VAR for /var; DF_FAIL prints nothing.
  df() {
    [[ -n "${DF_FAIL:-}" ]] && return 1
    local free=$FREE_ROOT
    [[ "$2" == /var ]] && free=$FREE_VAR
    printf 'Filesystem 1048576-blocks Used Available Capacity Mounted on\n'
    printf '/dev/vda1 20000 1000 %s 5%% %s\n' "$free" "$2"
  }
  run_disk() { (FREE_ROOT=$1 FREE_VAR=$2 DF_FAIL=${3:-} check_install_disk) >/dev/null 2>&1; }
  run_disk 20000 20000 || { echo "FAIL: 20 GB free on / and /var stopped the install"; fail=1; }
  run_disk 5000 20000 && { echo "FAIL: 5 GB free on / did not stop the install"; fail=1; }
  run_disk 20000 9000 && { echo "FAIL: 9 GB free on /var did not stop the install"; fail=1; }
  run_disk 0 0 1 || { echo "FAIL: an unreadable df stopped the install"; fail=1; }
  msg=$( (FREE_ROOT=4000 FREE_VAR=4000 check_install_disk) 2>&1 || true)
  grep -q '10 GB' <<<"$msg" || { echo "FAIL: the stop message doesn't say what is needed: $msg"; fail=1; }
fi

# --- 3. ensure_swap ---
body=$(fn ensure_swap)
grep -q '_swap_fit_mb' <<<"$body" || { echo "FAIL: ensure_swap doesn't size the file to the free disk"; fail=1; }
grep -A1 'dd if=/dev/zero of="\$swap_file"' <<<"$body" | grep -q 'rm -f "\$swap_file"' \
  || { echo "FAIL: ensure_swap leaves a half-written swap file when dd fails (GH #2612)"; fail=1; }
grep -q '/proc/swaps' <<<"$body" || { echo "FAIL: ensure_swap re-makes a swap file that is already on"; fail=1; }

# --- 4. preflight placement ---
main_src=$(fn main)
line_of() { grep -nE "^[[:space:]]+$1\$" <<<"$main_src" | head -1 | cut -d: -f1; }
pre=$(line_of preflight)
for step in mark_installer_running apply_system_hostname ensure_swap; do
  at=$(line_of "$step")
  if [[ -z "$pre" || -z "$at" || "$pre" -ge "$at" ]]; then
    echo "FAIL: main() runs $step before preflight (preflight=${pre:-none}, $step=${at:-none})"
    fail=1
  fi
done
fn preflight | grep -qE '\[\[ -d "\$REPO_DIR" \]\] \|\| check_install_disk' \
  || { echo "FAIL: preflight doesn't check the disk on a fresh install only"; fail=1; }

# --- 5. --preflight-only runs only the checks ---
out=$(bash install.sh --preflight-only 2>&1) && rc=0 || rc=$?
grep -q 'preflight checks' <<<"$out" || { echo "FAIL: --preflight-only did not run preflight (exit $rc)"; fail=1; }
if grep -q 'J A B A L I' <<<"$out"; then
  echo "FAIL: --preflight-only went on into the install (banner printed)"
  fail=1
fi
if [[ $EUID -ne 0 && $rc -ne 1 ]]; then
  echo "FAIL: --preflight-only as non-root exited $rc, want 1 (must run as root)"
  fail=1
fi
grep -q -- '--preflight-only' <<<"$(bash install.sh --help)" \
  || { echo "FAIL: install.sh --help does not list --preflight-only"; fail=1; }

if [[ "$fail" -ne 0 ]]; then
  echo "RESULT: FAIL"
  exit 1
fi
echo "PASS: a fresh install stops on a small disk before changing anything (and before the installer asks anything), and the build swap fits the free space (GH #2612)"
