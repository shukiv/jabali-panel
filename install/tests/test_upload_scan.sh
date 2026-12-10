#!/usr/bin/env bash
# install/tests/test_upload_scan.sh: Snuffleupagus runs jabali-upload-scan on
# every file uploaded to PHP (20-upload-scan.rules). Exit 1 = a YARA rule
# matched (PHP stops the request in enforce mode); anything else must exit 0 so
# a scanner problem never blocks an upload.
#
# Asserts (fake yr + logger, no host mutation):
#   1. a match exits 1 and logs the rule names and a cleaned file name; no match,
#      other yr output, a yr error, missing/empty rules, missing yr or file all
#      exit 0; it runs
#      with Snuffleupagus's bare environment (no PATH);
#   2. yr gets the compiled public set, one thread, a timeout and a size cap;
#   3. the rule names the installed script; install.sh installs it before the
#      bundle sync on install and update, only when it changed; the fpm
#      AppArmor profile runs it in a child profile, so tenant PHP itself still
#      can't start yr or logger.
#
# Run from repo root:
#     bash install/tests/test_upload_scan.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
scan=$PWD/install/maldet/jabali-upload-scan
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

cat >"$tmp/yr" <<'EOF'
#!/bin/bash
# fake yr: prints a match line for a file holding EVIL, fails on BROKEN.
echo "$*" >>"$YRLOG"
f=${!#}
grep -q BROKEN "$f" && { echo "error: scan failed" >&2; exit 1; }
grep -q NOISE "$f" && { echo "1 file(s) scanned"; echo "warning: slow rule"; }
grep -q EVIL "$f" && { echo "sb_gen:WEBSHELL_A $f"; echo "rfxn:php_b $f"; }
exit 0
EOF
cat >"$tmp/logger" <<'EOF'
#!/bin/bash
printf '%s\n' "$*" >>"$LOGLOG"
EOF
chmod +x "$tmp/yr" "$tmp/logger"
echo compiled >"$tmp/upload.yarc"
: >"$tmp/empty.yarc"
echo '<?php EVIL ?>' >"$tmp/evil"
echo 'just a picture' >"$tmp/clean"
echo 'EVIL BROKEN' >"$tmp/broken"
echo 'NOISE' >"$tmp/noise"
YRLOG=$tmp/yr.log LOGLOG=$tmp/log.log

# Snuffleupagus passes exactly these four variables and nothing else.
runs() { # runs <rules> <yr> <file...>
  local rules=$1 yr=$2; shift 2
  env -i YRLOG="$YRLOG" LOGLOG="$LOGLOG" \
    JABALI_UPLOAD_SCAN_RULES="$rules" JABALI_UPLOAD_SCAN_YR="$yr" JABALI_UPLOAD_SCAN_LOGGER="$tmp/logger" \
    SP_FILENAME="$(printf 'sh"ell\n.php')" SP_FILESIZE=14 SP_REMOTE_ADDR=192.0.2.1 SP_CURRENT_FILE=/home/u/domains/d/public_html/up.php \
    "$scan" "$@"
}
rc() { local r=0; "$@" || r=$?; echo "$r"; }

# --- 1 ---
[[ "$(rc runs "$tmp/upload.yarc" "$tmp/yr" "$tmp/evil")" == 1 ]] || { echo "FAIL: a YARA match must exit 1"; fail=1; }
log=$(cat "$LOGLOG" 2>/dev/null || true)
grep -qF -- '-t jabali-upload-scan' <<<"$log" || { echo "FAIL: a match must be logged as jabali-upload-scan: $log"; fail=1; }
grep -qF 'rules=sb_gen:WEBSHELL_A,rfxn:php_b' <<<"$log" || { echo "FAIL: the log must name the matched rules: $log"; fail=1; }
grep -qF 'file="sh?ell?.php"' <<<"$log" || { echo "FAIL: the file name must be logged without quotes or newlines: $log"; fail=1; }
[[ $(wc -l <<<"$log") -eq 1 ]] || { echo "FAIL: one match must be one log line"; fail=1; }

: >"$LOGLOG"
[[ "$(rc runs "$tmp/upload.yarc" "$tmp/yr" "$tmp/clean")" == 0 ]] || { echo "FAIL: no match must exit 0"; fail=1; }
[[ "$(rc runs "$tmp/upload.yarc" "$tmp/yr" "$tmp/broken")" == 0 ]] || { echo "FAIL: a yr error must exit 0 (never block on a scanner problem)"; fail=1; }
[[ "$(rc runs "$tmp/upload.yarc" "$tmp/yr" "$tmp/noise")" == 0 ]] || { echo "FAIL: only namespace:rule lines are matches; other output must exit 0"; fail=1; }
[[ ! -s "$LOGLOG" ]] || { echo "FAIL: only a match is logged: $(cat "$LOGLOG")"; fail=1; }

: >"$YRLOG"
for c in "$tmp/no.yarc|$tmp/yr|$tmp/evil" "$tmp/empty.yarc|$tmp/yr|$tmp/evil" "$tmp/upload.yarc|$tmp/no-yr|$tmp/evil" \
         "$tmp/upload.yarc|$tmp/yr|$tmp/no-file" "$tmp/upload.yarc|$tmp/yr|$tmp"; do
  IFS='|' read -r r y f <<<"$c"
  [[ "$(rc runs "$r" "$y" "$f")" == 0 ]] || { echo "FAIL: must exit 0 for rules=$r yr=$y file=$f"; fail=1; }
done
[[ "$(rc runs "$tmp/upload.yarc" "$tmp/yr")" == 0 ]] || { echo "FAIL: no file argument must exit 0"; fail=1; }
[[ ! -s "$YRLOG" ]] || { echo "FAIL: yr must not run without rules, a scanner or a regular file: $(cat "$YRLOG")"; fail=1; }

# --- 2 ---
runs "$tmp/upload.yarc" "$tmp/yr" "$tmp/clean" || true
args=$(tail -n1 "$YRLOG")
for want in '^scan ' ' -C ' ' -p 1 ' ' -a 10 ' ' -z 16777216 ' " $tmp/upload.yarc $tmp/clean\$"; do
  grep -qE -- "$want" <<<"$args" || { echo "FAIL: yr args lack /$want/: $args"; fail=1; }
done

# --- 3 ---
rule=install/snuffleupagus/rules/20-upload-scan.rules
grep -qxF 'sp.upload_validation.script("/usr/local/libexec/jabali/jabali-upload-scan").enable();' "$rule" \
  || { echo "FAIL: $rule must enable the installed script"; fail=1; }
if grep -q '\.drop()' "$rule"; then echo "FAIL: upload_validation has no .drop()"; fail=1; fi

# ensure_upload_scan_hook installs the script, 0755, and leaves an equal copy alone.
eval "$(awk '/^ensure_upload_scan_hook\(\) *\{/{on=1} on{print} on && /^}/{exit}' install.sh)"
dst=$tmp/libexec/jabali-upload-scan
ensure_upload_scan_hook "$scan" "$dst"
cmp -s "$scan" "$dst" && [[ "$(stat -c %a "$dst")" == 755 ]] || { echo "FAIL: ensure_upload_scan_hook must install the script 0755"; fail=1; }
before=$(stat -c %i "$dst")
ensure_upload_scan_hook "$scan" "$dst"
[[ "$(stat -c %i "$dst")" == "$before" ]] || { echo "FAIL: an unchanged script must not be replaced (a PHP upload may be exec'ing it)"; fail=1; }

fnbody() { awk -v f="$1" 'on && /^[a-z_]+\(\) *\{/ {exit} $0 ~ "^"f"\\(\\)" {on=1} on {print}' install.sh; }
for f in install_snuffleupagus provision_new_software; do
  order=$(fnbody "$f" | grep -oE '^\s+(ensure_upload_scan_hook|ensure_snuffleupagus_bundle_synced)' | tr -d ' ' | tr '\n' ' ')
  [[ "$order" == "ensure_upload_scan_hook ensure_snuffleupagus_bundle_synced " ]] \
    || { echo "FAIL: $f must install the script before the bundle sync (got: $order)"; fail=1; }
done

# Tenant PHP runs the script in a child profile: the worker itself must not
# gain yr or logger (an enforced profile lets PHP start only sh and cat).
profile=install/apparmor/usr.local.libexec.jabali.fpm-exec
block=$(awk '/^profile jabali-fpm-app /{on=1} on{print} on && /^}/{exit}' "$profile")
child=$(awk '/^  profile upload_scan /{on=1} on{print} on && /^  }/{exit}' "$profile")
grep -qxF '  /usr/local/libexec/jabali/jabali-upload-scan Cx -> upload_scan,' <<<"$block" \
  || { echo "FAIL: jabali-fpm-app must run the script in its upload_scan child"; fail=1; }
parent=$(grep -v -F -x -f <(printf '%s\n' "$child") <<<"$block")
for bin in /usr/local/bin/yr /usr/bin/logger /var/lib/jabali/yara/upload.yarc; do
  if grep -qF "$bin" <<<"$parent"; then echo "FAIL: tenant PHP itself must not get $bin"; fail=1; fi
done
for want in '/usr/local/libexec/jabali/jabali-upload-scan r,' '/usr/bin/bash rix,' '/usr/local/bin/yr rix,' \
            '/usr/bin/logger rix,' '/var/lib/jabali/yara/upload.yarc r,' '/tmp/** r,'; do
  grep -qxF "    $want" <<<"$child" || { echo "FAIL: upload_scan child lacks '$want'"; fail=1; }
done
if grep -qE '^\s+[^#].* [a-z]*w[a-z]*,$' <<<"$(grep -v -E 'dev-log w,|/dev/log w,' <<<"$child")"; then
  echo "FAIL: the upload_scan child must not write files"; fail=1
fi

if [[ "$fail" -ne 0 ]]; then exit 1; fi
echo "OK: PHP uploads are YARA-scanned; a match exits 1, every scanner problem exits 0"
