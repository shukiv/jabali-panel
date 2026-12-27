#!/usr/bin/env bash
# install/tests/test_fpm_runtime_files.sh — the per-user FPM start scripts
# keep the files root writes in root-owned places.
#
# fpm-pre-start and fpm-post-start run as root (ExecStartPre/ExecStartPost
# "+"); /run/php/jabali-<user> belongs to the pool's user. Static checks on
# the scripts' code (comment lines stripped):
#
# Asserts:
#   1. fpm-pre-start writes, chowns or chmods nothing under "$userrundir/".
#   2. fpm-pre-start publishes the PHP version in /run/jabali-fpm, a root-owned
#      0755 directory: a mktemp file in that directory, chmod 0444, then
#      mv -fT onto /run/jabali-fpm/<user>.phpver.
#   3. fpm-exec reads /run/jabali-fpm/<user>.phpver, not the old path, and
#      keeps its X.Y format check.
#   4. The fpm-exec AppArmor profile allows reading /run/jabali-fpm/*.phpver
#      and has no rule for the old path.
#   5. fpm-post-start runs every setfacl through setpriv as the pool's user,
#      resolved from the pool config.
#   6. provision_new_software (every jabali update) reloads the AppArmor
#      profiles before it installs the new FPM helpers, so an fpm-exec that
#      reads the new path never runs under a profile that predates it.
#   7. fpm-pre-start makes /run/php root:root 0755 before it touches anything
#      under /run/php (the php-fpm packages' tmpfiles entry makes it
#      www-data-owned at boot and on each package upgrade).
#   8. fpm-pre-start's runtime dir block for a pool without sockets.conf
#      (the branch that makes the directory the pool user's), run against a
#      temp root: an entry
#      at /run/php/jabali-<user> that is a symlink or a file is removed, not
#      followed (the link's target keeps its contents), and a real directory
#      is created in its place. A directory owned by neither root nor the
#      pool's user is recreated empty, its links not followed. A directory
#      owned by the pool's user is kept. (The test runs unprivileged: the
#      pool's user is the test's own user, or root to make the test's
#      directory a foreign one.)
#   9. install/apt/90jabali-run-php holds the DPkg::Post-Invoke line that
#      makes /run/php root:root 0755 again after an apt run (a php<ver>-fpm
#      upgrade applies the package's tmpfiles entry, www-data-owned); apt-config
#      reads it as that one command, when apt-config is present. The command
#      exits 0 whether /run/php is absent (and leaves it absent) or present.
#  10. install.sh installs it root:root 0644 as
#      /etc/apt/apt.conf.d/90jabali-run-php from install_run_php_apt_hook,
#      which provision_new_software (jabali update) and main (fresh install)
#      both call; uninstall removes it.
#
# Run from repo root:
#     bash install/tests/test_fpm_runtime_files.sh
#
# Exit 0 = pass.
set -euo pipefail

cd "$(dirname "$0")/../.."

pre=install/systemd/fpm-pre-start
exe=install/systemd/fpm-exec
post=install/systemd/fpm-post-start
profile=install/apparmor/usr.local.libexec.jabali.fpm-exec

fail=0
failed() { echo "FAIL: $*"; fail=1; }

code() { grep -vE '^[[:space:]]*#' "$1"; }
pre_code=$(code "$pre")
exe_code=$(code "$exe")
post_code=$(code "$post")
profile_code=$(code "$profile")

# 1. Nothing under the pool user's runtime dir.
if grep -Eq '\$\{?userrundir\}?/' <<<"$pre_code"; then
  failed "$pre still writes or changes a file under \$userrundir/: $(grep -E '\$\{?userrundir\}?/' <<<"$pre_code" | tr -s ' ' | head -3)"
fi

# 2. The version file: root-owned directory, temp file, rename.
grep -qxF 'phpverdir=/run/jabali-fpm' <<<"$pre_code" \
  || failed "$pre has no phpverdir=/run/jabali-fpm"
grep -qF 'install -d -m 0755 -o root -g root "$phpverdir"' <<<"$pre_code" \
  || failed "$pre doesn't create \$phpverdir root-owned, mode 0755"
grep -qF 'phpvertmp=$(mktemp "$phpverdir/' <<<"$pre_code" \
  || failed "$pre doesn't write the version to a mktemp file in \$phpverdir"
grep -qF "printf '%s' \"\$ver\" > \"\$phpvertmp\"" <<<"$pre_code" \
  || failed "$pre doesn't write \$ver into the temp file"
grep -qF 'chmod 0444 "$phpvertmp"' <<<"$pre_code" \
  || failed "$pre doesn't make the temp file 0444"
grep -qF 'mv -fT -- "$phpvertmp" "$phpverdir/${user}.phpver"' <<<"$pre_code" \
  || failed "$pre doesn't mv -fT the temp file onto \$phpverdir/\${user}.phpver"

# 3. fpm-exec reads the new file only.
grep -qF 'verfile="/run/jabali-fpm/${user}.phpver"' <<<"$exe_code" \
  || failed "$exe doesn't read /run/jabali-fpm/\${user}.phpver"
if grep -q 'phpver' <<<"$(grep -F '/run/php/' <<<"$exe_code")"; then
  failed "$exe still reads a version file under /run/php"
fi
grep -qF '[[ "$ver" =~ ^[0-9]+\.[0-9]+$ ]]' <<<"$exe_code" \
  || failed "$exe lost its X.Y check on the version"

# 4. AppArmor: the narrow read rule, and no rule for the old file.
grep -qxE '[[:space:]]*/run/jabali-fpm/\*\.phpver r,' <<<"$profile_code" \
  || failed "$profile has no '/run/jabali-fpm/*.phpver r,' rule"
if grep -qF '/run/php/jabali-*/phpver' <<<"$profile_code"; then
  failed "$profile still has a rule for /run/php/jabali-*/phpver"
fi

# 5. Every setfacl in fpm-post-start runs as the pool's user.
acl_lines=$(grep -E 'setfacl[[:space:]]+-' <<<"$post_code" || true)
if [[ -z "$acl_lines" ]]; then
  failed "$post has no setfacl call"
fi
while IFS= read -r line; do
  [[ -n "$line" ]] || continue
  if ! grep -qE 'setpriv --reuid="\$os_user" --regid="\$os_group" --clear-groups -- setfacl ' <<<"$line"; then
    failed "$post runs setfacl other than through setpriv as the pool user: $(tr -s ' ' <<<"$line")"
  fi
done <<<"$acl_lines"
grep -qF 'poolfile="/etc/php/${ver}/fpm/pool.d/jabali-${user}.conf"' <<<"$post_code" \
  || failed "$post doesn't read the pool config"
grep -qF "os_user=\$(awk -F= '/^[[:space:]]*user[[:space:]]*=/" <<<"$post_code" \
  || failed "$post doesn't take the pool's user from the pool config"

# 6. Update order: profiles reloaded before the new helpers land.
provision=$(awk '/^provision_new_software\(\) \{/,/^}/' install.sh)
apply_line=$(grep -nF 'apply_apparmor_profiles 0' <<<"$provision" | head -1 | cut -d: -f1 || true)
helpers_line=$(grep -nF 'for _h in fpm-pre-start fpm-exec fpm-post-start' <<<"$provision" | head -1 | cut -d: -f1 || true)
if [[ -z "$helpers_line" ]]; then
  failed "provision_new_software no longer installs the FPM helpers"
elif [[ -z "$apply_line" || "$apply_line" -gt "$helpers_line" ]]; then
  failed "provision_new_software installs the FPM helpers before it reloads the AppArmor profiles"
fi

# 7. /run/php is root:root 0755 before anything under it is touched.
runphp_line=$(grep -nxF 'install -d -m 0755 -o root -g root /run/php' <<<"$pre_code" | head -1 | cut -d: -f1 || true)
first_under=$(grep -nE '/run/php/|\$\{?userrundir\}?' <<<"$pre_code" | head -1 | cut -d: -f1 || true)
if [[ -z "$runphp_line" ]]; then
  failed "$pre doesn't make /run/php root:root 0755 (install -d -m 0755 -o root -g root /run/php)"
elif [[ -n "$first_under" && "$first_under" -lt "$runphp_line" ]]; then
  failed "$pre touches a path under /run/php before it makes /run/php root-owned"
fi

# 8. The runtime dir block, run against a temp root.
# The block runs in the branch for a pool without sockets.conf, indented:
# cut it from its first test of the path to its mkdir, and set userrundir
# the way the script does.
block_start='if [[ -L "$userrundir" || ( -e "$userrundir" && ! -d "$userrundir" ) ]]; then'
block=$(awk -v start="$block_start" '{ line = $0; sub(/^[[:space:]]+/, "", line) } line == start {p=1} p {print} p && line == "mkdir -p \"$userrundir\"" {exit}' "$pre")
if ! grep -qxF 'userrundir="/run/php/jabali-${user}"' <<<"$pre_code" \
  || [[ -z "$block" || "$block" != *'mkdir -p "$userrundir"' ]]; then
  failed "$pre has no userrundir=\"/run/php/jabali-\${user}\" ... mkdir -p \"\$userrundir\" block"
else
  block='userrundir="/run/php/jabali-${user}"'$'\n'"$block"
  work=$(mktemp -d "${TMPDIR:-/tmp}/fpm-runtime-files.XXXXXX")
  trap 'rm -rf "$work"' EXIT
  from=/run/php/ to="$work/run/php/"
  block=${block//"$from"/"$to"}
  me=$(id -un)
  run_block() { (set -euo pipefail; user=alice; os_user=${1:-$me}; eval "$block") 2>/dev/null; }
  dir="$work/run/php/jabali-alice"

  mkdir -p "$work/run/php" "$work/target"
  echo keep > "$work/target/keep"
  ln -s "$work/target" "$dir"
  if ! run_block || [[ -L "$dir" || ! -d "$dir" ]]; then
    failed "a symlink at /run/php/jabali-<user> is not replaced by a real directory"
  fi
  [[ "$(cat "$work/target/keep" 2>/dev/null)" == keep ]] \
    || failed "the symlink's target was changed"
  rm -rf "$dir"

  echo stray > "$dir"
  if ! run_block || [[ ! -d "$dir" ]]; then
    failed "a file at /run/php/jabali-<user> is not replaced by a real directory"
  fi
  rm -rf "$dir"

  mkdir -p "$dir"
  echo live > "$dir/fpm.pid"
  if ! run_block || [[ "$(cat "$dir/fpm.pid" 2>/dev/null)" != live ]]; then
    failed "a runtime directory owned by the pool's user is not kept"
  fi
  rm -rf "$dir"

  if [[ $(id -u) -ne 0 ]]; then
    mkdir -p "$dir"
    echo planted > "$dir/stray"
    ln -s "$work/target/keep" "$dir/fpm.pid"
    if ! run_block root || [[ -L "$dir" || ! -d "$dir" || -e "$dir/stray" || -e "$dir/fpm.pid" ]]; then
      failed "a runtime directory owned by neither root nor the pool's user is not recreated empty"
    fi
    [[ "$(cat "$work/target/keep" 2>/dev/null)" == keep ]] \
      || failed "a link inside a foreign runtime directory was followed"
  fi
fi

# 9. The apt hook file.
apt_src=install/apt/90jabali-run-php
apt_cmd='if [ -d /run/php ]; then install -d -m 0755 -o root -g root /run/php; fi || true'
if ! grep -qxF -- "DPkg::Post-Invoke { \"$apt_cmd\"; };" "$apt_src" 2>/dev/null; then
  failed "$apt_src is missing or lacks: DPkg::Post-Invoke { \"$apt_cmd\"; };"
else
  if command -v apt-config >/dev/null 2>&1; then
    apt_dump=$(apt-config -c "$apt_src" dump 2>/dev/null || true)
    grep -qxF -- "DPkg::Post-Invoke:: \"$apt_cmd\";" <<<"$apt_dump" \
      || failed "apt-config does not read $apt_src as that one DPkg::Post-Invoke command"
  fi
  apt_work=$(mktemp -d "${TMPDIR:-/tmp}/fpm-runtime-apt.XXXXXX")
  trap 'rm -rf "${work:-}" "$apt_work"' EXIT
  from=/run/php to="$apt_work/run/php"
  cmd=${apt_cmd//"$from"/"$to"}
  sh -c "$cmd" 2>/dev/null || failed "the hook command fails apt when /run/php is absent"
  [[ ! -e "$apt_work/run/php" ]] || failed "the hook command creates a missing /run/php"
  mkdir -p "$apt_work/run/php"
  chmod 0700 "$apt_work/run/php"
  sh -c "$cmd" 2>/dev/null || failed "the hook command fails apt when /run/php is present"
  if [[ $(id -u) -eq 0 && "$(stat -c '%U:%G %a' "$apt_work/run/php")" != "root:root 755" ]]; then
    failed "the hook command does not make /run/php root:root 0755"
  fi
fi

# 10. install.sh installs it on fresh install and on update.
hook_fn=$(awk '/^install_run_php_apt_hook\(\) \{$/,/^\}$/' install.sh)
if [[ -z "$hook_fn" ]]; then
  failed "install.sh has no install_run_php_apt_hook()"
else
  grep -qF 'local src="${REPO_DIR:-/opt/jabali-panel}/install/apt/90jabali-run-php"' <<<"$hook_fn" \
    || failed "install_run_php_apt_hook doesn't take install/apt/90jabali-run-php from the repo"
  grep -qxF '  local dst=/etc/apt/apt.conf.d/90jabali-run-php' <<<"$hook_fn" \
    || failed "install_run_php_apt_hook doesn't install /etc/apt/apt.conf.d/90jabali-run-php"
  grep -qF 'install -m 0644 -o root -g root "$src" "$dst"' <<<"$hook_fn" \
    || failed "install_run_php_apt_hook doesn't install the file root:root 0644"
fi
provision_calls=$(grep -cxE '[[:space:]]*install_run_php_apt_hook' <<<"$provision" || true)
[[ "$provision_calls" -ge 1 ]] || failed "provision_new_software (jabali update) doesn't call install_run_php_apt_hook"
main_fn=$(awk '/^main\(\) \{$/,/^\}$/' install.sh)
main_calls=$(grep -cxE '[[:space:]]*install_run_php_apt_hook([[:space:]]+#.*)?' <<<"$main_fn" || true)
[[ "$main_calls" -ge 1 ]] || failed "main (fresh install) doesn't call install_run_php_apt_hook"
grep -qE '^[[:space:]]*rm -f +/etc/apt/apt.conf.d/90jabali-run-php$' install.sh \
  || failed "uninstall doesn't remove /etc/apt/apt.conf.d/90jabali-run-php"

if [[ $fail -eq 0 ]]; then
  echo "PASS: FPM start scripts keep root's writes in root-owned places"
fi
exit $fail
