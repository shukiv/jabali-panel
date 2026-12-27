#!/usr/bin/env bash
# install/tests/test_fpm_sockdir.sh — fpm-sockdir (ExecStartPre of
# jabali-fpm@<pool>.socket, run as root) leaves /run/php/jabali-<pool> a real
# root:www-data 0750 directory, whatever was at the path, and never follows
# what it finds there.
#
# The script runs against a temp root (its /run/php rewritten). Stubs on PATH:
# `install` drops -o/-g (the test runs unprivileged) and logs them; `stat -c %u`
# reports 0 for a directory holding a .root-owned marker and 1001 for any
# other (an account's directory); `mv` fails when MV_FAIL is set.
#
# Asserts:
#   1. Nothing there: /run/php is made root:root 0755 and the pool directory
#      root:www-data 0750.
#   2. A symlink at the path: only the link goes (its target keeps its
#      contents) and a real directory takes its place. A file: the same.
#   3. A directory not owned by root: replaced by an empty one; a link inside
#      it is not followed; nothing is left in /run/php but the new directory.
#   4. A root-owned directory is kept as it is.
#   5. A leftover of an earlier start (/run/php/.jabali-<pool>.old.*) is
#      removed; another pool's directory is not touched.
#   6. The move aside fails: the script fails and never makes the old
#      directory the pool directory.
#   7. An invalid pool name: refused before anything is made.
#
# Run from repo root:
#     bash install/tests/test_fpm_sockdir.sh
#
# Exit 0 = pass.
set -uo pipefail

cd "$(dirname "$0")/../.."

work=$(mktemp -d "${TMPDIR:-/tmp}/fpm-sockdir-test.XXXXXX")
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/bin"
sed "s#/run/php#$work/run/php#g" install/systemd/fpm-sockdir >"$work/fpm-sockdir"
chmod +x "$work/fpm-sockdir"

cat >"$work/bin/install" <<STUB
#!/usr/bin/env bash
args=()
while ((\$#)); do
  case \$1 in
    -o | -g) printf '%s %s ' "\$1" "\$2" >>"$work/install.log"; shift 2 ;;
    *) args+=("\$1"); shift ;;
  esac
done
printf '%s\n' "\${args[*]}" >>"$work/install.log"
exec /usr/bin/install "\${args[@]}"
STUB
cat >"$work/bin/stat" <<'STUB'
#!/usr/bin/env bash
if [[ $1 == -c && $2 == %u ]]; then
  path=${!#}
  [[ -e "$path/.root-owned" ]] && echo 0 || echo 1001
  exit 0
fi
exec /usr/bin/stat "$@"
STUB
cat >"$work/bin/mv" <<'STUB'
#!/usr/bin/env bash
[[ -n "${MV_FAIL:-}" ]] && exit 1
exec /usr/bin/mv "$@"
STUB
chmod +x "$work/bin/install" "$work/bin/stat" "$work/bin/mv"

run="$work/run/php"
dir="$run/jabali-alice"
fail=0
failed() { echo "FAIL: $*"; fail=1; }
sockdir() { PATH="$work/bin:$PATH" "$work/fpm-sockdir" "$@" 2>/dev/null; }
reset() { rm -rf "$work/run" "$work/target"; mkdir -p "$work/target"; echo keep >"$work/target/keep"; : >"$work/install.log"; }
made_dir() {
  [[ -d "$dir" && ! -L "$dir" ]] || return 1
  [[ "$(/usr/bin/stat -c %a "$dir")" == 750 ]] || return 1
  grep -qxF -- "-o root -g www-data -d -m 0750 $dir" "$work/install.log"
}
leftovers() { compgen -G "$run/.jabali-alice.old.*" >/dev/null; }

# 1. Nothing there.
reset
sockdir alice || failed "1: failed on an empty /run"
grep -qxF -- "-o root -g root -d -m 0755 $run" "$work/install.log" || failed "1: /run/php not made root:root 0755: $(cat "$work/install.log")"
made_dir || failed "1: pool directory not made root:www-data 0750: $(cat "$work/install.log")"

# 2. A symlink, then a file.
reset
mkdir -p "$run"
ln -s "$work/target" "$dir"
sockdir alice || failed "2: failed on a symlink"
made_dir || failed "2: a symlink was not replaced by a real directory"
[[ "$(cat "$work/target/keep" 2>/dev/null)" == keep && ! -e "$work/target/.root-owned" ]] || failed "2: the symlink's target was changed"
reset
mkdir -p "$run"
echo stray >"$dir"
sockdir alice || failed "2: failed on a file"
made_dir || failed "2: a file was not replaced by a real directory"

# 3. An account's directory.
reset
mkdir -p "$dir"
echo planted >"$dir/fpm.pid"
ln -s "$work/target/keep" "$dir/fpm.sock"
sockdir alice || failed "3: failed on an account's directory"
made_dir || failed "3: an account's directory was not replaced"
[[ -z "$(ls -A "$dir" 2>/dev/null)" ]] || failed "3: the new directory is not empty: $(ls -A "$dir")"
[[ "$(cat "$work/target/keep" 2>/dev/null)" == keep ]] || failed "3: a link inside the account's directory was followed"
leftovers && failed "3: the old directory was left in /run/php: $(ls -A "$run")"

# 4. A root-owned directory.
reset
mkdir -p "$dir"
: >"$dir/.root-owned"
sockdir alice || failed "4: failed on a root-owned directory"
[[ -e "$dir/.root-owned" ]] || failed "4: a root-owned directory was not kept"
made_dir || failed "4: a root-owned directory was not given root:www-data 0750"

# 5. Leftovers of an earlier start.
reset
mkdir -p "$run/.jabali-alice.old.AbC123/x" "$run/jabali-alice-php8.2"
echo other >"$run/jabali-alice-php8.2/keep"
sockdir alice || failed "5: failed with a leftover"
leftovers && failed "5: a leftover of an earlier start was kept"
[[ "$(cat "$run/jabali-alice-php8.2/keep" 2>/dev/null)" == other ]] || failed "5: another pool's directory was touched"

# 6. The move aside fails.
reset
mkdir -p "$dir"
echo planted >"$dir/fpm.pid"
if MV_FAIL=1 sockdir alice; then
  failed "6: a failed move aside did not fail the script"
fi
grep -qF -- "-m 0750 $dir" "$work/install.log" && failed "6: the old directory was made the pool directory after a failed move"

# 7. Invalid pool names.
for bad in "" "Alice" "alice/x" "alice..x" "../x" "-alice"; do
  reset
  if sockdir "$bad"; then
    failed "7: pool name '$bad' accepted"
  fi
  [[ ! -e "$run" ]] || failed "7: something was made for pool name '$bad'"
done

if [[ $fail -eq 0 ]]; then
  echo "PASS: fpm-sockdir makes the pool's socket directory root:www-data 0750 and follows nothing"
fi
exit $fail
