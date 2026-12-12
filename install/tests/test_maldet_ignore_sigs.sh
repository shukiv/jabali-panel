#!/usr/bin/env bash
# install/tests/test_maldet_ignore_sigs.sh — managed LMD ignore_sigs merge
# and the Plesk WP Toolkit wp-config.php false positive.
set -euo pipefail

cd "$(dirname "$0")/../.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

merge_fn=$(awk '$0 == "merge_maldet_ignore_sigs() {" {p=1} p {print} p && /^}/ {exit}' install.sh)
if [[ -z "$merge_fn" ]]; then
  echo "FAIL: merge_maldet_ignore_sigs() not found in install.sh"
  exit 1
fi
eval "$merge_fn"

sig='Wordpress_Config_Webshell_Preprend'
fail() { echo "FAIL: $*" >&2; exit 1; }
assert_contents() {
  local file="$1" expected="$2"
  [[ "$(cat "$file")" == "$expected" ]] || fail "unexpected contents in $file: $(cat "$file" | tr '\n' '|')"
  ! grep -q '^[[:space:]]*$' "$file" || fail "blank or whitespace-only line written to $file"
}

# Empty files receive one managed line, and repeated runs are byte-identical.
: >"$tmp/empty"
merge_maldet_ignore_sigs "$tmp/empty" "$sig"
assert_contents "$tmp/empty" "$sig"
first_hash=$(sha256sum "$tmp/empty")
merge_maldet_ignore_sigs "$tmp/empty" "$sig"
[[ "$(sha256sum "$tmp/empty")" == "$first_hash" ]] || fail "second run changed an already-merged file"

# Remove pre-existing whitespace-only patterns, which could match signatures.
printf '   \n\t\n' >"$tmp/whitespace-only"
merge_maldet_ignore_sigs "$tmp/whitespace-only" "$sig"
assert_contents "$tmp/whitespace-only" "$sig"

# Preserve administrator patterns and add the managed rule exactly once.
printf '%s\n' 'admin.signature' "$sig" 'another.admin.signature' >"$tmp/admin"
merge_maldet_ignore_sigs "$tmp/admin" "$sig"
assert_contents "$tmp/admin" $'admin.signature\nWordpress_Config_Webshell_Preprend\nanother.admin.signature'
[[ "$(grep -Fxc "$sig" "$tmp/admin")" -eq 1 ]] || fail "managed pattern duplicated"

# A missing final newline is separated correctly before an appended entry.
printf '%s' 'admin.without-newline' >"$tmp/no-final-newline"
merge_maldet_ignore_sigs "$tmp/no-final-newline" "$sig"
assert_contents "$tmp/no-final-newline" $'admin.without-newline\nWordpress_Config_Webshell_Preprend'

# The pinned signature-base rule checks a PHP file under 400KB, with the
# WordPress marker beyond byte 1000, DB_NAME and wp-settings, and no iThemes
# marker. Its relevant source is in thor-webshells.yar at SIGBASE_COMMIT.
long_fixture=install/tests/fixtures/wp-config-plesk-long-token.php
short_fixture=install/tests/fixtures/wp-config-short-token.php
[[ "$(wc -c <"$long_fixture")" -lt 409600 ]] || fail "long-token fixture is too large"
[[ "$(grep -boF ' * @package WordPress' "$long_fixture" | cut -d: -f1)" -gt 1000 ]] || fail "long-token header is not beyond byte 1000"
[[ "$(grep -boF ' * @package WordPress' "$short_fixture" | cut -d: -f1)" -le 1000 ]] || fail "control header is not within first 1000 bytes"
for fixture in "$long_fixture" "$short_fixture"; do
  grep -qF "<?php" "$fixture" || fail "$fixture lacks PHP opener"
  grep -qF "define('WP_TOOLKIT_API_TOKEN', '" "$fixture" || fail "$fixture lacks the Plesk token define"
  grep -qF 'define('\''DB_NAME' "$fixture" || fail "$fixture lacks DB_NAME"
  grep -qF "require_once(ABSPATH . 'wp-settings.php');" "$fixture" || fail "$fixture lacks wp-settings include"
done

# A minimal executable copy of this pinned rule's relevant condition allows
# this regression check to run without network access or a signature-base checkout.
rule_file="$tmp/wp-config-rule.yar"
cat >"$rule_file" <<'YARA'
rule Wordpress_Config_Webshell_Preprend {
  strings:
    $x1 = " * @package WordPress" fullword ascii
    $s1 = "define('DB_NAME'," ascii
    $s2 = "require_once(ABSPATH . 'wp-settings.php');" ascii
    $fp1 = "iThemes Security Config" ascii
  condition:
    uint32(0) == 0x68703f3c and filesize < 400KB and
    $x1 and all of ($s*) and not $x1 in (0..1000) and not 1 of ($fp*)
}
YARA

run_yara() {
  if command -v yara >/dev/null 2>&1; then
    yara "$rule_file" "$1"
  else
    yr scan "$rule_file" "$1"
  fi
}
if command -v yara >/dev/null 2>&1 || command -v yr >/dev/null 2>&1; then
  long_hit=$(run_yara "$long_fixture")
  [[ "$long_hit" == *"$sig"* ]] || fail "YARA did not match the long-token fixture: $long_hit"
  short_hit=$(run_yara "$short_fixture")
  [[ -z "$short_hit" ]] || fail "YARA unexpectedly matched the control fixture: $short_hit"
  # LMD represents YARA names as {YARA}<rule> and filters the name column
  # with each ignore_sigs regex before quarantine.
  printf '/tmp/wp-config.php\t{YARA}%s\n' "$sig" >"$tmp/manifest"
  awk -F '\t' -v pat="$sig" '$2 !~ pat { print }' "$tmp/manifest" >"$tmp/filtered"
  [[ ! -s "$tmp/filtered" ]] || fail "ignore_sigs pattern did not filter the YARA manifest hit"
  echo "PASS: YARA rule matches long-token fixture; control and ignored manifest do not match"
else
  echo "SKIP: yara and yr unavailable; YARA execution check skipped"
fi

echo "PASS: LMD ignore_sigs merge is idempotent and preserves admin entries"
