# Monthly stable release

## Symptom

It's the start of the month and `stable` is due to move.

## Diagnosis

Check the current stable commit and whether this month's catalog and
dependency bumps have merged into main.

```
git fetch origin --force main '+refs/tags/stable:refs/tags/stable'
git log --oneline -1 stable
```

**Only choose and test the cut after both sets of bumps have merged.**
Never promote a commit picked or tested before they landed. Promoting on
the 2nd or 3rd is fine.

## Fix

1. **Check both runs on the 1st.** At 02:17 UTC,
   [monthly-deps.yml](../../.github/workflows/monthly-deps.yml) opens
   “Monthly dependency review — YYYY-MM”. At 02:47 UTC,
   [catalog-bump.yml](../../.github/workflows/catalog-bump.yml) opens one
   PR from `catalog-auto-bump` if the catalog changed.

   Scheduled runs can start hours late. Dispatch a workflow by hand only
   if it's clearly late and no run is queued or running. Never dispatch
   before 00:00 UTC on the 1st. The issue title takes its month from the
   UTC date.

2. **Merge the bumps through normal PRs.** Take the catalog PR's rows
   except for any app whose major version changes. Review and test each
   such app separately under the [catalog track rules](../../install/docker-apps/README.md#release-tracks-major-versions).
   Make any edits on a separate branch because the bot overwrites its own.
   Merge the safe dependency updates from the issue. Test updates to
   installed tools on a throwaway test server before merging.

3. **Pick the cut from main** after the merges. It needs a published
   `release-<short_sha>`. If it has none, dispatch
   [release.yml](../../.github/workflows/release.yml) and wait for it to finish.

   ```
   gh workflow run release.yml
   ```

   The workflow builds the tip of main and moves `development`. Record the
   published commit's full SHA. If the cut changes, repeat the tests.

4. **Test that commit.** Start a throwaway test server at current stable.
   On the Updates page, select Development and run `jabali update`.
   Repeat from each older stable still in use. Also do a
   [fresh install](../site/installation.md) with `JABALI_RELEASE_CHANNEL=development`.
   Each time, check that `jabali version` shows the chosen commit, sign in
   and try the changed features in the browser. Run the
   [host tests](host-tests.md) on that commit. Resolve failures before signing.

5. **Sign the release** on the machine holding the offline key
   ([ADR-0162](../adr/0162-release-signing.md)).

   ```
   tools/sign-release.sh release-<short_sha>
   ```

   Stable servers check the new release with the key built into the release
   they run now. Read `releaseSigningPublicKey` from
   [update_release_signature.go](../../panel-api/cmd/server/update_release_signature.go)
   at the current `stable` tag and at the cut. They must be identical. If
   they differ, stop: a key change needs its own plan, because stable servers
   would refuse the update.

   On a machine other than the one that signed, download
   `jabali-release-<short_sha>.tar.gz` and `jabali-release.tar.gz` again,
   each with its `.sha256` and `.minisig`. For each fresh download, compare
   `sha256sum` with the first field of its `.sha256`. Verify each `.minisig`
   with `minisign -V`, passing that key with `-P` and the tarball with `-m`.
   Check that each trusted comment names `release-<short_sha>` and, in
   `file:`, its own tarball. Stop if any check fails.

6. **Promote the tested commit** with the maintainer's go-ahead. Check the
   remote tag immediately.

   ```
   JABALI_REPO_DIR=$PWD go run ./panel-api/cmd/server release promote <full_sha>
   git ls-remote <repo> refs/tags/stable
   ```

7. **Add the changelog entry.** Start from the commit named in the previous
   entry in [CHANGELOG.md](../../CHANGELOG.md#adding-an-entry).

   ```
   tools/changelog-entry.sh <previous entry's commit> stable
   ```

   Paste the output above the newest entry. Add lines by hand explaining
   each migration that changes rows and anything servers do on their first
   update, such as restarting a service. Merge through a PR to main.

8. **Tag the version and name the release page.** Each monthly stable gets
   an annotated `vYYYY.MM` tag at the promoted commit. Servers keep finding
   the release by its `release-<sha>` tag, so only the page title and the
   first line of its notes change.

   ```
   git tag -a v2027.01 <full_sha> -m "Jabali v2027.01, January 2027 stable release"
   git push <repo> refs/tags/v2027.01
   gh release edit release-<short_sha> --title "v2027.01 — January 2027 stable release" --notes-file <notes>
   ```

   In the notes, replace the "Auto-built release for commit" line with a
   short intro: the version, the full commit and tag, how servers get it
   (`jabali update`), and the install line. Keep the changelog entry below
   it as it is. Don't change which release is marked Latest.

### Rollback

Moving the tag back won't downgrade servers. Revert the change on main
and ship the revert as a [hotfix](hotfix-release.md).

## Verification

The remote `stable` tag in step 6 must show the tested full SHA. After a
stable server's next automatic update, check its version and update log.

```
jabali version
journalctl -u jabali-autoupdate --since today
```

The version must match the cut and the log must show
`release: signature verified against the embedded release key`.
