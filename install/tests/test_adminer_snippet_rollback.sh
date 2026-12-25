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
export REPO_DIR="$work/repo" LOG="$work/log" NGINX_RC=0
mkdir -p "$JABALI_ADMINER_DIR" "$REPO_DIR/install/adminer"
touch "$REPO_DIR/install/adminer/index.php" "$REPO_DIR/install/adminer/jabali-sso-plugin.php"

install() { local src="${*: -2:1}" dst="${*: -1}"; cp "$src" "$dst"; }
nginx() { return "$NGINX_RC"; }
systemctl() { echo "systemctl $*" >>"$LOG"; }
_ok() { :; }
_warn() { echo "warn" >>"$LOG"; }
eval "$fn"

fail=0
check() { if ! eval "$2"; then echo "FAIL: $1"; fail=1; fi; }
snip="$JABALI_NGINX_SNIPPETS_DIR/jabali-adminer.conf"
run() { : >"$LOG"; NGINX_RC=$1; converge_adminer_plugin; }
tmpleft() { [[ -z "$(find "$JABALI_NGINX_SNIPPETS_DIR" -mindepth 1 ! -name jabali-adminer.conf)" ]]; }

# no previous file, nginx -t fails -> empty file, warn, no reload
mkdir -p "$JABALI_NGINX_SNIPPETS_DIR"
run 1
check "no previous file + nginx -t fails: empty file left" '[[ -f "$snip" && ! -s "$snip" ]]'
check "no previous file + nginx -t fails: warned" 'grep -q warn "$LOG"'
check "no previous file + nginx -t fails: no reload" '! grep -q systemctl "$LOG"'
check "no previous file + nginx -t fails: no temp files" tmpleft

# changed + ok -> new content, one reload, mode 0644
echo "old snippet" >"$snip"
run 0
check "changed + ok: new content in place" 'grep -q "location ^~ /jabali-adminer/" "$snip"'
check "changed + ok: one reload" '[[ "$(grep -c "reload nginx" "$LOG")" == 1 ]]'
check "changed + ok: mode 0644" '[[ "$(stat -c %a "$snip")" == 644 ]]'
check "changed + ok: no temp files" tmpleft

# unchanged -> no reload, file unchanged
cp -p "$snip" "$work/before"
run 0
check "unchanged: no reload" '! grep -q systemctl "$LOG"'
check "unchanged: file unchanged" 'cmp -s "$snip" "$work/before"'
check "unchanged: no temp files" tmpleft

# changed + nginx -t fails -> old content back byte for byte, warn, no reload
printf 'previous \001 snippet\n\n' >"$snip"
cp -p "$snip" "$work/before"
run 1
check "changed + nginx -t fails: old content restored" 'cmp -s "$snip" "$work/before"'
check "changed + nginx -t fails: warned" 'grep -q warn "$LOG"'
check "changed + nginx -t fails: no reload" '! grep -q systemctl "$LOG"'
check "changed + nginx -t fails: no temp files" tmpleft

[[ "$fail" -eq 0 ]] || exit 1
echo "PASS: Adminer nginx snippet is written only when changed and rolled back on failure"
