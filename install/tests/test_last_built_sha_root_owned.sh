#!/usr/bin/env bash
# The update marker is root-owned and lives beside the root-only build markers.
set -euo pipefail

cd "$(dirname "$0")/../.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail=0

fn() { awk -v name="$1" '$0 ~ "^"name"\\(\\) \\{$" {p=1} p {print} p && /^\}$/ {exit}' install.sh; }
src=$(fn seed_last_built_sha)
if [[ -z "$src" ]]; then
  echo "FAIL seed_last_built_sha() not found in install.sh"
  exit 1
fi

# Verify the production function provisions a root-owned build directory,
# removes the old path, and never chowns the marker to the service user.
if grep -Fq 'install -d -m 0700 -o root -g root /var/lib/jabali-build' <<<"$src"; then
  echo "ok   build marker directory is provisioned root-only"
else
  echo "FAIL build marker directory is not provisioned root-only"
  fail=1
fi
if grep -Fq 'rm -f /var/lib/jabali-panel/last-built-sha' <<<"$src"; then
  echo "ok   old service directory marker is removed by name"
else
  echo "FAIL old service directory marker is not removed"
  fail=1
fi
if grep -Eq 'chown .*last-built-sha|\$SERVICE_USER.*last-built-sha|last-built-sha.*\$SERVICE_USER' <<<"$src"; then
  echo "FAIL seed_last_built_sha still chowns or redirects the marker through SERVICE_USER"
  fail=1
else
  echo "ok   seed_last_built_sha does not chown the marker to the service user"
fi
# Redirect filesystem targets into a temporary test tree before evaluating
# the function so the test never writes under /var/lib.
src=${src//\/var\/lib\/jabali-build/$tmp\/jabali-build}
src=${src//\/var\/lib\/jabali-panel/$tmp\/jabali-panel}
eval "$src"

root_git() { printf '%s\n' '0123456789abcdef'; }
_ok() { :; }
_warn() { echo "FAIL unexpected warning: $*"; fail=1; }
REPO_DIR="$tmp/repo"
SERVICE_USER=root
mkdir -p "$REPO_DIR" "$tmp/bin" "$tmp/jabali-panel"
printf '%s\n' stale >"$tmp/jabali-panel/last-built-sha"
cat >"$tmp/bin/install" <<'SH'
#!/usr/bin/env bash
args=()
while (($#)); do
  case "$1" in
    -o|-g) shift 2 ;;
    *) args+=("$1"); shift ;;
  esac
done
exec /usr/bin/install "${args[@]}"
SH
cat >"$tmp/bin/chown" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$CHOWN_LOG"
SH
chmod +x "$tmp/bin/install" "$tmp/bin/chown"
export CHOWN_LOG="$tmp/chown.log" PATH="$tmp/bin:$PATH"
seed_last_built_sha

if [[ -f "$tmp/jabali-build/last-built-sha" ]] && [[ "$(cat "$tmp/jabali-build/last-built-sha")" == 0123456789abcdef ]]; then
  echo "ok   seed_last_built_sha writes the root build marker"
else
  echo "FAIL seed_last_built_sha did not write the root build marker"
  fail=1
fi
if [[ ! -e "$tmp/jabali-panel/last-built-sha" ]]; then
  echo "ok   seed_last_built_sha removes the old service directory marker"
else
  echo "FAIL seed_last_built_sha left the old service directory marker"
  fail=1
fi
if [[ "$(stat -c '%a' "$tmp/jabali-build/last-built-sha")" == 644 ]]; then
  echo "ok   seeded build marker is readable"
else
  echo "FAIL seeded build marker does not have mode 0644"
  fail=1
fi

exit "$fail"
