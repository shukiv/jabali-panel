#!/bin/bash
# bin/svn-deploy.sh with stub svn and bw: the dry run and --publish never end
# silently, the Bitwarden password goes to svn on stdin and never in argv, and
# a failed lookup falls back to svn's own prompt. No network, no real secrets.
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
# svn: checkout makes the working copy's folders; commit logs argv and stdin.
cat > "$tmp/bin/svn" <<'EOF'
#!/bin/bash
case "$1" in
checkout) mkdir -p "${@: -1}"/{trunk,tags,assets} ;;
commit) printf '%s\n' "$*" > "$STUB_LOG.argv"; [[ " $* " == *" --password-from-stdin "* ]] && cat > "$STUB_LOG.stdin" ;;
esac
exit 0
EOF
# bw: answers "get password" unless BW_STUB_FAIL is set; logs its argv.
cat > "$tmp/bin/bw" <<'EOF'
#!/bin/bash
printf '%s\n' "$*" > "$STUB_LOG.bw"
[[ -n "${BW_STUB_FAIL:-}" ]] && { echo "Vault is locked." >&2; exit 1; }
printf 'test-only-not-a-secret'
EOF
chmod +x "$tmp/bin/svn" "$tmp/bin/bw"

fail=0
n=0
run() { # name, expected exit, then env options/assignments for the run
	local name=$1 want=$2
	shift 2
	n=$((n + 1))
	log="$tmp/run$n"
	out="$(env "$@" PATH="$tmp/bin:$PATH" STUB_LOG="$log" bash "$here/bin/svn-deploy.sh" "${ARGS[@]}" 2>&1)"
	code=$?
	if [[ "$code" != "$want" ]]; then
		echo "FAIL $name: exit $code, want $want"
		printf '%s\n' "$out" | sed 's/^/     /'
		fail=1
	fi
}
expect() { # name, grep -E pattern the output must match
	grep -qE -- "$2" <<<"$out" || { echo "FAIL $1: output lacks /$2/"; printf '%s\n' "$out" | sed 's/^/     /'; fail=1; }
}

ARGS=()
run "dry run" 0 -u WPORG_BW_ITEM
expect "dry run" '^==> version consistent'
expect "dry run" '^DRY-RUN complete'
[[ -e "$log.bw" || -e "$log.argv" ]] && { echo "FAIL dry run: called bw or committed"; fail=1; }

ARGS=(--publish -u test-user)
run "publish, Bitwarden" 0 WPORG_BW_ITEM=test-item
expect "publish, Bitwarden" 'password from Bitwarden'
grep -q -- '--nointeraction get password test-item' "$log.bw" 2>/dev/null || { echo "FAIL publish, Bitwarden: bw not asked non-interactively"; fail=1; }
grep -q -- '--password-from-stdin --non-interactive --no-auth-cache' "$log.argv" || { echo "FAIL publish, Bitwarden: commit argv $(cat "$log.argv")"; fail=1; }
grep -q 'test-only-not-a-secret' "$log.argv" && { echo "FAIL publish, Bitwarden: the password is in argv"; fail=1; }
[[ "$(cat "$log.stdin" 2>/dev/null)" == test-only-not-a-secret ]] || { echo "FAIL publish, Bitwarden: svn did not get the password on stdin"; fail=1; }

run "publish, lookup fails" 0 WPORG_BW_ITEM=test-item BW_STUB_FAIL=1
expect "publish, lookup fails" 'Bitwarden lookup failed.*svn will prompt'
expect "publish, lookup fails" 'you will be prompted'
grep -q -- '--password' "$log.argv" && { echo "FAIL publish, lookup fails: commit still passed a password option"; fail=1; }

ARGS=(--publish)
run "publish without a username" 1 -u WPORG_BW_ITEM
expect "publish without a username" 'needs a WordPress.org username'

[[ "$fail" == 0 ]] && echo "ok   svn-deploy.sh: $n runs"
exit "$fail"
