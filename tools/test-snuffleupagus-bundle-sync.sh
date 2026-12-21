#!/usr/bin/env bash
# TDD: provision must re-mirror the snuffleupagus rule bundle into
# /usr/share so the reconciler (which prefers /usr/share over the repo
# fallback and only falls back if /usr/share is ABSENT) renders the
# UPDATED rules on an existing host. Without this, a jabali update that
# ships a 00-base.rules change (e.g. the phar whitelist fix 171b4ff4)
# never reaches existing hosts: stale /usr/share -> stale active.rules.
#
# Contract: ensure_snuffleupagus_bundle_synced <repo_rules> <share_dir>
# mirrors active and pending rules into their corresponding directories.
set -uo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
fail=0; note(){ printf '%s\n' "$*"; }
sandbox="$(mktemp -d)"; trap 'rm -rf "$sandbox"' EXIT
repo="$sandbox/repo"; share="$sandbox/share"
mkdir -p "$repo" "$share"
# repo has the NEW rule (phar); share has the OLD (stale) one
printf 'sp.wrappers_whitelist.list("file,php,http,https,data,phar");\n' > "$repo/00-base.rules"
printf 'sp.wrappers_whitelist.list("file,php,http,https,data");\n' > "$share/00-base.rules"
printf 'X\n' > "$repo/10-wordpress.rules"
mkdir -p "$repo/pending" "$share/pending"
chmod 0700 "$share/pending"
printf 'trial base\n' > "$repo/pending/00-base.rules"
printf 'old trial base\n' > "$share/pending/00-base.rules"
printf 'trial overlay\n' > "$repo/pending/10-trial.rules"
printf 'trial readme\n' > "$repo/pending/README.md"
printf 'old top-level rule\n' > "$share/10-trial.rules"
printf 'old trial rule\n' > "$share/pending/99-stale.rules"

if ! grep -q '^ensure_snuffleupagus_bundle_synced()' "$REPO_ROOT/install.sh"; then
  note "FAIL: ensure_snuffleupagus_bundle_synced() not defined (RED expected pre-fix)"; exit 1
fi
eval "$(awk '/^ensure_snuffleupagus_bundle_synced\(\) \{/,/^\}/' "$REPO_ROOT/install.sh")"
_log(){ :;}; _warn(){ :;}; _ok(){ :;}

ensure_snuffleupagus_bundle_synced "$repo" "$share"

if grep -q 'phar' "$share/00-base.rules"; then
  note "PASS: stale share 00-base.rules refreshed with phar"
else note "FAIL: share 00-base.rules still stale (no phar)"; fail=1; fi
[[ -f "$share/10-wordpress.rules" ]] && note "PASS: new bundle file mirrored" \
  || { note "FAIL: 10-wordpress.rules not mirrored"; fail=1; }
cmp -s "$repo/pending/00-base.rules" "$share/pending/00-base.rules" \
  && cmp -s "$repo/pending/10-trial.rules" "$share/pending/10-trial.rules" \
  && cmp -s "$repo/pending/README.md" "$share/pending/README.md" \
  && note "PASS: changed and new pending rules and README mirrored" \
  || { note "FAIL: pending mirror missing or stale"; fail=1; }
[[ ! -e "$share/pending/99-stale.rules" ]] && note "PASS: stale pending rule pruned" \
  || { note "FAIL: stale pending rule survived"; fail=1; }
ensure_snuffleupagus_bundle_synced "$repo" "$share"  # idempotent
grep -q phar "$share/00-base.rules" && note "PASS: idempotent" \
  || { note "FAIL: idempotent run regressed"; fail=1; }
[[ ! -e "$share/10-trial.rules" && -f "$share/pending/10-trial.rules" ]] \
  && note "PASS: top-level prune leaves the pending copy in place" \
  || { note "FAIL: pending overlay missing or copied to top level"; fail=1; }
[[ "$(stat -c '%a' "$share/pending")" == 755 && "$(stat -c '%a' "$share/pending/10-trial.rules" 2>/dev/null)" == 644 ]] \
  && note "PASS: pending directory and rule permissions" \
  || { note "FAIL: unexpected pending permissions"; fail=1; }

mv "$repo/pending" "$sandbox/old-pending"
mv "$repo/00-base.rules" "$sandbox/00-base.rules"
cp -a "$share" "$sandbox/before-broken-checkout"
ensure_snuffleupagus_bundle_synced "$repo" "$share"
diff -qr "$share" "$sandbox/before-broken-checkout" \
  && note "PASS: missing base rule leaves the mirror alone" \
  || { note "FAIL: broken checkout changed the mirror"; fail=1; }

mv "$sandbox/00-base.rules" "$repo/00-base.rules"
ensure_snuffleupagus_bundle_synced "$repo" "$share"
if compgen -G "$share/pending/*.rules" >/dev/null; then
  note "FAIL: missing source pending directory left trial rules mirrored"; fail=1
else note "PASS: missing pending source prunes trial rules"; fi

[[ $fail -eq 0 ]] && { note "ALL GREEN"; exit 0; }
note "RED"; exit 1
