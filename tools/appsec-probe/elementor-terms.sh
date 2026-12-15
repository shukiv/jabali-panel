#!/usr/bin/env bash
# Live AppSec regression probes for Elementor saves and WordPress term edits.
# Usage: elementor-terms.sh APPSEC_ADDRESS HOST SOURCE_IP
set -euo pipefail

if [[ $# -ne 3 ]]; then
  echo "usage: $0 APPSEC_ADDRESS HOST SOURCE_IP" >&2
  exit 2
fi

appsec=${1%/}
host=$2
source_ip=$3
command -v curl >/dev/null || { echo "curl is required" >&2; exit 2; }
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 2; }

tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT

metrics_snapshot() {
  local output=$1 cli=${CROWDSEC_CLI:-cscli}
  command -v "$cli" >/dev/null 2>&1 || return 1
  "$cli" metrics show appsec -o json >"$output" 2>/dev/null
}

metric_rule_deltas() {
  python3 - "$1" "$2" <<'PY'
import json
import sys

def rules(path):
    try:
        with open(path, encoding="utf-8") as stream:
            document = json.load(stream)
    except (OSError, ValueError):
        return {}
    found = {}
    def walk(value, key=""):
        if isinstance(value, dict):
            triggered = value.get("triggered")
            if key.isdigit() and isinstance(triggered, (int, float)):
                found[key] = int(triggered)
            for child_key, child in value.items():
                walk(child, str(child_key))
        elif isinstance(value, list):
            for child in value:
                walk(child, key)
    walk(document)
    return found

before, after = (rules(path) for path in sys.argv[1:3])
print(",".join(rule_id for rule_id in sorted(after, key=int)
               if after[rule_id] > before.get(rule_id, 0)))
PY
}

save_json='<div>Été — café “oui”; עברית</div><style>.box{color:#123}</style><script>if (index = 0) { document.body.dataset.ready = "yes"; }</script>'
save_actions=$(printf '%s' "$save_json" | python3 -c 'import json, sys, urllib.parse; print(urllib.parse.quote(json.dumps({"save_builder":{"elements":[{"html":sys.stdin.read()}]}}), safe=""))')
save_body="action=elementor_ajax&actions=$save_actions"
no_save_actions=$(printf '%s' "$save_json" | python3 -c 'import json, sys, urllib.parse; print(urllib.parse.quote(json.dumps({"widget":{"html":sys.stdin.read()}}), safe=""))')

dagesh_text=$(printf '%s' 'ספר בּ/ת־שמח לחג' | python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.stdin.read(), safe=""))')
terms="action=editedtag&tag_ID=1&description=$dagesh_text&name=category"

run_probe() {
  local number=$1 name=$2 expect=$3 uri=$4 body=${5-}
  local response="$tmpdir/response-$number" status rule_ids verdict
  local metrics_before="$tmpdir/metrics-before-$number.json" metrics_after="$tmpdir/metrics-after-$number.json"
  metrics_snapshot "$metrics_before" || true
  local args=(--silent --show-error --output "$response" --write-out '%{http_code}'
    --request GET "$appsec/"
    --header "X-Crowdsec-Appsec-Host: $host"
    --header "X-Crowdsec-Appsec-Ip: $source_ip"
    --header 'X-Crowdsec-Appsec-Verb: POST'
    --header "X-Crowdsec-Appsec-Uri: $uri"
    --header 'X-Crowdsec-Appsec-User-Agent: jabali-appsec-regression-probe'
    --header 'Content-Type: application/x-www-form-urlencoded')
  if [[ -n ${CROWDSEC_APPSEC_API_KEY:-} ]]; then
    args+=(--header "X-Crowdsec-Appsec-Api-Key: $CROWDSEC_APPSEC_API_KEY")
  fi
  if [[ -n $body ]]; then
    args+=(--data-binary "$body")
  fi
  status=$(curl "${args[@]}")
  metrics_snapshot "$metrics_after" || true
  rule_ids=$(metric_rule_deltas "$metrics_before" "$metrics_after")
  [[ -n $rule_ids ]] || rule_ids=$(grep -Eio '(rule[_ -]?id|id)["=: ]+[0-9]{5,8}' "$response" 2>/dev/null | grep -Eo '[0-9]{5,8}' | sort -u | paste -sd, - || true)
  [[ -n $rule_ids ]] || rule_ids='-'
  if [[ $expect == allowed && $status == 200 ]]; then
    verdict=PASS
  elif [[ $expect == blocked && $status == 403 ]]; then
    verdict=PASS
  else
    verdict=FAIL
  fi
  printf '%02d %-48s expected=%-7s status=%s rules=%s %s\n' "$number" "$name" "$expect" "$status" "$rule_ids" "$verdict"
  [[ $verdict == PASS ]]
}

failures=0
probe() { run_probe "$@" || failures=$((failures + 1)); }

probe 1 'Elementor real-shaped save' allowed '/wp-admin/admin-ajax.php' "$save_body"
probe 2 'same body with another action' blocked '/wp-admin/admin-ajax.php' "action=other&actions=$save_actions"
probe 3 'save plus XSS in another argument' blocked '/wp-admin/admin-ajax.php' "$save_body&other=%3Cscript%3Ealert(1)%3C%2Fscript%3E"
probe 4 'save plus SQLi in another argument' blocked '/wp-admin/admin-ajax.php' "$save_body&other=1%20UNION%20SELECT%201"
probe 5 'save plus traversal in another argument' blocked '/wp-admin/admin-ajax.php' "$save_body&other=../../etc/passwd"
probe 6 'GET action with different POST action' blocked '/wp-admin/admin-ajax.php?action=elementor_ajax' "action=other&actions=$save_actions"
probe 7 'duplicate POST action arguments' blocked '/wp-admin/admin-ajax.php' "action=elementor_ajax&action=other&actions=$save_actions"
probe 8 'action array' blocked '/wp-admin/admin-ajax.php' "action%5B%5D=elementor_ajax&actions=$save_actions"
probe 9 'GET actions argument' blocked "/wp-admin/admin-ajax.php?actions=$save_actions" 'action=elementor_ajax&actions=%7B%22save_builder%22%3A%7B%7D%7D'
probe 10 'actions without save_builder' blocked '/wp-admin/admin-ajax.php' "action=elementor_ajax&actions=$no_save_actions"
probe 11 'same payload on admin-post.php' blocked '/wp-admin/admin-post.php' "$save_body"
probe 12 'editedtag dagesh description' allowed '/wp-admin/edit-tags.php' "$terms"
probe 13 'editedtag with XSS description' blocked '/wp-admin/edit-tags.php' 'action=editedtag&tag_ID=1&description=%3Cscript%3Ealert(1)%3C%2Fscript%3E&name=category'
probe 14 'editedtag plus XSS name' blocked '/wp-admin/edit-tags.php' 'action=editedtag&tag_ID=1&description=%D7%A9%D7%9C%D7%95%D7%9D&name=%3Cscript%3Ealert(1)%3C%2Fscript%3E'
probe 15 'dagesh text in name' blocked '/wp-admin/edit-tags.php' "action=editedtag&tag_ID=1&description=x&name=$dagesh_text"
probe 16 'dagesh description, other action' blocked '/wp-admin/edit-tags.php' "action=add-tag&tag_ID=1&name=category&description=$dagesh_text"
probe 17 'subdirectory install save' allowed '/blog/wp-admin/admin-ajax.php' "$save_body"
probe 18 'admin-ajax.php/extra' blocked '/wp-admin/admin-ajax.php/extra' "$save_body"
probe 19 'admin-ajax.phpx' blocked '/wp-admin/admin-ajax.phpx' "$save_body"

if (( failures > 0 )); then
  echo "$failures probe(s) failed" >&2
  exit 1
fi
echo 'All 19 AppSec probes passed.'
