#!/usr/bin/env bash
# Verify certificate replacement preserves Stalwart's default reference.
set -euo pipefail

cd "$(dirname "$0")/../.."

script="${PUSH_CERT_SOURCE:-install/stalwart/jabali-stalwart-push-cert.sh}"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

cat >"$tmp/stalwart-cli" <<'STUB'
#!/usr/bin/env bash
set -u
case "$1 $2" in
  "query x:Certificate")
    n=0
    [[ -f "$STUB_QUERY_COUNT" ]] && n=$(cat "$STUB_QUERY_COUNT")
    n=$((n + 1))
    printf '%s\n' "$n" >"$STUB_QUERY_COUNT"
    if ((n <= 2)); then cat "$STUB_BEFORE"; else cat "$STUB_AFTER"; fi
    ;;
  "apply --continue-on-error")
    cat >/dev/null
    echo "apply" >>"$STUB_LOG"
    if [[ "${STUB_APPLY_FAIL:-0}" == 1 ]]; then
      echo 'fake-apply-error: quota' >&2
      exit 3
    fi
    ;;
  "get x:SystemSettings")
    echo "get-settings" >>"$STUB_LOG"
    printf '{"defaultCertificateId":"%s"}\n' "$STUB_DEFAULT_ID"
    ;;
  "update x:SystemSettings")
    echo "update-settings $4" >>"$STUB_LOG"
    if [[ "${STUB_UPDATE_FAIL:-0}" == 1 ]]; then
      echo 'invalidProperties | invalid singleton' >&2
      exit 7
    fi
    ;;
  "delete x:Certificate")
    id="$4"
    echo "delete $id" >>"$STUB_LOG"
    if [[ "${STUB_DELETE_FAIL_ID:-}" == "$id" ]]; then
      echo 'objectIsLinked | certificate is in use' >&2
      exit 8
    fi
    ;;
esac
exit 0
STUB
chmod +x "$tmp/stalwart-cli"
printf 'STALWART_RECOVERY_ADMIN=admin:test-only\n' >"$tmp/stalwart.env"
sed -e "s|^STW_CLI=.*|STW_CLI=\"$tmp/stalwart-cli\"|" \
    -e "s|^STW_ENV=.*|STW_ENV=\"$tmp/stalwart.env\"|" \
    "$script" >"$tmp/push-cert.sh"

openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj '/CN=mail.example.test' -addext 'subjectAltName=DNS:mail.example.test' \
  -keyout "$tmp/mail.key" -out "$tmp/mail.crt" 2>/dev/null
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj '/' -keyout "$tmp/nameless.key" -out "$tmp/nameless.crt" 2>/dev/null

old='{"subjectAlternativeNames":{"mail.example.test":true},"id":"old-cert"}'
new='{"subjectAlternativeNames":{"mail.example.test":true},"id":"new-cert"}'
printf '%s\n' "$old" >"$tmp/before"
printf '%s\n%s\n' "$old" "$new" >"$tmp/after"

run_case() {
  local cert_name="${1:-mail}"
  : >"$tmp/log"
  rm -f "$tmp/query-count"
  STUB_BEFORE="$tmp/before" STUB_AFTER="$tmp/after" STUB_LOG="$tmp/log" \
  STUB_QUERY_COUNT="$tmp/query-count" STUB_DEFAULT_ID="${STUB_DEFAULT_ID:-}" \
  STUB_UPDATE_FAIL="${STUB_UPDATE_FAIL:-0}" STUB_DELETE_FAIL_ID="${STUB_DELETE_FAIL_ID:-}" \
  STUB_APPLY_FAIL="${STUB_APPLY_FAIL:-0}" \
  JABALI_STALWART_CERT_PATH="$tmp/$cert_name.crt" JABALI_STALWART_KEY_PATH="$tmp/$cert_name.key" \
    bash "$tmp/push-cert.sh" >"$tmp/stdout" 2>"$tmp/stderr"
}

fail() { echo "FAIL: $*" >&2; exit 1; }
line_no() { grep -n -F "$1" "$tmp/log" | head -1 | cut -d: -f1 || true; }

# (a) A replaced default is moved to the new id before the old id is deleted.
STUB_DEFAULT_ID=old-cert
if ! run_case; then fail 'default replacement returned non-zero'; fi
u=$(line_no 'update-settings')
d=$(line_no 'delete old-cert')
[[ -n "$u" && -n "$d" && "$u" -lt "$d" ]] || fail 'default update did not precede the delete'
grep -Fq 'update-settings' "$tmp/log" || fail 'default update missing'

# (b) A non-default prior is deleted; a failed cleanup warns and returns 0.
STUB_DEFAULT_ID=some-other-cert
STUB_DELETE_FAIL_ID=old-cert
if ! run_case; then fail 'failed non-default delete returned non-zero'; fi
grep -Fq 'delete old-cert' "$tmp/log" || fail 'non-default prior was not deleted'
grep -Fq 'jabali-stalwart-push-cert: could not delete old certificate old-cert: objectIsLinked | certificate is in use' "$tmp/stderr" \
  || fail 'delete warning did not include the id and Stalwart error'
unset STUB_DELETE_FAIL_ID

# (c) An invalid SystemSettings update preserves the old default and fails.
STUB_DEFAULT_ID=old-cert
STUB_UPDATE_FAIL=1
if run_case; then fail 'failed default update returned zero'; fi
grep -Fq 'invalidProperties | invalid singleton' "$tmp/stderr" || fail 'Stalwart update error was not printed'
! grep -Fq 'delete old-cert' "$tmp/log" || fail 'default certificate was deleted after the failed update'
unset STUB_UPDATE_FAIL

# (d) A failed create prints Stalwart's error, preserves prior certificates,
# and returns the CLI status without attempting cleanup.
STUB_DEFAULT_ID=old-cert
STUB_APPLY_FAIL=1
if run_case; then fail 'failed certificate create returned zero'; else
  apply_rc=$?
fi
[[ "$apply_rc" -eq 3 ]] || fail "failed certificate create returned $apply_rc, want 3"
grep -Fq 'stalwart-cli apply failed' "$tmp/stderr" || fail 'create failure log line missing'
grep -Fq 'fake-apply-error: quota' "$tmp/stderr" || fail 'Stalwart create error was not printed'
! grep -Fq 'delete ' "$tmp/log" || fail 'prior certificate was deleted after failed create'
unset STUB_APPLY_FAIL

# (e) With no matching prior certificate, SystemSettings is not read or updated.
: >"$tmp/before"
: >"$tmp/after"
printf '%s\n' "$new" >"$tmp/after"
STUB_DEFAULT_ID=''
if ! run_case; then fail 'first certificate push returned non-zero'; fi
! grep -Fq 'settings' "$tmp/log" || fail 'SystemSettings was accessed without prior certificates'

# (f) A certificate with no CN or DNS SANs has no prior ids; it must not
# trip set -u while checking the empty prior-id array or access settings.
: >"$tmp/before"
: >"$tmp/after"
STUB_DEFAULT_ID=''
if ! run_case nameless; then fail "certificate with no names returned non-zero: $(cat "$tmp/stderr")"; fi
! grep -Fq 'settings' "$tmp/log" || fail 'SystemSettings was accessed for a certificate with no names'

echo 'OK: push-cert moves the default before replacement cleanup and handles failures safely'
