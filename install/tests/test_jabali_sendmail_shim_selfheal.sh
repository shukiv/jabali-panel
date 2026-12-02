#!/usr/bin/env bash
# install/tests/test_jabali_sendmail_shim_selfheal.sh — the jabali-sendmail
# self-heal in `jabali update` builds the shim only when it is missing, and
# builds it as root.
#
# ensure_jabali_sendmail_binary runs from provision_new_software, before the
# update installs its binaries. Its SHA marker was written by nothing else, so
# it never matched the new checkout and the function rebuilt on every update,
# as the service user, inside the root-owned checkout. That build always
# failed and every update printed "jabali-sendmail build failed — PHP mail()
# stays broken", although the update's binary step installed the shim a few
# steps later.
#
# 1. Shim present: no build, no sudo, no warning.
# 2. Shim missing: go runs without sudo, with its caches and output outside
#    the checkout, and the shim is installed. No temp file is left behind.
# 3. Shim missing and the build fails: one warning, exit 0, no temp file.
# 4. Source level: provision_new_software still calls it.
#
# Run from repo root:
#     bash install/tests/test_jabali_sendmail_shim_selfheal.sh
set -uo pipefail

cd "$(dirname "$0")/../.."

fail=0
fn() { awk -v n="$1" '$0 == n "() {" {p=1} p {print} p && /^}$/ {exit}' install.sh; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fn ensure_jabali_sendmail_binary > "$tmp/fn.raw"
if [[ ! -s "$tmp/fn.raw" ]]; then
  echo "FAIL: ensure_jabali_sendmail_binary not defined in install.sh"
  exit 1
fi
# Point the function's fixed paths into the sandbox.
sed -e "s#/usr/local/libexec/jabali#$tmp/libexec#g" \
    -e "s#/var/cache/jabali-build#$tmp/cache#g" "$tmp/fn.raw" > "$tmp/fn.sh"

repo="$tmp/repo"
mkdir -p "$repo/panel-agent/cmd/jabali-sendmail" "$tmp/go/bin"

# A fake go: logs how it was run and refuses anything that writes into the
# checkout, which the update keeps root-owned.
cat > "$tmp/go/bin/go" <<GO
#!/bin/bash
echo "go HOME=\${HOME:-} GOCACHE=\${GOCACHE:-} PWD=\$PWD \$*" >> "$tmp/calls.log"
[[ -e "$tmp/go-fail" ]] && exit 1
case "\${HOME:-}\${GOCACHE:-}" in "$repo"*) exit 1 ;; esac
out=""
while [[ \$# -gt 0 ]]; do [[ "\$1" == -o ]] && out="\$2"; shift; done
case "\$out" in ""|"$repo"*) exit 1 ;; esac
printf '#!/bin/sh\n' > "\$out"
GO
chmod 0755 "$tmp/go/bin/go"

cat > "$tmp/stubs.sh" <<STUBS
_log()  { echo "[i] \$*"; }
_ok()   { echo "[ok] \$*"; }
_warn() { echo "[warn] \$*"; }
root_git() { echo 0123456789abcdef; }
sudo()  { echo "sudo \$*" >> "$tmp/calls.log"; return 1; }
# install(1) without -o/-g, which need root.
install() {
  local a=()
  while [[ \$# -gt 0 ]]; do
    case "\$1" in -o|-g) shift 2 ;; *) a+=("\$1"); shift ;; esac
  done
  command install "\${a[@]}"
}
STUBS

run_fn() {
  : > "$tmp/calls.log"
  REPO_DIR="$repo" GO_ROOT="$tmp/go" SERVICE_USER=jabali bash -c \
    "set -uo pipefail; source '$tmp/stubs.sh'; source '$tmp/fn.sh'; ensure_jabali_sendmail_binary" \
    > "$tmp/out.log" 2>&1
}

dst="$tmp/libexec/jabali-sendmail"

# 1. Shim present.
mkdir -p "$tmp/libexec"
printf '#!/bin/sh\n' > "$dst"; chmod 0755 "$dst"
run_fn; rc=$?
if [[ $rc -ne 0 ]]; then echo "FAIL 1: exit $rc"; fail=1; fi
if [[ -s "$tmp/calls.log" ]]; then
  echo "FAIL 1: shim present but it still ran: $(cat "$tmp/calls.log")"; fail=1
fi
if grep -q '\[warn\]' "$tmp/out.log"; then
  echo "FAIL 1: shim present but it warned: $(cat "$tmp/out.log")"; fail=1
fi

# 2. Shim missing: builds as root, outside the checkout.
rm -f "$dst"
run_fn; rc=$?
if [[ $rc -ne 0 ]]; then echo "FAIL 2: exit $rc"; fail=1; fi
if grep -q '^sudo' "$tmp/calls.log"; then
  echo "FAIL 2: built through sudo: $(cat "$tmp/calls.log")"; fail=1
fi
if ! grep -q "^go HOME=$tmp/cache GOCACHE=$tmp/cache/go-build PWD=$repo build" "$tmp/calls.log"; then
  echo "FAIL 2: go not run from the checkout with caches outside it: $(cat "$tmp/calls.log")"; fail=1
fi
if [[ ! -x "$dst" ]]; then echo "FAIL 2: shim not installed: $(cat "$tmp/out.log")"; fail=1; fi
if grep -q '\[warn\]' "$tmp/out.log"; then echo "FAIL 2: warned: $(cat "$tmp/out.log")"; fail=1; fi
if compgen -G "$tmp/cache/jabali-sendmail.*" >/dev/null; then
  echo "FAIL 2: temp build output left in the cache dir"; fail=1
fi

# 3. Shim missing, build fails.
rm -f "$dst"; touch "$tmp/go-fail"
run_fn; rc=$?
rm -f "$tmp/go-fail"
if [[ $rc -ne 0 ]]; then echo "FAIL 3: a failed build must not fail the update (exit $rc)"; fail=1; fi
if [[ $(grep -c '\[warn\]' "$tmp/out.log") -ne 1 ]]; then
  echo "FAIL 3: want exactly one warning: $(cat "$tmp/out.log")"; fail=1
fi
if [[ -e "$dst" ]]; then echo "FAIL 3: shim installed from a failed build"; fail=1; fi
if compgen -G "$tmp/cache/jabali-sendmail.*" >/dev/null; then
  echo "FAIL 3: temp build output left in the cache dir"; fail=1
fi

# 4. The update path still calls it.
if ! fn provision_new_software | grep -q 'ensure_jabali_sendmail_binary$'; then
  echo "FAIL 4: provision_new_software no longer calls ensure_jabali_sendmail_binary"; fail=1
fi

if [[ $fail -eq 0 ]]; then
  echo "PASS: jabali-sendmail self-heal builds only when the shim is missing, as root"
fi
exit $fail
