#!/usr/bin/env bash
# install/tests/test_install_os_gate.sh — a fresh install runs on Debian 13 only
# (owner, 2026-12-05: Ubuntu 24.04 and Debian 12 are no longer supported).
#
# Asserts install.sh ships:
#   1. check_install_os, run here: Debian 13 passes; Ubuntu 24.04, Debian 12,
#      another distribution and a missing os-release all stop the install.
#   2. preflight gates only a fresh install (no checkout yet), so a server
#      already installed on Ubuntu 24.04 can still re-run install.sh.
#
# Run from repo root:
#     bash install/tests/test_install_os_gate.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
fn() { awk -v F="$1" '$0 ~ ("^" F "\\(\\) \\{$") {f=1} f {print} f && /^}$/ {exit}' install.sh; }

# --- 1. check_install_os ---
src=$(fn check_install_os)
if [[ -z "$src" ]]; then
  echo "FAIL: check_install_os not defined in install.sh"
  fail=1
else
  eval "$src"
  _die() { echo "DIE: $*"; exit 3; }
  expect() { # want(pass|stop) ID VERSION_ID PRETTY_NAME
    local out rc
    out=$( (check_install_os "$2" "$3" "$4") 2>&1 ) && rc=0 || rc=$?
    if [[ "$1" == pass && $rc -ne 0 ]]; then
      echo "FAIL: $4 stopped the install: $out"; fail=1
    elif [[ "$1" == stop && $rc -eq 0 ]]; then
      echo "FAIL: $4 did not stop the install"; fail=1
    elif [[ "$1" == stop ]] && ! grep -q "Debian 13" <<<"$out"; then
      echo "FAIL: the message for $4 does not name Debian 13: $out"; fail=1
    fi
  }
  expect pass debian 13 "Debian GNU/Linux 13 (trixie)"
  expect stop ubuntu 24.04 "Ubuntu 24.04.3 LTS"
  expect stop debian 12 "Debian GNU/Linux 12 (bookworm)"
  expect stop rocky 9.4 "Rocky Linux 9.4"
  expect stop "" "" "unknown"
fi

# --- 2. fresh install only ---
fn preflight | grep -qE '\[\[ -d "\$REPO_DIR" \]\] \|\| check_install_os' \
  || { echo "FAIL: preflight doesn't gate the OS on a fresh install only"; fail=1; }

if [[ "$fail" -ne 0 ]]; then
  echo "RESULT: FAIL"
  exit 1
fi
echo "PASS: a fresh install runs on Debian 13 only; an existing install can still re-run install.sh"
