#!/usr/bin/env bash
# install/tests/test_fpm_pre_start_opcache_dir.sh — fpm-pre-start empties a
# pool's OPcache file cache folder on every master start, and recreates it
# only when the slug's startup ini turns the file cache on.
#
# The test cuts opcache_file_cache_dir out of the script and runs it against a
# temp root. `install` is stubbed to drop -o/-g (the test runs unprivileged)
# and log them.
#
# Asserts:
#   1. Ini with the file_cache line: the folder is recreated empty, 0700,
#      owned by the pool's user; its parents by root. This slug's leftover
#      trash is gone; a longer slug's trash ("alice-php8.4") is not touched.
#   2. Ini without the line, or no ini: the folder is removed, not recreated.
#   3. The folder is a symlink: only the link goes; its target keeps its file.
#   4. A failed move returns non-zero and creates nothing (it never falls
#      through to install -d on the old folder).
#   5. The script calls it for /var/cache/jabali/opcache (the agent's root)
#      and a failure there doesn't fail the unit.
#
# Run from repo root:
#     bash install/tests/test_fpm_pre_start_opcache_dir.sh
#
# Exit 0 = pass.
set -euo pipefail

cd "$(dirname "$0")/../.."

script=install/systemd/fpm-pre-start
fn=$(awk '$0 == "opcache_file_cache_dir() {" {p=1} p {print} p && /^}$/ {exit}' "$script")
if [[ -z "$fn" ]]; then
  echo "FAIL: opcache_file_cache_dir() not found in $script"
  exit 1
fi
eval "$fn"

work=$(mktemp -d "${TMPDIR:-/tmp}/fpm-pre-start-opcache.XXXXXX")
trap 'rm -rf "$work"' EXIT

install() {
  local args=()
  while (($#)); do
    case $1 in
      -o | -g) printf '%s %s ' "$1" "$2" >>"$work/install.log"; shift 2 ;;
      *) args+=("$1"); shift ;;
    esac
  done
  printf '%s\n' "${args[*]}" >>"$work/install.log"
  command install "${args[@]}"
}

root="$work/cache/jabali/opcache"
ini="$work/30-jabali-opcache.ini"
fail=0
failed() { echo "FAIL: $*"; fail=1; }

seed() {
  mkdir -p "$root/alice/abc/home" "$root/.trash-alice-123/x" "$root/.trash-alice-php8.4-456"
  echo stale >"$root/alice/abc/home/index.php.bin"
  : >"$work/install.log"
}

# --- 1. On: emptied and recreated. ---
seed
printf 'opcache.memory_consumption=768\nopcache.file_cache=%s\nopcache.file_cache_consistency_checks=1\nopcache.jit=disable\n' "$root/alice" >"$ini"
opcache_file_cache_dir "$root" alice "$ini" alice alicegrp || failed "on: returned non-zero"
[[ -d "$root/alice" && ! -L "$root/alice" ]] || failed "on: folder not recreated"
[[ -z "$(ls -A "$root/alice" 2>/dev/null)" ]] || failed "on: folder not emptied"
[[ "$(stat -c %a "$root/alice")" == 700 ]] || failed "on: folder mode $(stat -c %a "$root/alice"), want 700"
[[ "$(stat -c %a "$root")" == 711 ]] || failed "on: root mode $(stat -c %a "$root"), want 711"
grep -qxF -- "-o root -g root -d -m 0711 $work/cache/jabali $root" "$work/install.log" || failed "on: parents not root-owned: $(cat "$work/install.log")"
grep -qxF -- "-o alice -g alicegrp -d -m 0700 $root/alice" "$work/install.log" || failed "on: folder not owned by the pool's user: $(cat "$work/install.log")"
[[ ! -e "$root/.trash-alice-123" ]] || failed "on: leftover trash kept"
[[ -d "$root/.trash-alice-php8.4-456" ]] || failed "on: another slug's trash removed"
if compgen -G "$root/.trash-alice-[0-9]*" >/dev/null; then
  failed "on: trash left behind: $(ls -A "$root")"
fi

# --- 2. Off, or no ini: removed, not recreated. ---
for case in off none; do
  seed
  if [[ $case == off ]]; then
    printf 'opcache.memory_consumption=768\n' >"$ini"
  else
    rm -f "$ini"
  fi
  opcache_file_cache_dir "$root" alice "$ini" alice alicegrp || failed "$case: returned non-zero"
  [[ ! -e "$root/alice" && ! -L "$root/alice" ]] || failed "$case: folder kept"
  [[ ! -s "$work/install.log" ]] || failed "$case: install ran: $(cat "$work/install.log")"
done

# A line for another folder doesn't count.
seed
printf 'opcache.file_cache=/tmp\n' >"$ini"
opcache_file_cache_dir "$root" alice "$ini" alice alicegrp || failed "other path: returned non-zero"
[[ ! -e "$root/alice" ]] || failed "other path: folder created"

# --- 3. Symlink: only the link goes. ---
seed
rm -rf "$root/alice"
mkdir -p "$work/elsewhere"
echo keep >"$work/elsewhere/keep.txt"
ln -s "$work/elsewhere" "$root/alice"
printf 'opcache.file_cache=%s\n' "$root/alice" >"$ini"
opcache_file_cache_dir "$root" alice "$ini" alice alicegrp || failed "symlink: returned non-zero"
[[ -f "$work/elsewhere/keep.txt" ]] || failed "symlink: the target lost its file"
[[ -d "$root/alice" && ! -L "$root/alice" ]] || failed "symlink: not replaced by a real folder"

# --- 4. A failed move stops before install. ---
seed
printf 'opcache.file_cache=%s\n' "$root/alice" >"$ini"
mv() { return 1; }
if opcache_file_cache_dir "$root" alice "$ini" alice alicegrp; then
  failed "failed mv: returned zero"
fi
unset -f mv
[[ ! -s "$work/install.log" ]] || failed "failed mv: install ran: $(cat "$work/install.log")"
[[ -f "$root/alice/abc/home/index.php.bin" ]] || failed "failed mv: the folder was touched"

# --- 5. The call site. ---
# shellcheck disable=SC2016 # literal $user: the script's own text
grep -qF 'opcache_file_cache_dir /var/cache/jabali/opcache "$user" \' "$script" || failed "the script doesn't call it for /var/cache/jabali/opcache"
# shellcheck disable=SC2016
grep -qF '|| echo "fpm-pre-start: OPcache file cache folder for $user not prepared' "$script" || failed "a failure would fail the unit"
grep -qF 'opcacheFileCacheRoot = "/var/cache/jabali/opcache"' panel-agent/internal/commands/php_pool_opcache_ini.go || failed "the agent renders another root"

if [[ $fail -ne 0 ]]; then
  exit 1
fi
echo "PASS: fpm-pre-start empties the OPcache file cache folder and recreates it only when on"
