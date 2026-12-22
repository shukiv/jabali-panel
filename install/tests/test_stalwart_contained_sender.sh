#!/usr/bin/env bash
# install/tests/test_stalwart_contained_sender.sh
#
# converge_stalwart_contained_sender sets Stalwart's MtaStageMail.isSenderAllowed
# so Stalwart refuses mail from a contained domain's sender at the MAIL FROM
# stage (550 5.7.1). The panel's reconciler keeps the domain list in the
# in-memory lookup "jabali-contained" via the agent verb mail.contained.sync.
#
# Behavioural: extracts the function from install.sh and runs it against a
# fake stalwart-cli.
#
# Run from repo root:
#     bash install/tests/test_stalwart_contained_sender.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
fn_src=$(awk '/^converge_stalwart_contained_sender\(\) \{$/,/^\}$/' install.sh)
if [[ -z "$fn_src" ]]; then
  echo "FAIL: converge_stalwart_contained_sender() not found in install.sh"
  exit 1
fi
eval "$fn_src"

_log() { :; }
_ok() { :; }
_warn() { printf 'WARN %s\n' "$*" >>"$FAKE_DIR/warnings"; }

if ! grep -q '^  converge_stalwart_contained_sender "\$jmap_port" "\$admin_token" || true$' install.sh; then
  echo "FAIL: install.sh never calls converge_stalwart_contained_sender"
  fail=1
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export FAKE_DIR="$tmp"

# Fake stalwart-cli. State: mtamail.json. Every call's argv goes to calls.log.
cat >"$tmp/stalwart-cli" <<'EOF'
#!/usr/bin/env python3
import json, os, sys
d = os.environ["FAKE_DIR"]
args = sys.argv[1:]
with open(os.path.join(d, "calls.log"), "a") as f:
    f.write(json.dumps(args) + "\n")
if os.environ.get("FAKE_FAIL") and args[0] == "update":
    sys.stderr.write("refused\n"); sys.exit(1)
def load(n): return json.load(open(os.path.join(d, n)))
def save(n, v): json.dump(v, open(os.path.join(d, n), "w"))
def body():
    assert "--stdin" in args, "payload not on stdin"
    return json.loads(sys.stdin.read())
op, obj = args[0], args[1]
if op == "get" and obj == "MtaStageMail":
    print(json.dumps(load("mtamail.json")))
elif op == "update" and obj == "MtaStageMail":
    m = load("mtamail.json"); m.update(body()); save("mtamail.json", m)
else:
    sys.stderr.write("fake: unexpected %r\n" % args); sys.exit(2)
EOF
chmod +x "$tmp/stalwart-cli"
export JABALI_STALWART_CLI="$tmp/stalwart-cli"

# Stalwart 1.2.2's shipped MtaStageMail (probed with stalwart-cli 2.0.1).
# isSenderAllowed.match is {} (empty) with else as shown.
shipped() {
  cat >"$tmp/mtamail.json" <<'EOF'
{"isSenderAllowed":{"match":{},"else":"!is_empty(authenticated_as) || !key_exists('spam-block', sender_domain)"},"rewrite":{"match":{},"else":"false"},"script":{"match":{},"else":"false"},"id":"singleton"}
EOF
  rm -f "$tmp/calls.log" "$tmp/warnings"
}

q() { python3 -c "$1" "$tmp"; }

# 1. A shipped box gets the contained-sender expression.
shipped
if ! converge_stalwart_contained_sender 8446 token; then
  echo "FAIL: shipped box: converger returned failure"
  fail=1
fi
check=$(q '
import json, sys
d = sys.argv[1]
m = json.load(open(d + "/mtamail.json"))
isa = m["isSenderAllowed"]
W = "!key_exists(\x27jabali-contained\x27, sender_domain) && !key_exists(\x27jabali-contained\x27, strip_suffix(sender_domain, \x27.\x27)) && (!is_empty(authenticated_as) || !key_exists(\x27spam-block\x27, sender_domain))"
bad = []
if isa.get("match") != {}: bad.append("match not {}")
if isa["else"] != W: bad.append("else not the contained-sender expression")
# rewrite/script untouched
if m["rewrite"]["else"] != "false": bad.append("touched rewrite")
if m["script"]["else"] != "false": bad.append("touched script")
print("\n".join(bad))
')
if [[ -n "$check" ]]; then
  while IFS= read -r l; do echo "FAIL: shipped box: $l"; done <<<"$check"
  fail=1
fi
# Verify exactly one update call with the right payload on stdin.
update_calls=$(q '
import json, sys
calls = [json.loads(l) for l in open(sys.argv[1] + "/calls.log")]
updates = [c for c in calls if c[0] == "update" and c[1] == "MtaStageMail"]
print(len(updates))
')
if [[ "$update_calls" != "1" ]]; then
  echo "FAIL: shipped box: want exactly 1 update, got $update_calls"
  fail=1
fi

# 2. A second run writes nothing.
rm -f "$tmp/calls.log"
converge_stalwart_contained_sender 8446 token || { echo "FAIL: second run returned failure"; fail=1; }
if grep -q '"update"' "$tmp/calls.log"; then
  echo "FAIL: second run wrote again: $(grep '"update"' "$tmp/calls.log" | tr '\n' ' ')"
  fail=1
fi

# 3. An operator's custom value: nothing is written, a warning says so,
# and the function reports failure.
shipped
q '
import json, sys
p = sys.argv[1] + "/mtamail.json"; m = json.load(open(p))
m["isSenderAllowed"] = {"match": {}, "else": "true"}
json.dump(m, open(p, "w"))
' >/dev/null
if converge_stalwart_contained_sender 8446 token; then
  echo "FAIL: hand-changed value: converger returned success"
  fail=1
fi
if grep -q '"update"' "$tmp/calls.log"; then
  echo "FAIL: hand-changed value: converger wrote something"
  fail=1
fi
if ! grep -q 'isSenderAllowed' "$tmp/warnings" 2>/dev/null; then
  echo "FAIL: hand-changed value: no warning naming it"
  fail=1
fi

# 4. Match missing: the shipped JSON has no "match" key in isSenderAllowed
# (Stalwart returns {} which stalwart-cli 2.0.1 may or may not omit).
# Test that a missing match is treated as shipped.
shipped
q '
import json, sys
p = sys.argv[1] + "/mtamail.json"; m = json.load(open(p))
del m["isSenderAllowed"]["match"]
json.dump(m, open(p, "w"))
' >/dev/null
converge_stalwart_contained_sender 8446 token || { echo "FAIL: missing match: converger returned failure"; fail=1; }
# match should now be {} after the update.
isa=$(q 'import json,sys; m=json.load(open(sys.argv[1]+"/mtamail.json")); print(m["isSenderAllowed"]["match"])')
if [[ "$isa" != "{}" ]]; then
  echo "FAIL: missing match not converged, got $isa"
  fail=1
fi

# 5. A cli error is reported.
shipped
if FAKE_FAIL=1 converge_stalwart_contained_sender 8446 token; then
  echo "FAIL: a refused write returned success"
  fail=1
fi
if ! grep -q 'isSenderAllowed' "$tmp/warnings" 2>/dev/null; then
  echo "FAIL: refused write: no warning"
  fail=1
fi

# 6. A value that contains our clause but adds operator rules is treated
# as hand-changed: nothing is written, a warning, return 1.
shipped
q '
import json, sys
p = sys.argv[1] + "/mtamail.json"; m = json.load(open(p))
m["isSenderAllowed"] = {"match": {}, "else": "!key_exists(\x27jabali-contained\x27, sender_domain) && my_operator_rule"}
json.dump(m, open(p, "w"))
' >/dev/null
if converge_stalwart_contained_sender 8446 token; then
  echo "FAIL: value containing our clause plus operator rules: converger returned success"
  fail=1
fi
if grep -q '"update"' "$tmp/calls.log"; then
  echo "FAIL: value containing our clause plus operator rules: converger wrote something"
  fail=1
fi
if ! grep -q 'isSenderAllowed' "$tmp/warnings" 2>/dev/null; then
  echo "FAIL: value containing our clause plus operator rules: no warning"
  fail=1
fi

# 7. The token never appears in the fake cli's logged argv.
shipped
converge_stalwart_contained_sender 8446 MySecretToken || true
if grep -q 'MySecretToken' "$tmp/calls.log"; then
  echo "FAIL: token appeared in fake cli argv"
  fail=1
fi

# 8. The written expression contains the strip_suffix clause.
shipped
converge_stalwart_contained_sender 8446 token || true
isa_else=$(q 'import json,sys; m=json.load(open(sys.argv[1]+"/mtamail.json")); print(m["isSenderAllowed"]["else"])')
if [[ "$isa_else" != *"strip_suffix(sender_domain, '.')"* ]]; then
  echo "FAIL: written expression missing strip_suffix clause"
  fail=1
fi

if [[ "$fail" -eq 0 ]]; then
  echo "PASS: test_stalwart_contained_sender"
fi
exit "$fail"