#!/usr/bin/env bash
# install/tests/test_stalwart_memory_budget_converger.sh
#
# The AppArmor profile denies Stalwart's cgroup reads, so Stalwart would size
# its RocksDB block cache and maxBufferedMemory from physical RAM instead of
# from the memory bound Jabali sets. converge_stalwart_memory_budget sets both
# from the limit Stalwart saw before, with Stalwart 1.3's own proportions.
#
# Behavioural: extracts the functions from install.sh and runs them against a
# fake systemctl, a fake stalwart-cli and a temp config.json.
#
# Run from repo root:
#     bash install/tests/test_stalwart_memory_budget_converger.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
SRC="${INSTALL_SH:-install.sh}"
fn() { awk -v name="$1" '$0 ~ "^"name"\\(\\) \\{$" {p=1} p {print} p && /^\}$/ {exit}' "$SRC"; }
for f in stalwart_mem_bounds_mb stalwart_memory_budget_bytes stalwart_available_bytes \
         converge_stalwart_cache_size_config converge_stalwart_memory_budget; do
  src=$(fn "$f")
  if [[ -z "$src" ]]; then
    echo "FAIL: $f() not found in $SRC"
    exit 1
  fi
  eval "$src"
done

_log() { printf '%s\n' "$*" >>"$FAKE_DIR/logs"; }
_ok() { :; }
_warn() { printf 'WARN %s\n' "$*" >>"$FAKE_DIR/warnings"; }

if ! grep -q '^  converge_stalwart_memory_budget "\$jmap_port" "\$admin_token" || true$' <<<"$(fn _install_stalwart_apply_plan)"; then
  echo "FAIL: _install_stalwart_apply_plan never calls converge_stalwart_memory_budget"
  fail=1
fi

# --- The budget ----------------------------------------------------------------
while read -r avail want; do
  got=$(stalwart_memory_budget_bytes "$avail")
  [[ "$got" == "$want" ]] || { echo "FAIL: budget for $avail: got '$got', want '$want'"; fail=1; }
done <<'EOT'
536870912 134217728 134217728
4294967296 536870912 1073741824
2147483648 268435456 536870912
137438953472 8589934592 34359738368
EOT

tmp=$(mktemp -d)
trap 'find "$tmp" -delete' EXIT
export FAKE_DIR="$tmp"
MB=1048576

# Fake systemctl: `show -p MemoryHigh -p MemoryMax --value <unit>`; values per
# unit come from $tmp/<unit>, one per line.
cat >"$tmp/systemctl" <<'EOT'
#!/usr/bin/env bash
unit="${@: -1}"
[[ -f "$FAKE_DIR/$unit" ]] && cat "$FAKE_DIR/$unit"
exit 0
EOT
chmod +x "$tmp/systemctl"
export JABALI_SYSTEMCTL="$tmp/systemctl"
export JABALI_MEMINFO="$tmp/meminfo"
units() { # <service lines> <slice lines>
  printf '%b' "$1" >"$tmp/jabali-stalwart.service"
  printf '%b' "$2" >"$tmp/jabali.slice"
}
mem() { printf 'MemTotal:       %d kB\n' "$(( $1 * 1024 ))" >"$tmp/meminfo"; }

# --- The limit Stalwart sees ---------------------------------------------------
# (a) 8 GB host, service MemoryHigh 2 GiB / MemoryMax 3 GiB, slice infinity.
mem 8192
units 'infinity\n2147483648\n3221225472\n' 'infinity\ninfinity\n'
[[ "$(stalwart_available_bytes)" == 2147483648 ]] || { echo "FAIL: (a) available is $(stalwart_available_bytes)"; fail=1; }
[[ "$(stalwart_memory_budget_bytes "$(stalwart_available_bytes)")" == "268435456 536870912" ]] \
  || { echo "FAIL: (a) budget is not the one for 2 GiB"; fail=1; }

# (b) the slice is lower than the service.
units '2147483648\n3221225472\n' '1073741824\ninfinity\n'
[[ "$(stalwart_available_bytes)" == 1073741824 ]] || { echo "FAIL: (b) the slice limit is not used"; fail=1; }

# (c) nothing readable: the MemoryHigh bound_stalwart_memory sets for this RAM.
units 'infinity\ninfinity\n' '\n0\n'
read -r high _ <<<"$(stalwart_mem_bounds_mb 8192)"
[[ "$(stalwart_available_bytes)" == $((high * MB)) ]] || { echo "FAIL: (c) fallback is $(stalwart_available_bytes), want $((high * MB))"; fail=1; }

# --- The converger -------------------------------------------------------------
cat >"$tmp/stalwart-cli" <<'EOT'
#!/usr/bin/env python3
import json, os, sys
d = os.environ["FAKE_DIR"]
args = sys.argv[1:]
with open(os.path.join(d, "calls.log"), "a") as f:
    f.write(json.dumps(args) + "\n")
p = os.path.join(d, "settings.json")
c = json.load(open(p))
if args[1] != "x:SystemSettings":
    sys.stderr.write("fake: unexpected %r\n" % args); sys.exit(2)
if args[0] == "get":
    print(json.dumps(c))
elif args[0] == "update":
    if os.environ.get("FAKE_FAIL"):
        sys.stderr.write("error: invalidPatch\n"); sys.exit(1)
    assert args[2] == "--json"
    c.update(json.loads(args[3]))
    json.dump(c, open(p, "w"))
else:
    sys.exit(2)
EOT
chmod +x "$tmp/stalwart-cli"
export JABALI_STALWART_CLI="$tmp/stalwart-cli"
export JABALI_STALWART_CONFIG="$tmp/config.json"
updates() { grep -c '"update"' "$tmp/calls.log" || true; }
setting() { python3 -c "import json,sys; print(json.load(open(sys.argv[1]+'/settings.json')).get('maxBufferedMemory'))" "$tmp"; }
cfgval() { python3 -c "import json,sys; print(json.load(open(sys.argv[1]+'/config.json')).get(sys.argv[2]))" "$tmp" "$1"; }
reset() {
  mem 8192
  units 'infinity\n2147483648\n3221225472\n' 'infinity\ninfinity\n'
  printf '{"id":"singleton","defaultHostname":"mx.example.test","defaultDomainId":"d1","maxBufferedMemory":null}\n' >"$tmp/settings.json"
  printf '{\n  "@type": "RocksDb",\n  "path": "/var/lib/stalwart",\n  "other": [1, 2]\n}\n' >"$tmp/config.json"
  chmod 0640 "$tmp/config.json"
  rm -f "$tmp/calls.log" "$tmp/warnings" "$tmp/logs"
}

reset
converge_stalwart_memory_budget 8446 token || { echo "FAIL: first run returned failure"; fail=1; }
[[ "$(setting)" == 536870912 ]] || { echo "FAIL: maxBufferedMemory is $(setting), want 536870912"; fail=1; }
[[ "$(cfgval cacheSize)" == 268435456 ]] || { echo "FAIL: cacheSize is $(cfgval cacheSize), want 268435456"; fail=1; }
[[ "$(cfgval path)" == /var/lib/stalwart && "$(cfgval other)" == "[1, 2]" ]] || { echo "FAIL: other config keys changed"; fail=1; }
[[ "$(stat -c %a "$tmp/config.json")" == 640 ]] || { echo "FAIL: config.json mode is $(stat -c %a "$tmp/config.json")"; fail=1; }
[[ "$(stat -c %u:%g "$tmp/config.json")" == "$(id -u):$(id -g)" ]] || { echo "FAIL: config.json owner changed"; fail=1; }
[[ "$(python3 -c "import json,sys; print(json.load(open(sys.argv[1]+'/settings.json'))['defaultHostname'])" "$tmp")" == mx.example.test ]] \
  || { echo "FAIL: another SystemSettings field changed"; fail=1; }

# A second run writes nothing.
rm -f "$tmp/calls.log"
before=$(stat -c %i "$tmp/config.json")
converge_stalwart_memory_budget 8446 token || { echo "FAIL: second run returned failure"; fail=1; }
[[ "$(updates)" == 0 ]] || { echo "FAIL: second run called update"; fail=1; }
[[ "$(stat -c %i "$tmp/config.json")" == "$before" ]] || { echo "FAIL: second run rewrote config.json"; fail=1; }

# Not a RocksDb descriptor: untouched, with a warning.
reset
printf '{"@type":"Sqlite","path":"/x"}\n' >"$tmp/config.json"
cp "$tmp/config.json" "$tmp/config.before"
converge_stalwart_memory_budget 8446 token || true
cmp -s "$tmp/config.json" "$tmp/config.before" || { echo "FAIL: a non-RocksDb config.json was changed"; fail=1; }
[[ -s "$tmp/warnings" ]] || { echo "FAIL: a non-RocksDb config.json gave no warning"; fail=1; }

# No default domain yet (server without a panel mail domain): update would be
# refused, so it is skipped; cacheSize is still set; not a failure.
reset
printf '{"id":"singleton","maxBufferedMemory":null}\n' >"$tmp/settings.json"
converge_stalwart_memory_budget 8446 token || { echo "FAIL: no default domain: converger returned failure"; fail=1; }
[[ "$(updates)" == 0 ]] || { echo "FAIL: no default domain: update was called"; fail=1; }
[[ "$(cfgval cacheSize)" == 268435456 ]] || { echo "FAIL: no default domain: cacheSize not set"; fail=1; }
[[ "$(setting)" == None ]] || { echo "FAIL: no default domain: maxBufferedMemory changed"; fail=1; }
[[ ! -s "$tmp/warnings" ]] || { echo "FAIL: no default domain gave a warning: $(cat "$tmp/warnings")"; fail=1; }
grep -q 'no default domain yet' "$tmp/logs" 2>/dev/null || { echo "FAIL: no default domain: no log line"; fail=1; }

# A refused write is reported.
reset
if FAKE_FAIL=1 converge_stalwart_memory_budget 8446 token; then
  echo "FAIL: a refused write returned success"; fail=1
fi

if [[ "$fail" -eq 0 ]]; then
  echo "PASS: test_stalwart_memory_budget_converger"
fi
exit "$fail"
