#!/usr/bin/env bash
# install/tests/test_fpm_profile_opcache_file_cache.sh — the jabali-fpm-app
# AppArmor profile lets a pool reach its own OPcache file cache folder, and
# only through owner rules.
#
# An admin can turn on opcache.file_cache for one pool. Its folder,
# /var/cache/jabali/opcache/<pool>, is owned by the account, so every rule
# below the root carries `owner`: one account's PHP never reaches another's
# folder. The root itself is only listed (read), never written.
#
# Asserts:
#   1. The jabali-fpm-app profile block carries the three rules:
#        /var/cache/jabali/opcache/ r,
#        owner /var/cache/jabali/opcache/*/ rw,
#        owner /var/cache/jabali/opcache/*/** rwk,
#   2. No other rule in the block grants anything under /var/cache without
#      `owner` (the bare `/var/cache/jabali/opcache/ r,` excepted; deny rules
#      are fine).
#   3. When apparmor_parser and the system abstractions are present: the
#      shipped profile compiles.
#
# Run from repo root:
#     bash install/tests/test_fpm_profile_opcache_file_cache.sh
#
# Exit 0 = pass.
set -euo pipefail

cd "$(dirname "$0")/../.."

profile=install/apparmor/usr.local.libexec.jabali.fpm-exec
fail=0

block=$(awk '/^profile jabali-fpm-app /{on=1} on{print} on && /^}/{exit}' "$profile")
if [[ -z "$block" ]]; then
  echo "FAIL: profile jabali-fpm-app not found in $profile"
  exit 1
fi

# --- 1. The three rules are there. ---
for rule in \
  '/var/cache/jabali/opcache/ r,' \
  'owner /var/cache/jabali/opcache/*/ rw,' \
  'owner /var/cache/jabali/opcache/*/** rwk,'; do
  if ! awk -v r="$rule" '{sub(/^[[:space:]]+/, ""); sub(/[[:space:]]+$/, "")} $0 == r {found=1} END {exit !found}' <<<"$block"; then
    echo "FAIL: jabali-fpm-app lacks: $rule"
    fail=1
  fi
done

# --- 2. Nothing under /var/cache is granted without owner. ---
bad=$(awk '
  {line=$0; sub(/^[[:space:]]+/, "", line); sub(/[[:space:]]+$/, "", line)}
  line ~ /^#/ || line !~ /\/var\/cache/ {next}
  line ~ /^(owner|deny)[[:space:]]/ {next}
  line == "/var/cache/jabali/opcache/ r," {next}
  {print line}
' <<<"$block")
if [[ -n "$bad" ]]; then
  echo "FAIL: jabali-fpm-app grants /var/cache without owner:"
  echo "$bad"
  fail=1
fi

# --- 3. The profile compiles (where AppArmor's tools are installed). ---
if command -v apparmor_parser >/dev/null 2>&1 && [[ -f /etc/apparmor.d/tunables/global ]]; then
  if ! out=$(apparmor_parser --skip-kernel-load --skip-cache -I /etc/apparmor.d "$profile" 2>&1); then
    echo "FAIL: $profile does not compile:"
    echo "$out"
    fail=1
  fi
else
  echo "SKIP: apparmor_parser or /etc/apparmor.d/tunables/global missing; compile check skipped"
fi

if [[ $fail -ne 0 ]]; then
  exit 1
fi
echo "PASS: jabali-fpm-app reaches the OPcache file cache folder only through owner rules"
