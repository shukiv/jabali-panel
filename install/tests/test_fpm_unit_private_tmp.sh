#!/usr/bin/env bash
# install/tests/test_fpm_unit_private_tmp.sh — each account's PHP runs with
# its own /tmp and /var/tmp.
#
# Asserts, source-level, on install/systemd/jabali-fpm@.service:
#   1. [Service] has PrivateTmp=yes.
#   2. No other namespace directive was added with it: no ProtectSystem,
#      ProtectHome, ReadWritePaths or the other path directives.
#
# Run from repo root:
#     bash install/tests/test_fpm_unit_private_tmp.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

unit="install/systemd/jabali-fpm@.service"
fail=0

# The directives of the [Service] section only (comments dropped).
service=$(awk '/^\[/{s=$0} s=="[Service]" && !/^[[:space:]]*#/' "$unit")

if ! grep -qx 'PrivateTmp=yes' <<<"$service"; then
  echo "FAIL: $unit [Service] lacks PrivateTmp=yes"
  fail=1
fi

for d in ProtectSystem ProtectHome ReadWritePaths ReadOnlyPaths InaccessiblePaths BindPaths BindReadOnlyPaths; do
  if grep -qE "^${d}=" "$unit"; then
    echo "FAIL: $unit sets ${d}= (only PrivateTmp is wanted here)"
    fail=1
  fi
done

if [[ "$fail" -eq 0 ]]; then
  echo "PASS: test_fpm_unit_private_tmp"
fi
exit "$fail"
