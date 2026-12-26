#!/usr/bin/env bash
# install/tests/test_adminer_snippet_rollback.sh — converge_adminer_plugin writes
# the nginx snippet only when it changed, and rolls it back when `nginx -t` fails.
#
# Run from repo root:  bash install/tests/test_adminer_snippet_rollback.sh
# INSTALL_SH=<file> runs the same checks against another copy of install.sh.
set -euo pipefail
cd "$(dirname "$0")/../.."
SCRIPT="${INSTALL_SH:-install.sh}"

# The nginx heredoc has its own column-0 braces: stop at the first `}` after it.
fn=$(awk '/^converge_adminer_plugin\(\) \{$/{on=1} on{print} on && /^NGINXEOF$/{seen=1} on && seen && /^\}$/{exit}' "$SCRIPT")
[[ -n "$fn" ]] || { echo "FAIL: converge_adminer_plugin not found in $SCRIPT"; exit 1; }

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export JABALI_ADMINER_DIR="$work/adminer" JABALI_NGINX_SNIPPETS_DIR="$work/snippets"
export REPO_DIR="$work/repo" LOG="$work/log" NGINX_MODE=ok
mkdir -p "$JABALI_ADMINER_DIR" "$REPO_DIR/install/adminer"
touch "$REPO_DIR/install/adminer/index.php" "$REPO_DIR/install/adminer/jabali-sso-plugin.php"

install() { local src="${*: -2:1}" dst="${*: -1}"; cp "$src" "$dst"; }
# ok: pass; fail: always fail; fail-new: fail only while the snippet holds the new block.
nginx() {
  case "$NGINX_MODE" in
    ok) return 0 ;;
    fail) return 1 ;;
    fail-new) ! grep -qF 'location ~ ^/jabali-adminer/index\.php$ {' "$snip" ;;
  esac
}
systemctl() { echo "systemctl $*" >>"$LOG"; }
_ok() { :; }
_warn() { echo "warn" >>"$LOG"; }
eval "$fn"

fail=0
check() { if ! eval "$2"; then echo "FAIL: $1"; fail=1; fi; }
snip="$JABALI_NGINX_SNIPPETS_DIR/jabali-adminer.conf"
run() { : >"$LOG"; NGINX_MODE=$1; converge_adminer_plugin; }
tmpleft() { [[ -z "$(find "$JABALI_NGINX_SNIPPETS_DIR" -mindepth 1 ! -name jabali-adminer.conf)" ]]; }

# no previous file, new snippet breaks nginx -t -> empty file, warn, no reload
mkdir -p "$JABALI_NGINX_SNIPPETS_DIR"
run fail-new
check "no previous file + nginx -t fails: empty file left" '[[ -f "$snip" && ! -s "$snip" ]]'
check "no previous file + nginx -t fails: warned" 'grep -q warn "$LOG"'
check "no previous file + nginx -t fails: no reload" '! grep -q systemctl "$LOG"'
check "no previous file + nginx -t fails: no temp files" tmpleft

# changed + ok -> new content, one reload, mode 0644
echo "old snippet" >"$snip"
run ok
check "changed + ok: new content in place" 'grep -q "location ^~ /jabali-adminer/" "$snip"'
check "changed + ok: one reload" '[[ "$(grep -c "reload nginx" "$LOG")" == 1 ]]'
check "changed + ok: mode 0644" '[[ "$(stat -c %a "$snip")" == 644 ]]'
check "changed + ok: no temp files" tmpleft

# unchanged -> no reload, file unchanged
cp -p "$snip" "$work/before"
run ok
check "unchanged: no reload" '! grep -q systemctl "$LOG"'
check "unchanged: file unchanged" 'cmp -s "$snip" "$work/before"'
check "unchanged: no temp files" tmpleft

# changed + new snippet breaks nginx -t -> old content back byte for byte, warn, no reload
printf 'previous \001 snippet\n\n' >"$snip"
cp -p "$snip" "$work/before"
run fail-new
check "changed + nginx -t fails: old content restored" 'cmp -s "$snip" "$work/before"'
check "changed + nginx -t fails: warned" 'grep -q warn "$LOG"'
check "changed + nginx -t fails: no reload" '! grep -q systemctl "$LOG"'
check "changed + nginx -t fails: no temp files" tmpleft

# changed + nginx -t fails with old and new -> NEW content stays, 0644, warn, no reload
printf 'previous snippet\n' >"$snip"
run fail
check "changed + nginx -t fails for another reason: new content kept" 'grep -q "location ^~ /jabali-adminer/" "$snip"'
check "changed + nginx -t fails for another reason: mode 0644" '[[ "$(stat -c %a "$snip")" == 644 ]]'
check "changed + nginx -t fails for another reason: warned" 'grep -q warn "$LOG"'
check "changed + nginx -t fails for another reason: no reload" '! grep -q systemctl "$LOG"'
check "changed + nginx -t fails for another reason: no temp files" tmpleft

# no previous file + nginx -t fails for another reason -> NEW content, not an empty file
rm -f "$snip"
run fail
check "no previous file + other failure: new content in place" 'grep -q "location ^~ /jabali-adminer/" "$snip"'
check "no previous file + other failure: no reload" '! grep -q systemctl "$LOG"'
check "no previous file + other failure: no temp files" tmpleft

[[ "$fail" -eq 0 ]] || exit 1
echo "PASS: Adminer nginx snippet is written only when changed and rolled back on failure"
