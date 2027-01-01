#!/usr/bin/env bash
# nginx runs the CrowdSec check before a Directory Privacy or WebDAV prompt.
# Run from repo root: bash install/tests/test_nginx_lua_access_order.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
conf=install/nginx/jabali-lua-access-order.conf
if [[ ! -f "$conf" ]]; then
  echo "FAIL: $conf missing"
  exit 1
fi
code=$(sed -E 's/[[:space:]]*#.*$//; /^[[:space:]]*$/d' "$conf")
if [[ "$code" != 'access_by_lua_no_postpone on;' ]]; then
  echo "FAIL: $conf must contain only access_by_lua_no_postpone on;"
  exit 1
fi

# test_nginx_host_match.sh exercises the shared helper with nginx stubbed.
fail=0
wrapper=$(awk '/^ensure_nginx_lua_access_order\(\) \{$/,/^\}$/' install.sh)
if ! grep -qE '^[[:space:]]+_ensure_nginx_lua_conf /etc/nginx/conf\.d/jabali-lua-access-order\.conf[[:space:]]' <<<"$wrapper"; then
  echo "FAIL: ensure_nginx_lua_access_order must install $conf through _ensure_nginx_lua_conf"
  fail=1
fi
# main repeats the install after the repo is cloned on a fresh host.
for caller in install_crowdsec_nginx_bouncer provision_new_software main; do
  body=$(awk -v fn="$caller" '$0 == fn "() {" {show=1} show {print} /^}$/ {show=0}' install.sh)
  if ! grep -qE '^[[:space:]]+ensure_nginx_lua_access_order$' <<<"$body"; then
    echo "FAIL: $caller does not call ensure_nginx_lua_access_order"
    fail=1
  fi
done

# Keep the default satisfy all in templates and generated nginx configuration.
rule="access_by_lua_no_postpone is on: satisfy any would let the CrowdSec check's OK skip a password"
if grep -rnE '^[[:space:]]*satisfy[[:space:]]' install/; then
  echo "FAIL: $rule"
  fail=1
fi
# Read quoted and raw Go strings, ignoring Go comments and nginx comment lines.
if ! python3 - <<'PY'
import re
import sys
from pathlib import Path

tokens = re.compile(r"""
    //[^\n]* | /\*.*?\*/ | '(?:\\.|[^'\\])*'
    | (?P<string> `[^`]*` | "(?:\\.|[^"\\])*" )
""", re.S | re.X)
directive = re.compile(r"^\s*satisfy\s|\bsatisfy\s+(?:any|all)\b")
failed = False
for path in Path("panel-agent/internal/commands").rglob("*.go"):
    src = path.read_text()
    if "satisfy" not in src:
        continue
    for token in tokens.finditer(src):
        literal = token["string"]
        if not literal:
            continue
        if literal.startswith('"'):
            literal = re.sub(r"\\[nt]", " ", literal)
        for offset, line in enumerate(literal[1:-1].splitlines()):
            if directive.search(line.split("#", 1)[0]):
                number = src.count("\n", 0, token.start()) + offset + 1
                print(f"{path}:{number}:{line}")
                failed = True
sys.exit(failed)
PY
then
  echo "FAIL: $rule"
  fail=1
fi

if [[ "$fail" -ne 0 ]]; then exit 1; fi
echo "PASS: nginx runs the CrowdSec check before a password prompt"
