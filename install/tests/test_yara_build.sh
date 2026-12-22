#!/usr/bin/env bash
# install/tests/test_yara_build.sh: maldet must actually load signature-base and
# the admin YARA rules. maldet runs one yr pass per loose rule file and ignores
# sub-directories in custom.yara.d, so the old directory symlinks loaded nothing.
# jabali-yara-build compiles them into ONE set, sigs/compiled.yarc.
#
# Asserts (fake yr, no host mutation):
#   1. signature-base files and enabled admin rules go in, each in its own
#      sanitised namespace; apt_* files are left out except webshell ones;
#      files yr cannot compile alone are skipped and named; the upload set
#      (read by every site's user) holds rfxn + signature-base, never the
#      admin's rules;
#   2. a failed combined compile keeps the previous compiled.yarc and leaves no
#      temp file; no rules -> empty file; no yr -> nothing touched;
#   3. the self-test rule goes into compiled.yarc in its own namespace, never
#      into the upload set, and only when signature-base rules compiled; a
#      rule file that uses its name is skipped and named; its temp file is
#      removed; the marker text is nowhere in the build script;
#   4. install.sh installs + enables it from install_malware_stack (install and
#      update) and no longer links directories into custom.yara.d.
#
# Run from repo root:
#     bash install/tests/test_yara_build.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
build=install/maldet/jabali-yara-build
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

cat >"$tmp/yr" <<'EOF'
#!/bin/bash
# fake yr: "compile --include-dir DIR -o OUT [ns:]file..." fails on a file
# containing BADRULE, and on an include unless DIR holds the included file
# (never: the build passes an empty dir). FAIL_COMBINED fails any multi-file
# compile. Every call is logged to $YRLOG. "scan" always succeeds.
echo "$*" >>"$YRLOG"
case "$1" in
  compile)
    shift; inc=""
    if [ "$1" = --include-dir ]; then
      inc=$2; shift 2
      [ -z "$(ls -A "$inc")" ] || echo "include dir not empty" >>"$YRLOG"
    fi
    [ "$1" = -o ] || exit 2; out=$2; shift 2
    for a in "$@"; do
      grep -q BADRULE "${a#*:}" && { echo "error: bad rule" >&2; exit 1; }
      f=$(sed -n 's/^include "\(.*\)"$/\1/p' "${a#*:}")
      if [ -n "$f" ] && ! { [ -n "$inc" ] && [ -f "$inc/$f" ]; }; then
        echo "error[E043]: include file not found" >&2; exit 1
      fi
    done
    if [ -n "${FAIL_COMBINED:-}" ] && [ $# -gt 1 ]; then echo "error: combined" >&2; exit 1; fi
    [ "$out" = /dev/null ] || printf '%s\n' "$@" >"$out"
    exit 0 ;;
  scan) exit 0 ;;
esac
exit 2
EOF
chmod +x "$tmp/yr"
export YRLOG=$tmp/yr.log

sb=$tmp/sb; admin=$tmp/admin; out=$tmp/sigs/compiled.yarc
rfxn=$tmp/sigs/rfxn.yara; up=$tmp/up/upload.yarc
mkdir -p "$sb" "$admin" "$tmp/sigs"
for f in gen_webshells.yar apt_laudanum_webshells.yar apt_foo_backdoor.yar thor-webshells.yar crime_x.yara; do
  echo 'rule r { condition: true }' >"$sb/$f"
done
echo 'BADRULE' >"$sb/gen_ext_vars.yar"
echo 'not a rule file' >"$sb/README.md"
echo 'rule mine { condition: true }' >"$admin/mine.yar"
echo 'rule rf { condition: true }' >"$rfxn"
echo 'rule off { condition: true }' >"$admin/off.yar.disabled"
echo 'BADRULE' >"$admin/broken.yara"
printf 'include "etc/shadow"\nrule i { condition: true }\n' >"$admin/incl.yar"

runb() { bash "$build" --sigbase "$sb" --admin "$admin" --rfxn "$rfxn" --out "$out" --upload-out "$up" --yr "$tmp/yr" 2>"$tmp/err"; }

# --- 1 ---
runb || { echo "FAIL: build exited non-zero: $(cat "$tmp/err")"; fail=1; }
for want in "sb_gen_webshells:$sb/gen_webshells.yar" "sb_apt_laudanum_webshells:$sb/apt_laudanum_webshells.yar" \
            "sb_thor_webshells:$sb/thor-webshells.yar" "sb_crime_x:$sb/crime_x.yara" "admin_mine:$admin/mine.yar"; do
  grep -qxF "$want" "$out" || { echo "FAIL: compiled set lacks $want"; fail=1; }
done
grep -q "skipped $admin/incl.yar" "$tmp/err" || { echo "FAIL: a rule with an include must be skipped: the include must not resolve (yr runs as root)"; fail=1; }
if grep '^compile' "$YRLOG" | grep -v -q -- '--include-dir'; then echo "FAIL: every yr compile must pass an empty --include-dir"; fail=1; fi
if grep -q 'include dir not empty' "$YRLOG"; then echo "FAIL: the --include-dir must be empty"; fail=1; fi
for bad in apt_foo_backdoor gen_ext_vars README off.yar broken.yara incl.yar; do
  if grep -q "$bad" "$out"; then echo "FAIL: compiled set must not include $bad"; fail=1; fi
done
grep -q "skipped $sb/gen_ext_vars.yar" "$tmp/err" || { echo "FAIL: skipped signature-base file not named in the log"; fail=1; }
grep -q "skipped $admin/broken.yara" "$tmp/err" || { echo "FAIL: skipped admin rule not named in the log"; fail=1; }
for want in "rfxn:$rfxn" "sb_gen_webshells:$sb/gen_webshells.yar" "sb_crime_x:$sb/crime_x.yara"; do
  grep -qxF "$want" "$up" || { echo "FAIL: upload set lacks $want"; fail=1; }
done
if grep -q admin "$up"; then echo "FAIL: the upload set is readable by every site's user; it must not hold the admin's rules"; fail=1; fi
[[ "$(stat -c %a "$up") $(stat -c %a "$(dirname "$up")")" == "644 755" ]] || { echo "FAIL: PHP runs the upload scan as the site's user: set 0644 in a 0755 dir"; fail=1; }

# --- 2 ---
echo previous >"$out"; echo previous >"$up"
if FAIL_COMBINED=1 runb; then echo "FAIL: a failed combined compile must exit non-zero"; fail=1; fi
[[ "$(cat "$out")" == previous ]] || { echo "FAIL: a failed build must keep the previous compiled.yarc"; fail=1; }
[[ "$(cat "$up")" == previous ]] || { echo "FAIL: a failed build must keep the previous upload.yarc"; fail=1; }
if compgen -G "$out.*" >/dev/null || compgen -G "$up.*" >/dev/null; then echo "FAIL: temp file left behind"; fail=1; fi

mkdir -p "$tmp/empty"
bash "$build" --sigbase "$tmp/empty" --admin "$tmp/empty" --rfxn "$tmp/empty/none" --out "$out" --upload-out "$up" --yr "$tmp/yr" 2>/dev/null || { echo "FAIL: no rules must exit 0"; fail=1; }
[[ ! -s "$out" ]] || { echo "FAIL: no rules must leave an empty compiled.yarc (maldet skips it)"; fail=1; }
[[ ! -s "$up" ]] || { echo "FAIL: no rules must leave an empty upload.yarc (the scan skips it)"; fail=1; }

echo previous >"$out"
bash "$build" --sigbase "$sb" --admin "$admin" --out "$out" --upload-out "$up" --yr "$tmp/no-yr" 2>/dev/null || { echo "FAIL: missing yr must exit 0"; fail=1; }
[[ "$(cat "$out")" == previous ]] || { echo "FAIL: missing yr must not touch compiled.yarc"; fail=1; }

# --- 3 ---
: >"$YRLOG"
echo 'rule jabali_scan_selftest { condition: true }' >"$admin/clash.yar"
runb || { echo "FAIL: build exited non-zero: $(cat "$tmp/err")"; fail=1; }
self=$(sed -n 's/^jabali_selftest://p' "$out")
[[ -n "$self" && "$(grep -c '^jabali_selftest:' "$out")" == 1 ]] || { echo "FAIL: compiled set lacks the self-test rule in namespace jabali_selftest"; fail=1; }
if grep -q jabali_selftest "$up"; then echo "FAIL: the upload set must not hold the self-test rule"; fail=1; fi
[[ -n "$self" && ! -e "$self" ]] || { echo "FAIL: the self-test rule temp file must be removed"; fail=1; }
if grep -q clash "$out"; then echo "FAIL: an admin file that defines jabali_scan_selftest must be skipped"; fail=1; fi
grep -q "skipped $admin/clash.yar" "$tmp/err" || { echo "FAIL: the skipped admin file that defines jabali_scan_selftest must be named in the log"; fail=1; }
if grep -q 'include dir not empty' "$YRLOG"; then echo "FAIL: the self-test rule file must not sit in the --include-dir"; fail=1; fi
unlink "$admin/clash.yar"
# The rule holds the marker as hex bytes only.
grep -qE '^ +\\\$marker = \{ ([0-9A-F]{2} ){53}\}$' "$build" || { echo "FAIL: the self-test rule must match 53 marker bytes written as hex"; fail=1; }
marker_text="SCAN-SELF""TEST-20b1"
if grep -q -- "$marker_text" "$build"; then echo "FAIL: the marker text must not appear in jabali-yara-build"; fail=1; fi
# No signature-base file compiled -> no self-test rule (restore rounds then fail closed).
bash "$build" --sigbase "$tmp/empty" --admin "$admin" --rfxn "$rfxn" --out "$out" --upload-out "$up" --yr "$tmp/yr" 2>"$tmp/err" || { echo "FAIL: admin-only build must exit 0"; fail=1; }
grep -qxF "admin_mine:$admin/mine.yar" "$out" || { echo "FAIL: admin-only build lacks the admin rule"; fail=1; }
if grep -q jabali_selftest "$out"; then echo "FAIL: without signature-base rules the self-test rule must be left out"; fail=1; fi

# --- 4 ---
body=$(awk 'on && /^[a-z_]+\(\) *\{/ {exit} /^install_malware_stack\(\)/ {on=1} on {print}' install.sh)
grep -qF 'install/maldet/jabali-yara-build" /usr/local/libexec/jabali/jabali-yara-build' <<<"$body" || { echo "FAIL: install_malware_stack must install jabali-yara-build"; fail=1; }
grep -qF 'systemctl enable --now jabali-yara-build.path' <<<"$body" || { echo "FAIL: install_malware_stack must enable jabali-yara-build.path"; fail=1; }
grep -qE '^\s+if /usr/local/libexec/jabali/jabali-yara-build; then' <<<"$body" || { echo "FAIL: install_malware_stack must build the set"; fail=1; }
if grep -qE 'ln -sf .*custom\.yara\.d' <<<"$body"; then echo "FAIL: directory links into custom.yara.d load nothing; do not create them"; fail=1; fi
grep -qE '^\s+install_malware_stack$' <(awk 'on && /^[a-z_]+\(\) *\{/ {exit} /^provision_new_software\(\)/ {on=1} on {print}' install.sh) \
  || { echo "FAIL: provision_new_software must re-run install_malware_stack (update path)"; fail=1; }
for p in /etc/jabali/yara /opt/jabali/signature-base/.git/HEAD /usr/local/maldetect/sigs/rfxn.yara; do
  grep -qxF "PathChanged=$p" install/systemd/jabali-yara-build.path || { echo "FAIL: path unit must watch $p"; fail=1; }
done
grep -qxF 'ExecStart=/usr/local/libexec/jabali/jabali-yara-build' install/systemd/jabali-yara-build.service || { echo "FAIL: service must run the build"; fail=1; }

if [[ "$fail" -ne 0 ]]; then exit 1; fi
echo "OK: maldet gets signature-base + admin rules as one compiled set, built safely on install and update"
