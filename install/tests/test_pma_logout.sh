#!/usr/bin/env bash
# install/tests/test_pma_logout.sh — logging out of phpMyAdmin ends the sign-in.
#
# phpMyAdmin's own logout only ends its own session; the signon session that
# holds the database login has to be ended by sso.php. Checks:
#   A. the rendered config sends logout to sso.php's logout action, with a
#      setting phpMyAdmin really reads (LogoutURL; there is no SignonLogoutURL)
#   B. sso.php's logout branch ends the session, expires the cookie with the
#      flags it was set with, and redirects to a fixed path
#
# Run from repo root:
#     bash install/tests/test_pma_logout.sh
#
# Exit 0 = pass.
set -euo pipefail

cd "$(dirname "$0")/../.."

fail=0
bad() { echo "FAIL: $*"; fail=1; }

sso=install/phpmyadmin/sso.php

# --- A. config -------------------------------------------------------------
cfg=$(awk '/config\.inc\.php" <<'"'"'CONFIGEOF'"'"'$/{on=1; next} on && /^CONFIGEOF$/{exit} on' install.sh)
[[ -n "$cfg" ]] || { echo "FAIL: config.inc.php heredoc not found in install.sh"; exit 1; }

logout_url=$(sed -n "s/^\\\$cfg\['Servers'\]\[1\]\['LogoutURL'\] = '\([^']*\)';.*/\1/p" <<<"$cfg")
if [[ "$logout_url" != "/phpmyadmin/sso.php?logout=1" ]]; then
  bad "config LogoutURL must be '/phpmyadmin/sso.php?logout=1', got '${logout_url:-<none>}'"
fi
if grep -q "SignonLogoutURL" <<<"$cfg"; then
  bad "config sets SignonLogoutURL, which phpMyAdmin does not read; use LogoutURL"
fi
# The logout URL stays on this host: no scheme, no host, nothing from the request.
if [[ "$logout_url" == *://* || "$logout_url" == //* ]]; then
  bad "LogoutURL must not carry a scheme or host"
fi
grep -q "\$_GET\['logout'\]" "$sso" || bad "sso.php does not read the logout action"

# --- B. run the logout branch -------------------------------------------------
if ! command -v php >/dev/null 2>&1; then
  echo "NOTE: php not installed — skipping the run of sso.php's logout branch"
else
  scratch=$(mktemp -d)
  trap 'rm -rf "$scratch"' EXIT
  mkdir -m 0700 "$scratch/sessions"
  # Same script, only the save path points into the scratch folder.
  sed "s#/var/lib/jabali-pma/sessions#$scratch/sessions#" "$sso" > "$scratch/sso.php"
  # Real HTTP through PHP's built-in server: the CLI does not keep headers.
  command -v curl >/dev/null 2>&1 || { echo "FAIL: curl is needed for the logout run"; exit 1; }
  port=$((20000 + RANDOM % 20000))
  php -n -S "127.0.0.1:$port" -t "$scratch" >/dev/null 2>&1 &
  srv=$!
  trap 'kill "$srv" 2>/dev/null || true; rm -rf "$scratch"' EXIT
  for _ in $(seq 1 50); do
    curl -s -o /dev/null "http://127.0.0.1:$port/" && break
    sleep 0.1
  done

  sid=abcdef0123456789abcdef0123456789
  seed() {
    printf '%s' 'PMA_single_signon_user|s:4:"root";PMA_single_signon_password|s:3:"pwd";PMA_single_signon_host|s:9:"localhost";PMA_single_signon_port|s:4:"3306";' > "$scratch/sessions/sess_$sid"
  }
  # prints "CODE:<status>" and "H:<header>" lines
  run() {
    local cookie=()
    [[ -n "$2" ]] && cookie=(-H "Cookie: SignonSession=$2")
    curl -s -i --max-time 10 "${cookie[@]}" "http://127.0.0.1:$port/sso.php?$1" \
      | tr -d '\r' | awk 'NR==1{print "CODE:" $2; next} /^$/{h=1} !h{print "H:" $0}'
  }

  check_logout() { # label query cookie
    local label=$1 out loc cookie
    out=$(run "$2" "$3")
    loc=$(sed -n 's/^H:Location: //p' <<<"$out")
    cookie=$(grep -i '^H:Set-Cookie: SignonSession=' <<<"$out" | tail -1 || true)
    if [[ "$loc" != "/" ]]; then
      bad "$label: Location must be the fixed path '/', got '${loc:-<none>}'"
    fi
    if ! grep -q '^CODE:302$' <<<"$out"; then
      bad "$label: status must be 302"
    fi
    for want in 'SignonSession=deleted' 'Max-Age=0' 'path=/phpmyadmin/' 'secure' 'HttpOnly' 'SameSite=Lax'; do
      if ! grep -qi -- "$want" <<<"$cookie"; then
        bad "$label: expiring cookie lacks '$want' (got: ${cookie:-<none>})"
      fi
    done
    if grep -q 'evil' <<<"$out"; then
      bad "$label: output carries the request-supplied target"
    fi
  }

  seed
  check_logout "logout" "logout=1" "$sid"
  [[ ! -e "$scratch/sessions/sess_$sid" ]] || bad "logout left the session file behind"

  seed
  check_logout "logout with next=" "logout=1&next=https://evil.example/&redirect=//evil.example&url=https://evil.example" "$sid"
  [[ ! -e "$scratch/sessions/sess_$sid" ]] || bad "logout with next= left the session file behind"

  # No token needed, and no cookie needed.
  check_logout "logout without cookie" "logout=1" ""

  # Session folder missing: still expire the cookie and redirect.
  mv "$scratch/sessions" "$scratch/sessions-gone"
  check_logout "logout with missing folder" "logout=1" "$sid"
  mv "$scratch/sessions-gone" "$scratch/sessions"

  # Control: without the action nothing changes (still the 400 page).
  out=$(run "" "")
  grep -q '^CODE:400$' <<<"$out" || bad "control: no action and no token must still be the 400 page"
fi

if [[ "$fail" -ne 0 ]]; then
  exit 1
fi
echo "PASS: phpMyAdmin logout ends the sign-in"
