#!/usr/bin/env bash
# jabali-stalwart-push-cert.sh — push /etc/jabali/tls/panel-mail.{crt,key}
# into Stalwart as the default TLS certificate (Certificate object via
# the JMAP management API). Without this, Stalwart serves its rcgen
# self-signed cert (CN=rcgen self signed cert, SAN=localhost) on
# IMAPS/465/587 and every external mail client rejects the handshake.
#
# Idempotent: deletes any previously-pushed Certificate named
# "jabali-panel-mail" then re-creates it from the current on-disk PEM.
# Safer than update-or-create because Stalwart treats Certificate.name
# as immutable — a content drift between disk + Stalwart resolves to
# "create with new contents" rather than partial updates.
#
# Invoked by:
#   - install.sh after _install_stalwart_apply (first push)
#   - install/letsencrypt/jabali-panel-cert.sh on certbot renewal of the
#     mail.<panel-hostname> lineage (kind=mail)
#
# Reads creds from /etc/jabali-panel/stalwart.env (STALWART_RECOVERY_ADMIN
# = "admin:<password>"). Talks to the loopback JMAP listener on
# 127.0.0.1:8446. set -euo pipefail.

set -euo pipefail

# Caller can override the cert/key/name trio via env vars so the M6.6
# per-domain mail TLS path can re-use this same script for tenant
# domains. Default is the M6.4 panel-hostname mail cert.
CERT_PATH="${JABALI_STALWART_CERT_PATH:-/etc/jabali/tls/panel-mail.crt}"
KEY_PATH="${JABALI_STALWART_KEY_PATH:-/etc/jabali/tls/panel-mail.key}"
CERT_NAME="${JABALI_STALWART_CERT_NAME:-jabali-panel-mail}"
STW_URL="${STALWART_URL:-http://127.0.0.1:8446}"
STW_ENV="/etc/jabali-panel/stalwart.env"
STW_CLI="/usr/local/bin/stalwart-cli"

log() { echo "jabali-stalwart-push-cert: $*" >&2; }

if [[ ! -x "$STW_CLI" ]]; then
  log "stalwart-cli not found at $STW_CLI — skipping"
  exit 0
fi
if [[ ! -f "$CERT_PATH" || ! -f "$KEY_PATH" ]]; then
  log "$CERT_PATH or $KEY_PATH missing — nothing to push"
  exit 0
fi
if [[ ! -f "$STW_ENV" ]]; then
  log "$STW_ENV missing — cannot resolve admin creds, skipping"
  exit 0
fi
if ! command -v jq >/dev/null; then
  log "jq missing — required for JSON-escape of PEM contents, skipping"
  exit 0
fi

# Parse STALWART_RECOVERY_ADMIN=admin:<password> from the env file.
admin_line="$(grep -E '^STALWART_RECOVERY_ADMIN=' "$STW_ENV" | head -1 | cut -d= -f2-)"
if [[ -z "$admin_line" ]]; then
  log "STALWART_RECOVERY_ADMIN not set in $STW_ENV — cannot push, skipping"
  exit 0
fi
admin_user="${admin_line%%:*}"
admin_pass="${admin_line#*:}"
if [[ -z "$admin_user" || -z "$admin_pass" ]]; then
  log "STALWART_RECOVERY_ADMIN malformed in $STW_ENV — cannot push, skipping"
  exit 0
fi

# Wait briefly for Stalwart to come up. The mgmt API is the same socket
# Stalwart starts listening on after RocksDB open + Bootstrap apply.
ready=0
for _ in 1 2 3 4 5 6 7 8 9 10; do
  if STALWART_URL="$STW_URL" STALWART_USER="$admin_user" STALWART_PASSWORD="$admin_pass" \
      "$STW_CLI" query x:Certificate --json >/dev/null 2>&1; then
    ready=1
    break
  fi
  sleep 2
done
if [[ "$ready" != "1" ]]; then
  log "stalwart-cli could not reach $STW_URL after 10 retries — leaving cert un-pushed"
  exit 0
fi

# Find every prior Certificate serving ANY name the new cert covers.
# Keep these until the new certificate is created and any default reference
# has been moved: Stalwart refuses to delete its default certificate.
#
# `stalwart-cli query x:Certificate --json` emits ONE JSON object per
# line (NDJSON), each shaped:
#   {"subjectAlternativeNames":{"mail.example.com":true},"id":"<opaque>"}
# The `id` is a Stalwart-assigned opaque handle, NOT the name we pass
# on create — so we can't match prior certs by CERT_NAME. Match by SAN
# instead: collect the names the new cert covers (its CN plus every DNS
# SAN) and delete every registry entry whose SAN set contains any of
# them. Matching the CN alone missed a cert whose CN is a name the
# registry has not seen yet — a renamed or custom shared mail hostname
# (JAB-390) whose transition cert also covers the old name — so the old
# entry survived and Stalwart kept serving the OLD certificate. The
# delete stays scoped to this cert's own names: the panel cert and each
# tenant's per-domain cert never share one.
#
# Robust under `set -euo pipefail`: the old `jq '.[] | select(.id...)'`
# crashed with "Cannot index string with string" because the output is
# NDJSON objects, not a JSON array — `.[]` iterated an object's values
# (the SAN map + the id string) and `.id` on the string aborted the
# whole script before the create ever ran (GH #132: per-domain mail
# cert never reached Stalwart).
primary_san="$(openssl x509 -in "$CERT_PATH" -noout -subject 2>/dev/null \
  | sed -n 's/.*CN *= *\([^,]*\).*/\1/p' | head -1)"
# DNS names compare case-insensitively: both sides are lower-cased.
cert_names_json="$(
  {
    printf '%s\n' "$primary_san"
    openssl x509 -in "$CERT_PATH" -noout -ext subjectAltName 2>/dev/null \
      | tail -n +2 | tr ',' '\n' | sed -n 's/^[[:space:]]*DNS:[[:space:]]*//p'
  } | tr '[:upper:]' '[:lower:]' | sed '/^[[:space:]]*$/d' | jq -Rsc 'split("\n") | map(select(length > 0)) | unique'
)"
prior_ids=()
if [[ "$cert_names_json" != "[]" && -n "$cert_names_json" ]]; then
  mapfile -t prior_ids < <(
    STALWART_URL="$STW_URL" STALWART_USER="$admin_user" STALWART_PASSWORD="$admin_pass" \
      "$STW_CLI" query x:Certificate --json 2>/dev/null \
      | jq -r --argjson names "$cert_names_json" \
          'select(any((.subjectAlternativeNames // {}) | keys[] | ascii_downcase; IN($names[])))
           | .id' 2>/dev/null || true
  )
fi

# Build the create plan with JSON-escaped PEM. jq -Rs reads stdin raw +
# emits a single JSON-string literal — handles newlines, quotes, the
# whole bundle.
cert_pem_json="$(jq -Rs . <"$CERT_PATH")"
key_pem_json="$(jq -Rs . <"$KEY_PATH")"

# stalwart-cli v1.0.7 dropped JSON-array plans and now only accepts
# NDJSON (one top-level object per line). Emit the single create op
# directly on one line + feed via --stdin.
plan_file="$(mktemp -t jabali-stalwart-cert-plan.XXXXXX.ndjson)"
trap 'rm -f "$plan_file"' EXIT
# Stalwart's Certificate schema types `certificate` as object<PublicText>
# and `privateKey` as object<SecretText> — both are tagged-enum wrappers.
# A raw PEM string is rejected with
#   invalidPatch | Missing or invalid '@type' property in object
# Both variants share @type "Text" (NOT "PublicText" / "SecretText" as
# the schema label might suggest) — Stalwart distinguishes the two by
# the INNER field name:
#   PublicText: {"@type":"Text","value":"<PEM>"}
#   SecretText: {"@type":"Text","secret":"<PEM>"}   <-- note: secret, not value
# Probed empirically against stalwart-cli 1.0.7 + Stalwart 0.16.6 on
# 2026-05-24. Same scar pattern as the M6 wt-c JMAP `Manual` regression
# (feedback_schema_enumerate_kinds_not_names.md) — schema property
# KINDS matter, and inner field names are NOT uniform across
# tagged-enum variants of the same @type.
# Use a fresh object key so Stalwart can accept the new certificate while the
# current one is still present and may still be the default.
create_name="${CERT_NAME}-$(date +%s)-$$"
jq -nc --arg name "$create_name" --argjson cert "$cert_pem_json" --argjson key "$key_pem_json" \
  '{"@type":"create","object":"x:Certificate","value":{($name):{
      "certificate":{"@type":"Text","value":$cert},
      "privateKey":{"@type":"Text","secret":$key}
   }}}' \
  >"$plan_file"

push_rc=0
push_out="$(STALWART_URL="$STW_URL" STALWART_USER="$admin_user" STALWART_PASSWORD="$admin_pass" \
  "$STW_CLI" apply --continue-on-error --stdin <"$plan_file" 2>&1)" || push_rc=$?
# A failed create means there is no new certificate to move the default to;
# preserve every prior entry and return the CLI's failure status.
if (( push_rc != 0 )); then
  log "stalwart-cli apply failed — Stalwart will keep serving the previous cert"
  printf '%s\n' "$push_out" | head -5 >&2
  exit "$push_rc"
fi

# If one of the certificates being replaced is Stalwart's default, move the
# singleton reference first. This update may fail on hosts whose existing
# SystemSettings singleton is invalid; surface the CLI error and preserve the
# old default certificate in that case.
if ((${#prior_ids[@]} > 0)); then
  # Resolve the newly-created certificate id by subtracting the ids observed
  # before apply from the matching SAN entries afterward.
  new_id="$(STALWART_URL="$STW_URL" STALWART_USER="$admin_user" STALWART_PASSWORD="$admin_pass" \
    "$STW_CLI" query x:Certificate --json 2>/dev/null \
    | jq -r --argjson names "$cert_names_json" --argjson prior "$(printf '%s\n' "${prior_ids[@]}" | jq -Rsc 'split("\n") | map(select(length > 0))')" \
        'select(any((.subjectAlternativeNames // {}) | keys[] | ascii_downcase; IN($names[])))
         | .id | select(. as $id | ($prior | index($id) | not))' 2>/dev/null \
    | head -1 || true)"
  if [[ -z "$new_id" ]]; then
    log "could not resolve the newly-created certificate id — leaving prior certificates in place"
    exit 1
  fi

  settings_out="$(STALWART_URL="$STW_URL" STALWART_USER="$admin_user" STALWART_PASSWORD="$admin_pass" \
    "$STW_CLI" get x:SystemSettings --json 2>&1)" || {
    settings_rc=$?
    log "could not read Stalwart SystemSettings:"
    printf '%s\n' "$settings_out" >&2
    exit "$settings_rc"
  }
  default_id="$(printf '%s\n' "$settings_out" | jq -r '.defaultCertificateId // empty' 2>/dev/null || true)"
  for prior_id in "${prior_ids[@]}"; do
    [[ "$prior_id" == "$default_id" ]] || continue
    settings_out="$(STALWART_URL="$STW_URL" STALWART_USER="$admin_user" STALWART_PASSWORD="$admin_pass" \
      "$STW_CLI" update x:SystemSettings --json "$(jq -cn --arg id "$new_id" '{defaultCertificateId:$id}')" 2>&1)" || {
      settings_rc=$?
      log "could not move Stalwart's default certificate to '$new_id':"
      printf '%s\n' "$settings_out" >&2
      exit "$settings_rc"
    }
    break
  done
fi

# Delete old entries only after the replacement exists and the default has
# moved. A failed cleanup is non-fatal, but the Stalwart error is preserved.
for prior_id in "${prior_ids[@]:-}"; do
  [[ -n "$prior_id" ]] || continue
  delete_out="$(STALWART_URL="$STW_URL" STALWART_USER="$admin_user" STALWART_PASSWORD="$admin_pass" \
    "$STW_CLI" delete x:Certificate --ids "$prior_id" 2>&1)" || {
    log "could not delete old certificate $prior_id: $delete_out"
  }
done

log "pushed Stalwart Certificate '$CERT_NAME' from $CERT_PATH ($(stat -c %Y "$CERT_PATH" | xargs -I{} date -d @{} -Iseconds))"
