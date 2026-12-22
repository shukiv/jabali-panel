#!/usr/bin/env bash
# install/tests/test_nginx_mjs_mime.sh — Debian 13's mime.types has no
# .mjs entry, so ES modules are served as application/octet-stream and
# browsers refuse to run them (GH #2900).  install_nginx_mjs_mime drops a
# managed `types` block in conf.d that adds the mapping when the distro
# file lacks it, and removes the block when the distro file gains it.
#
# Source-level: both main() and provision_new_software() (the update path)
# call it.  Functional: exercises the grep detection, idempotent writes,
# stale-file removal, comment-only mjs lines, and the nginx -t rollback.
#
# Run from repo root:
#     bash install/tests/test_nginx_mjs_mime.sh
set -uo pipefail

cd "$(dirname "$0")/../.."

tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT

export JABALI_NGINX_DIR="$tmpdir/nginx"
mkdir -p "$JABALI_NGINX_DIR/conf.d"

# --- stub nginx script ---
stubbin="$tmpdir/stub-bin"
mkdir -p "$stubbin"
NGINX_EXIT=0
cat > "$stubbin/nginx" <<'STUB'
#!/usr/bin/env bash
if [[ "${1:-}" == "-t" ]]; then
  exit "${NGINX_EXIT:-0}"
fi
exec /usr/bin/env nginx "$@"
STUB
chmod +x "$stubbin/nginx"

# --- stubs for _log / _warn / _ok ---
_warn_calls=()
_log()   { :; }
_ok()    { :; }
_warn()  { _warn_calls+=("$*"); }

# stub systemctl: logs args; `is-active` exit code comes from NGINX_ACTIVE_EXIT
cat > "$stubbin/systemctl" <<'STUB'
#!/usr/bin/env bash
echo "$*" >> "$SYSTEMCTL_LOG"
if [[ "${1:-}" == "is-active" ]]; then
  exit "${NGINX_ACTIVE_EXIT:-0}"
fi
exit 0
STUB
chmod +x "$stubbin/systemctl"
export SYSTEMCTL_LOG="$tmpdir/systemctl.log"
NGINX_ACTIVE_EXIT=0
export NGINX_ACTIVE_EXIT

export PATH="$stubbin:$PATH"
export NGINX_EXIT

fail=0

# Extract the function body from install.sh (same awk helper as the
# server_names_hash test) and eval it so we can call it in this test.
fn_body=$(awk -v n="install_nginx_mjs_mime" '$0 == n "() {" {p=1} p {print} p && /^}$/ {exit}' install.sh)
if [[ -z "$fn_body" ]]; then
  echo "FAIL: install_nginx_mjs_mime not defined in install.sh"
  exit 1
fi
eval "$fn_body"

# --- source-level: caller check ---
fn_caller() { awk -v n="$1" '$0 == n "() {" {p=1} p {print} p && /^}$/ {exit}' install.sh; }
for caller in main provision_new_software; do
  body=$(fn_caller "$caller")
  if ! grep -qx '  install_nginx_mjs_mime' <<<"$body"; then
    echo "FAIL: $caller() does not call install_nginx_mjs_mime"
    fail=1
  fi
done

# --- helpers ---
reset_env() {
  rm -f "$JABALI_NGINX_DIR"/mime.types "$JABALI_NGINX_DIR"/conf.d/07-jabali-mime-mjs.conf
  NGINX_EXIT=0
  NGINX_ACTIVE_EXIT=0
  : > "$SYSTEMCTL_LOG"
}

reloads() { grep -c '^reload nginx$' "$SYSTEMCTL_LOG"; }

dst() { cat "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf" 2>/dev/null; }

EXPECTED_CONTENT='# Managed by jabali (GH #2900). Do not edit — rewritten on every update.
# Debian'\''s mime.types has no .mjs entry, so ES modules were served as
# application/octet-stream and browsers refused to run them.
types {
    text/javascript mjs;
}'

# --- case 1: mime.types without mjs ---
reset_env
echo 'application/javascript js;' > "$JABALI_NGINX_DIR/mime.types"
install_nginx_mjs_mime
if dst | cmp -s <(printf '%s\n' "$EXPECTED_CONTENT") -; then
  echo "PASS: mime.types without mjs — managed file written"
else
  echo "FAIL: mime.types without mjs — managed file missing or wrong content"
  echo "  expected: $(printf '%s\n' "$EXPECTED_CONTENT")"
  echo "  got:      $(dst)"
  fail=1
fi

# --- case 2: second run is idempotent (content identical, mtime unchanged) ---
reset_env
echo 'application/javascript js;' > "$JABALI_NGINX_DIR/mime.types"
install_nginx_mjs_mime
mtime1=$(stat -c %Y "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf" 2>/dev/null || echo 0)
install_nginx_mjs_mime
mtime2=$(stat -c %Y "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf" 2>/dev/null || echo 0)
if dst | cmp -s <(printf '%s\n' "$EXPECTED_CONTENT") - && [[ "$mtime1" == "$mtime2" ]]; then
  echo "PASS: second run is idempotent (content and mtime unchanged)"
else
  echo "FAIL: second run rewrote or changed content (mtime $mtime1 → $mtime2)"
  fail=1
fi

# --- case 3: distro mime.types with mjs, stale managed file → removed ---
reset_env
echo 'application/javascript js mjs;' > "$JABALI_NGINX_DIR/mime.types"
printf '%s\n' "$EXPECTED_CONTENT" > "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf"
install_nginx_mjs_mime
if [[ ! -f "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf" ]]; then
  echo "PASS: distro mime.types with mjs — managed file removed"
else
  echo "FAIL: distro mime.types with mjs — managed file should have been removed"
  fail=1
fi

# --- case 4: mjs only inside a comment line → still written ---
reset_env
echo '# mjs is not here' > "$JABALI_NGINX_DIR/mime.types"
install_nginx_mjs_mime
if dst | cmp -s <(printf '%s\n' "$EXPECTED_CONTENT") -; then
  echo "PASS: mjs only in a comment — managed file still written"
else
  echo "FAIL: mjs only in a comment — managed file should have been written"
  fail=1
fi

# --- case 5: nginx -t fails → managed file removed ---
reset_env
echo 'application/javascript js;' > "$JABALI_NGINX_DIR/mime.types"
NGINX_EXIT=1
_warn_calls=()
install_nginx_mjs_mime
if [[ ! -f "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf" ]]; then
  echo "PASS: nginx -t fails — managed file removed"
else
  echo "FAIL: nginx -t fails — managed file should have been removed"
  fail=1
fi
if [[ ${#_warn_calls[@]} -gt 0 ]]; then
  echo "PASS: nginx -t fails — _warn called"
else
  echo "FAIL: nginx -t fails — _warn should have been called"
  fail=1
fi

# --- case 6: distro mime.types with mjs, no stale file → no-op ---
reset_env
echo 'application/javascript js mjs;' > "$JABALI_NGINX_DIR/mime.types"
_warn_calls=()
install_nginx_mjs_mime
if [[ ! -f "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf" ]]; then
  echo "PASS: distro mime.types with mjs, no stale file — no managed file left"
else
  echo "FAIL: distro mime.types with mjs — managed file should not have been created"
  fail=1
fi

# --- case 7: mjs at end of line with semicolon ---
reset_env
echo 'text/javascript mjs;' > "$JABALI_NGINX_DIR/mime.types"
install_nginx_mjs_mime
if [[ ! -f "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf" ]]; then
  echo "PASS: mjs followed by semicolon — detected, managed file not written"
else
  echo "FAIL: mjs followed by semicolon — managed file should not have been written"
  fail=1
fi

# --- case 8: mjs line without semicolon (space then EOL) ---
reset_env
printf 'text/javascript mjs\n' > "$JABALI_NGINX_DIR/mime.types"
install_nginx_mjs_mime
if [[ ! -f "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf" ]]; then
  echo "PASS: mjs at end of line (no semicolon) — detected"
else
  echo "FAIL: mjs at end of line (no semicolon) — not detected"
  fail=1
fi

# --- reload cases ---
reset_env
echo 'application/javascript js;' > "$JABALI_NGINX_DIR/mime.types"
install_nginx_mjs_mime
if [[ "$(reloads)" == 1 ]]; then
  echo "PASS: write, nginx active — exactly one reload"
else
  echo "FAIL: write, nginx active — expected 1 reload, got $(reloads)"
  fail=1
fi
install_nginx_mjs_mime
if [[ "$(reloads)" == 1 ]]; then
  echo "PASS: unchanged second run — no new reload"
else
  echo "FAIL: unchanged second run — expected 1 reload total, got $(reloads)"
  fail=1
fi

reset_env
echo 'application/javascript js mjs;' > "$JABALI_NGINX_DIR/mime.types"
printf '%s\n' "$EXPECTED_CONTENT" > "$JABALI_NGINX_DIR/conf.d/07-jabali-mime-mjs.conf"
install_nginx_mjs_mime
if [[ "$(reloads)" == 1 ]]; then
  echo "PASS: stale file removed — one reload"
else
  echo "FAIL: stale file removed — expected 1 reload, got $(reloads)"
  fail=1
fi

reset_env
echo 'application/javascript js;' > "$JABALI_NGINX_DIR/mime.types"
NGINX_EXIT=1
install_nginx_mjs_mime
if [[ "$(reloads)" == 0 ]]; then
  echo "PASS: nginx -t fails — no reload"
else
  echo "FAIL: nginx -t fails — expected 0 reloads, got $(reloads)"
  fail=1
fi

reset_env
echo 'application/javascript js;' > "$JABALI_NGINX_DIR/mime.types"
NGINX_ACTIVE_EXIT=3
install_nginx_mjs_mime
if [[ "$(reloads)" == 0 ]] && dst | cmp -s <(printf '%s\n' "$EXPECTED_CONTENT") -; then
  echo "PASS: nginx not active — no reload, file still written"
else
  echo "FAIL: nginx not active — expected 0 reloads and file written (reloads=$(reloads))"
  fail=1
fi

# --- summary ---
if [[ "$fail" -eq 0 ]]; then
  echo "PASS: nginx .mjs MIME type mapping (GH #2900)"
else
  echo "FAIL: one or more cases failed"
fi
exit "$fail"