#!/usr/bin/env bash
# Live AppSec regression probes for WordPress Login with Google callbacks.
# Usage: google-scope.sh APPSEC_ADDRESS HOST SOURCE_IP
set -euo pipefail

if [[ $# -ne 3 ]]; then
  echo "usage: $0 APPSEC_ADDRESS HOST SOURCE_IP" >&2
  exit 2
fi

appsec=${1%/}
host=$2
source_ip=$3
command -v curl >/dev/null || { echo "curl is required" >&2; exit 2; }

tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT

good='loginSocial=google&state=x&code=4%2Fabc&scope=email%20profile%20https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fuserinfo.email%20openid%20https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fuserinfo.profile&authuser=0&prompt=none'

run_probe() {
  local number=$1 name=$2 expect=$3 query=$4
  local response="$tmpdir/response-$number" status verdict
  local args=(--silent --show-error --output "$response" --write-out '%{http_code}'
    --request GET "$appsec/"
    --header "X-Crowdsec-Appsec-Host: $host"
    --header "X-Crowdsec-Appsec-Ip: $source_ip"
    --header 'X-Crowdsec-Appsec-Verb: GET'
    --header "X-Crowdsec-Appsec-Uri: /wp-login.php?$query"
    --header 'X-Crowdsec-Appsec-User-Agent: jabali-appsec-google-scope-probe')
  if [[ -n ${CROWDSEC_APPSEC_API_KEY:-} ]]; then
    args+=(--header "X-Crowdsec-Appsec-Api-Key: $CROWDSEC_APPSEC_API_KEY")
  fi
  status=$(curl "${args[@]}")
  if [[ $expect == allowed && $status == 200 ]]; then
    verdict=PASS
  elif [[ $expect == blocked && $status == 403 ]]; then
    verdict=PASS
  else
    verdict=FAIL
  fi
  printf '%02d %-48s expected=%-7s status=%s %s\n' "$number" "$name" "$expect" "$status" "$verdict"
  [[ $verdict == PASS ]]
}

failures=0
probe() { run_probe "$@" || failures=$((failures + 1)); }

probe 1 'Google OAuth callback scopes' allowed "$good"
probe 2 'scope traversal' blocked 'scope=../../etc/passwd'
probe 3 'Google profile plus traversal' blocked 'scope=https://www.googleapis.com/auth/userinfo.profile%20../../.profile'
probe 4 'scope newline payload' blocked 'scope=profile%0a/etc/passwd'
probe 5 'traversal in another argument' blocked "$good&next=/home/x/.profile"
probe 6 'duplicate scope arguments' blocked "$good&scope=../../etc/passwd"

if (( failures > 0 )); then
  echo "$failures probe(s) failed" >&2
  exit 1
fi
echo 'All 6 Google scope AppSec probes passed.'
