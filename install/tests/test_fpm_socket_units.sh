#!/usr/bin/env bash
# install/tests/test_fpm_socket_units.sh — systemd holds every PHP pool's
# sockets (jabali-fpm@<pool>.socket plus one unit per site socket); the pool's
# master inherits them.
#
# Static checks on the shipped units, scripts, profile, install.sh and the
# update unit sync, plus two scripts run against a temp root:
#
# Asserts:
#   1. jabali-fpm@.socket: ExecStartPre fpm-sockdir %i, ListenStream
#      /run/php/jabali-%i/fpm.sock, FileDescriptorName=fpm.sock, owned by the
#      www-data user and group with mode 0600, Backlog=511, RemoveOnStop=yes,
#      TriggerLimitIntervalSec=10s / TriggerLimitBurst=20 (finite), no %I, no
#      [Install], no Accept=yes.
#   2. jabali-fpm@.service: KillMode=mixed, KillSignal=SIGQUIT,
#      TimeoutStopSec=30s; ExecStartPost (pools not moved yet) stays;
#      [Unit] has StartLimitIntervalSec=60 and StartLimitBurst=5.
#   3. The jabali-fpm-app profile lets fpm-exec run fpm-listen-fds (rix).
#   4. fpm-exec, run with stubs: with LISTEN_FDS it runs
#      fpm-listen-fds <user> php-fpm<ver> with the same arguments as without.
#   5. fpm-pre-start, for a pool with sockets.conf: changes nothing in the
#      pool's directory and fails unless it is a root:www-data 0750 directory
#      (run with stat stubbed); fpm-pre-start, fpm-post-start and the agent
#      name the same sockets.conf path.
#   6. install.sh: install_jabali_slices installs fpm-sockdir, fpm-listen-fds
#      (0755) and jabali-fpm@.socket; provision_new_software installs them too,
#      with jabali-fpm@.service, before the phpMyAdmin pool; update.go's unit
#      sync copies the three.
#   7. The phpMyAdmin pool: no pid line, ExecStart through fpm-listen-fds,
#      sockets.conf with Sockets=jabali-fpm@pma.socket, and the skip path stops
#      the socket with the service. No master conf install.sh writes has a pid
#      line.
#   8. install_run_php_tmpfiles, run against a temp root: one
#      /etc/tmpfiles.d/php<ver>-fpm.conf per package file, holding
#      "d /run/php 0755 root root -"; other files ignored; a second run
#      changes nothing. main and provision_new_software call it; uninstall
#      removes only the files it wrote; the agent writes the same line.
#   9. uninstall stops the socket units before the services and removes the
#      socket template and the site socket units.
#  10. install.sh adds no account but the panel user to group www-data.
#
# Run from repo root:
#     bash install/tests/test_fpm_socket_units.sh
#
# Exit 0 = pass.
set -uo pipefail

cd "$(dirname "$0")/../.."

fail=0
failed() { echo "FAIL: $*"; fail=1; }
fn() { awk -v n="$1" '$0 == n "() {" {p=1} p {print} p && /^}$/ {exit}' install.sh; }
code() { grep -vE '^[[:space:]]*#' "$1"; }

work=$(mktemp -d "${TMPDIR:-/tmp}/fpm-socket-units.XXXXXX")
trap 'rm -rf "$work"' EXIT

# 1. The socket template.
sock=install/systemd/jabali-fpm@.socket
for line in \
  'ExecStartPre=/usr/local/libexec/jabali/fpm-sockdir %i' \
  'ListenStream=/run/php/jabali-%i/fpm.sock' \
  'FileDescriptorName=fpm.sock' \
  'SocketUser=www-data' \
  'SocketGroup=www-data' \
  'SocketMode=0600' \
  'Backlog=511' \
  'RemoveOnStop=yes' \
  'TriggerLimitIntervalSec=10s' \
  'TriggerLimitBurst=20'; do
  grep -qxF -- "$line" "$sock" || failed "$sock lacks: $line"
done
sock_code=$(code "$sock")
grep -qF '%I' <<<"$sock_code" && failed "$sock uses %I (pool names contain \"-\")"
grep -qxF '[Install]' <<<"$sock_code" && failed "$sock has an [Install] section"
grep -qiE '^Accept=(yes|true|1)' <<<"$sock_code" && failed "$sock accepts connections itself"
grep -qE '^TriggerLimit(IntervalSec|Burst)=0$' <<<"$sock_code" && failed "$sock turns the trigger limit off"
[[ $(grep -c '^SocketMode=' <<<"$sock_code") -eq 1 ]] || failed "$sock sets SocketMode more than once"

# 2. The service's stop.
svc=install/systemd/jabali-fpm@.service
for line in 'KillMode=mixed' 'KillSignal=SIGQUIT' 'TimeoutStopSec=30s' \
  'ExecStartPost=+/usr/local/libexec/jabali/fpm-post-start %i'; do
  grep -qxF -- "$line" "$svc" || failed "$svc lacks: $line"
done
# A master that keeps failing must end in "failed", so its sockets go.
svc_unit=$(awk '/^\[/ {p = ($0 == "[Unit]")} p' "$svc")
for line in 'StartLimitIntervalSec=60' 'StartLimitBurst=5'; do
  grep -qxF -- "$line" <<<"$svc_unit" || failed "$svc [Unit] lacks: $line"
done

# 3. The profile.
grep -qxE '[[:space:]]*/usr/local/libexec/jabali/fpm-listen-fds rix,' install/apparmor/usr.local.libexec.jabali.fpm-exec \
  || failed "the jabali-fpm-app profile has no '/usr/local/libexec/jabali/fpm-listen-fds rix,' rule"

# 4. fpm-exec, with and without passed sockets.
mkdir -p "$work/bin" "$work/run/jabali-fpm"
printf '8.4' >"$work/run/jabali-fpm/alice.phpver"
sed -e "s#/run/jabali-fpm/#$work/run/jabali-fpm/#g" \
  -e "s#/usr/local/libexec/jabali/fpm-listen-fds#$work/bin/fpm-listen-fds#g" \
  -e "s#/usr/sbin/php-fpm#$work/bin/php-fpm#g" \
  install/systemd/fpm-exec >"$work/fpm-exec"
printf '#!/usr/bin/env bash\necho "listen-fds $*"\n' >"$work/bin/fpm-listen-fds"
printf '#!/usr/bin/env bash\necho "php-fpm $*"\n' >"$work/bin/php-fpm8.4"
chmod +x "$work/fpm-exec" "$work/bin/fpm-listen-fds" "$work/bin/php-fpm8.4"
args="--nodaemonize --fpm-config /etc/jabali-panel/fpm/alice.conf"
out=$(env -u LISTEN_FDS "$work/fpm-exec" alice 2>&1)
[[ "$out" == "php-fpm $args" ]] || failed "fpm-exec without passed sockets ran: $out"
out=$(LISTEN_FDS=2 "$work/fpm-exec" alice 2>&1)
[[ "$out" == "listen-fds alice $work/bin/php-fpm8.4 $args" ]] || failed "fpm-exec with passed sockets ran: $out"

# 5. fpm-pre-start for a pool whose sockets systemd holds.
pre=install/systemd/fpm-pre-start
dropin_line='sockets_dropin="/etc/systemd/system/jabali-fpm@${user}.service.d/sockets.conf"'
grep -qxF -- "$dropin_line" "$pre" || failed "$pre does not decide on $dropin_line"
grep -qF '"/etc/systemd/system/jabali-fpm@${user}.service.d/sockets.conf"' install/systemd/fpm-post-start \
  || failed "fpm-post-start does not skip a pool with sockets.conf"
grep -qF 'socketsDropinName = "sockets.conf"' panel-agent/internal/commands/php_pool_sockets.go 2>/dev/null \
  || failed "the agent does not write the sockets.conf drop-in the scripts check"
branch=$(awk -v d="$dropin_line" '$0 == d {p=1; next} p && /^else$/ {exit} p {print}' "$pre")
if [[ -z "$branch" || "$branch" != 'if [[ -e "$sockets_dropin" ]]; then'* ]]; then
  failed "$pre has no 'if [[ -e \"\$sockets_dropin\" ]]; then ... else' branch after $dropin_line"
else
  if grep -qE '(^|[[:space:]])(chown|chmod|mkdir|rm|setfacl|install|mv|ln|touch)[[:space:]]' <<<"$branch"; then
    failed "$pre changes the directory of a pool with sockets.conf: $(grep -E '(chown|chmod|mkdir|rm|setfacl|install|mv|ln|touch) ' <<<"$branch" | tr -s ' ' | head -2)"
  fi
  check() { # check <stat output> <make: dir|link|none>
    local d="$work/pre/jabali-alice"
    rm -rf "$work/pre" && mkdir -p "$work/pre"
    case $2 in
      dir) mkdir "$d" ;;
      link) mkdir "$work/pre/target" && ln -s "$work/pre/target" "$d" ;;
    esac
    : >"$work/sockets.conf"
    (
      set -euo pipefail
      userrundir=$d sockets_dropin="$work/sockets.conf" user=alice
      stat() { printf '%s\n' "$STAT_OUT"; }
      STAT_OUT=$1
      eval "$branch"$'\nfi'
    ) 2>/dev/null
  }
  check "0:www-data 750" dir || failed "$pre refuses a root:www-data 0750 socket directory"
  check "1001:www-data 750" dir && failed "$pre accepts a socket directory not owned by root"
  check "0:alice 750" dir && failed "$pre accepts a socket directory of another group"
  check "0:www-data 770" dir && failed "$pre accepts a group-writable socket directory"
  check "0:www-data 750" link && failed "$pre accepts a symlink as the socket directory"
  check "0:www-data 750" none && failed "$pre accepts a missing socket directory"
fi

# 6. Installed on fresh install and on update.
slices=$(fn install_jabali_slices)
for f in fpm-sockdir fpm-listen-fds; do
  grep -qF "install -m 0755 \"\$REPO_DIR/install/systemd/$f\" /usr/local/libexec/jabali/$f" <<<"$slices" \
    || failed "install_jabali_slices does not install $f"
  grep -qF "install -m 0755 \` + repoDir + \`/install/systemd/$f /usr/local/libexec/jabali/$f" panel-api/cmd/server/update.go \
    || failed "update.go's unit sync does not copy $f"
done
grep -qF 'install -m 0644 "$REPO_DIR/install/systemd/jabali-fpm@.socket" /etc/systemd/system/jabali-fpm@.socket' <<<"$slices" \
  || failed "install_jabali_slices does not install jabali-fpm@.socket"
grep -qF 'install -m 0644 ` + repoDir + `/install/systemd/jabali-fpm@.socket /etc/systemd/system/jabali-fpm@.socket' panel-api/cmd/server/update.go \
  || failed "update.go's unit sync does not copy jabali-fpm@.socket"
fn provision_new_software >"$work/pns.sh"
helpers=$(grep -nE '^[[:space:]]*for _h in .*fpm-sockdir.*fpm-listen-fds' "$work/pns.sh" | head -1 | cut -d: -f1)
units=$(grep -nE '^[[:space:]]*for _u in jabali-fpm@\.service jabali-fpm@\.socket; do' "$work/pns.sh" | head -1 | cut -d: -f1)
pma=$(grep -n 'install_phpmyadmin_fpm_pool' "$work/pns.sh" | head -1 | cut -d: -f1)
[[ -n "$helpers" ]] || failed "provision_new_software does not install fpm-sockdir and fpm-listen-fds"
[[ -n "$units" ]] || failed "provision_new_software does not install jabali-fpm@.service and jabali-fpm@.socket"
if [[ -n "$helpers" && -n "$units" && -n "$pma" ]] && ((helpers > pma || units > pma)); then
  failed "provision_new_software converts the phpMyAdmin pool before it installs the socket units and helpers"
fi

# 7. The phpMyAdmin pool.
pmafn=$(fn install_phpmyadmin_fpm_pool)
awk '/fpm\/pma.conf <<FPMEOF/ {p=1; next} p && /^FPMEOF$/ {exit} p' <<<"$pmafn" >"$work/pma.conf"
[[ -s "$work/pma.conf" ]] || failed "install_phpmyadmin_fpm_pool writes no pma.conf"
grep -qE '^[[:space:]]*pid[[:space:]]*=' "$work/pma.conf" && failed "pma.conf still has a pid line"
grep -qxF 'ExecStart=/usr/local/libexec/jabali/fpm-listen-fds pma /usr/sbin/php-fpm${pma_phpver} --nodaemonize --fpm-config=/etc/jabali-panel/fpm/pma.conf' <<<"$pmafn" \
  || failed "the phpMyAdmin master does not start through fpm-listen-fds"
awk '/sockets.conf <<.SOCKETSEOF./ {p=1; next} p && /^SOCKETSEOF$/ {exit} p' <<<"$pmafn" >"$work/pma-sockets.conf"
grep -qxF '[Service]' "$work/pma-sockets.conf" && grep -qxF 'Sockets=jabali-fpm@pma.socket' "$work/pma-sockets.conf" \
  || failed "install_phpmyadmin_fpm_pool writes no sockets.conf with Sockets=jabali-fpm@pma.socket"
grep -qF 'cat > /etc/systemd/system/jabali-fpm@pma.service.d/sockets.conf' <<<"$pmafn" \
  || failed "the phpMyAdmin sockets.conf is not the pool's drop-in"
skip=$(awk '/if \[\[ ! -d "\$pma_root" \]\]; then/ {p=1} p {print} p && /return 0/ {exit}' <<<"$pmafn")
grep -qF 'systemctl stop jabali-fpm@pma.service jabali-fpm@pma.socket' <<<"$skip" \
  || failed "the skip path of the phpMyAdmin pool does not stop its socket with the service"
if grep -nE '^[[:space:]]*pid[[:space:]]*=[[:space:]]*/run/php' install.sh >/dev/null; then
  failed "install.sh still writes a pid line: $(grep -nE '^[[:space:]]*pid[[:space:]]*=' install.sh | head -2)"
fi

# 8. tmpfiles entries that keep /run/php root-owned.
fn install_run_php_tmpfiles >"$work/tf.raw"
if [[ ! -s "$work/tf.raw" ]]; then
  failed "install.sh has no install_run_php_tmpfiles()"
else
  mkdir -p "$work/usr/lib/tmpfiles.d" "$work/etc"
  sed -e "s#/usr/lib/tmpfiles.d/#$work/usr/lib/tmpfiles.d/#g" -e "s#/etc/tmpfiles.d#$work/etc/tmpfiles.d#g" "$work/tf.raw" >"$work/tf.sh"
  printf 'd /run/php 0755 www-data www-data -\n' >"$work/usr/lib/tmpfiles.d/php8.4-fpm.conf"
  printf 'd /run/php 0755 www-data www-data -\n' >"$work/usr/lib/tmpfiles.d/php7.4-fpm.conf"
  printf 'd /run/other 0755 root root -\n' >"$work/usr/lib/tmpfiles.d/other.conf"
  printf 'x\n' >"$work/usr/lib/tmpfiles.d/php-fpm.conf"
  run_tf() { bash -c "set -Eeuo pipefail; _ok() { :; }; _warn() { echo \"[warn] \$*\"; }; source '$work/tf.sh'; install_run_php_tmpfiles"; }
  run_tf || failed "install_run_php_tmpfiles failed"
  for v in 8.4 7.4; do
    f="$work/etc/tmpfiles.d/php$v-fpm.conf"
    grep -qxF 'd /run/php 0755 root root -' "$f" 2>/dev/null || failed "no override for php$v-fpm.conf: $(cat "$f" 2>/dev/null)"
    [[ $(grep -cvE '^[[:space:]]*(#|$)' "$f" 2>/dev/null) -eq 1 ]] || failed "the php$v-fpm.conf override holds more than the /run/php line"
    grep -q '^# Managed by jabali\.' "$f" 2>/dev/null || failed "the php$v-fpm.conf override has no '# Managed by jabali.' marker (uninstall looks for it)"
  done
  [[ ! -e "$work/etc/tmpfiles.d/other.conf" && ! -e "$work/etc/tmpfiles.d/php-fpm.conf" ]] || failed "install_run_php_tmpfiles wrote a file for a non php<ver>-fpm.conf entry"
  before=$(stat -c %Y "$work/etc/tmpfiles.d/php8.4-fpm.conf")
  sleep 1
  run_tf || failed "a second install_run_php_tmpfiles failed"
  [[ "$(stat -c %Y "$work/etc/tmpfiles.d/php8.4-fpm.conf")" == "$before" ]] || failed "a second run rewrote an unchanged override"
fi
grep -qxE '[[:space:]]*install_run_php_tmpfiles([[:space:]]+#.*)?' <<<"$(fn main)" || failed "main (fresh install) does not call install_run_php_tmpfiles"
grep -qxE '[[:space:]]*install_run_php_tmpfiles' "$work/pns.sh" || failed "provision_new_software (jabali update) does not call install_run_php_tmpfiles"
grep -qF '"d /run/php 0755 root root -\n"' panel-agent/internal/commands/php_version_install.go \
  || failed "php.version.install does not write the same /run/php line"

# 9. Uninstall.
un=$(fn uninstall)
sock_stop=$(grep -nF "'jabali-fpm@*.socket' 'jabali-fpm-site-*.socket'" <<<"$un" | head -1 | cut -d: -f1)
svc_stop=$(grep -nF "'jabali-fpm@*.service'" <<<"$un" | head -1 | cut -d: -f1)
if [[ -z "$sock_stop" ]]; then
  failed "uninstall does not stop the pool socket units"
elif [[ -n "$svc_stop" && "$sock_stop" -gt "$svc_stop" ]]; then
  failed "uninstall stops the pool services before their sockets"
fi
for f in /etc/systemd/system/jabali-fpm@.socket '/etc/systemd/system/jabali-fpm-site-*.socket'; do
  grep -qE "^[[:space:]]*rm -f +${f//\*/\\*}$" <<<"$un" || failed "uninstall does not remove $f"
done
grep -qF "grep -q '^# Managed by jabali\\.' \"\$_tf\" && rm -f \"\$_tf\"" <<<"$un" \
  || failed "uninstall does not remove the tmpfiles overrides it wrote"

# 10. No hosting account joins group www-data: install.sh adds only the panel
#     user to it. Continued lines are joined first.
while IFS= read -r cmd; do
  [[ "$cmd" == *'"$SERVICE_USER"'* ]] || failed "install.sh adds an account other than the panel user to www-data: $cmd"
done < <(sed -e ':a' -e '/\\$/N; s/\\\n//; ta' install.sh \
  | grep -E '^[[:space:]]*(useradd|usermod|gpasswd|adduser|groupmems)[[:space:]]' | grep -E '\bwww-data\b')

if [[ $fail -eq 0 ]]; then
  echo "PASS: systemd holds the PHP pool sockets; units, scripts, install and update agree"
fi
exit $fail
