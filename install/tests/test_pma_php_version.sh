#!/usr/bin/env bash
# The phpMyAdmin/Adminer FPM pool follows an installed PHP version.
set -euo pipefail

cd "$(dirname "$0")/../.."

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

helper=$(awk '$0 == "_pma_php_version() {", /^}/' install.sh)
if [[ -z "$helper" ]]; then
  echo "FAIL: _pma_php_version helper not found"
  exit 1
fi

cat >"$tmp/harness.sh" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
_die() { echo "DIE: $*" >&2; return 1; }
EOF
printf '%s\n' "$helper" >>"$tmp/harness.sh"
source "$tmp/harness.sh"

fail=0
expect_version() {
  local name="$1" want="$2" installed="$3" pin="$4" configured="$5"
  local sbin="$tmp/$name/sbin" pin_file="$tmp/$name/pin" got
  mkdir -p "$sbin"
  : >"$pin_file"
  [[ -z "$pin" ]] || printf '%s\n' "$pin" >"$pin_file"
  local version
  for version in $installed; do : >"$sbin/php-fpm$version"; chmod +x "$sbin/php-fpm$version"; done
  if ! got=$(JABALI_PHP_VERSIONS="$configured" _pma_php_version "$sbin" "$pin_file" 2>"$tmp/$name/err"); then
    echo "FAIL: $name: helper failed, want $want"
    fail=1
  elif [[ "$got" != "$want" ]]; then
    echo "FAIL: $name: got $got, want $want"
    fail=1
  fi
}

expect_version configured_85 8.5 '8.5' '' '8.5'
expect_version prefers_84_when_installed 8.4 '8.4 8.5' '' '8.4 8.5'
expect_version configured_last 8.4 '8.3 8.4' '' '8.3 8.4'
expect_version valid_pin 8.3 '8.3 8.4' '8.3' '8.4'
expect_version stale_pin_falls_back 8.5 '8.5' '8.4' '8.4'
expect_version junk_pin_ignored 8.5 '8.5' '8.4;rm' '8.5'

mkdir -p "$tmp/none/sbin"
: >"$tmp/none/pin"
if JABALI_PHP_VERSIONS=8.5 _pma_php_version "$tmp/none/sbin" "$tmp/none/pin" 2>"$tmp/none/err"; then
  echo "FAIL: no installed PHP-FPM should fail"
  fail=1
elif ! grep -q 'JABALI_PHP_VERSIONS' "$tmp/none/err"; then
  echo "FAIL: no-installed-version error must name JABALI_PHP_VERSIONS"
  fail=1
fi

# The pool must use the selected version and repair permissions at each level.
pool=$(awk '$0 == "install_phpmyadmin_fpm_pool() {", /^}/' install.sh)
if grep -q 'pma_phpver="8.4"' <<<"$pool"; then
  echo 'FAIL: install_phpmyadmin_fpm_pool still pins pma_phpver="8.4"'
  fail=1
fi
for path in '"/etc/php/${pma_phpver}"' '"/etc/php/${pma_phpver}/fpm"' '"/etc/php/${pma_phpver}/fpm/pool.d"'; do
  if ! grep -Fq "install -d -m 0755 -o root -g root $path" <<<"$pool"; then
    echo "FAIL: pool does not install directory level with mode 0755 and root ownership: $path"
    fail=1
  fi
done
if ! grep -Fq 'for _stale_pool in /etc/php/*/fpm/pool.d/jabali-pma.conf' <<<"$pool" \
   || ! grep -Fq '"$_stale_pool"' <<<"$pool"; then
  echo "FAIL: pool does not remove obsolete PHP-versioned pma pool configs"
  fail=1
fi
# ExecStart goes through the fpm-listen-fds wrapper; the selected version must
# still be the php-fpm binary it execs.
if ! grep -E '^ExecStart=(/usr/local/libexec/jabali/fpm-listen-fds pma )?/usr/sbin/php-fpm\$\{pma_phpver\}( |$)' <<<"$pool" >/dev/null \
   || ! grep -Fq 'systemctl restart jabali-fpm@pma.service' <<<"$pool"; then
  echo "FAIL: selected PHP version is not applied by restarting the pma unit"
  fail=1
fi

if [[ "$fail" -eq 0 ]]; then
  echo "PASS: phpMyAdmin FPM PHP version selection and pool directory modes"
fi
exit "$fail"
