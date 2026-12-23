# Host tests: the agent tests that only run on a test server

Some tests in `panel-agent/internal/commands` create real accounts, write
systemd units or need root. They call `requireHostMutationAllowed(t)` and skip
unless `JABALI_ALLOW_HOST_MUTATION=1` is set, so CI (GitHub-hosted runners)
never runs them. Run them on a throwaway test server before every move of
`stable`: the monthly promotion and every hotfix
([hotfix-release.md](hotfix-release.md), step 4).

## Symptom

- A release is about to be promoted, and the host tests have not run on the
  commit being promoted.
- A change touches account create, delete or rename, per-user slices, cron or
  worker units, restores, or anything else these tests cover.

## Diagnosis

List the tests CI skips at the commit (no root, no host mutation):

```
go test -json -count=1 ./panel-agent/internal/commands/ \
  | grep '"Action":"skip"' \
  | grep -o '"Test":"[^"/]*"' | cut -d'"' -f4 | sort -u > ci-skip-names.txt
wc -l ci-skip-names.txt
```

Run this as a regular user (uid 1000 or more, home under `/home`), as GitHub's
runner is. As root, 16 FTP tests that CI does run skip as well and join the
list (see the table below).

Count skips with `-json` or `-v`. Plain `go test` prints no skip lines, so a
count taken from its output is always 0.

Run only these tests on the test server. Do not run the whole binary there as
root: many CI tests use the current user as the "tenant" and read live server
state, so as root they fail for reasons that have nothing to do with the code.

## Fix

1. **Reset the test server** to its clean snapshot, so the counts start from a
   known state.

2. **Build the test binary and a source copy** at the commit:

   ```
   go test -c -o commands.test ./panel-agent/internal/commands/
   git archive --format=tar.gz -o src.tgz <commit>
   ```

   The tests read `testdata/` by relative path, so the binary runs from the
   package folder of that source copy.

3. **Copy `commands.test`, `src.tgz` and `ci-skip-names.txt`** to the server,
   then run as root. The log's first line names the commit and the binary,
   so a log can be traced on its own. Create a throwaway tenant first, so the two tests that
   need an existing hosting account run too. Keep the default umask (022):
   several tests check the modes of the folders they create.

   ```
   mkdir -p /root/ht/src && tar -xzf /root/ht/src.tgz -C /root/ht/src
   T=ht$(head -c3 /dev/urandom | od -An -tx1 | tr -d ' \n')
   ( umask 077; head -c 24 /dev/urandom | base64 | tr -d '/+=\n' > /root/ht/tpw )
   jabali user create --username "$T" --password-stdin < /root/ht/tpw
   cd /root/ht/src/panel-agent/internal/commands
   RUN=$(paste -sd'|' /root/ht/ci-skip-names.txt)
   echo "commit <commit> binary $(sha256sum /root/ht/commands.test | cut -c1-16)" > /root/ht/host-tests.log
   JABALI_ALLOW_HOST_MUTATION=1 JABALI_TEST_TENANT="$T" JABALI_FMTEST_USER="$T" \
     /root/ht/commands.test -test.v -test.count=1 \
     -test.timeout 50m -test.run "^(${RUN})$" >> /root/ht/host-tests.log 2>&1
   echo "rc=$?"
   grep -c -- '^--- PASS' /root/ht/host-tests.log
   grep -c -- '^--- SKIP' /root/ht/host-tests.log
   grep -- '^--- FAIL' /root/ht/host-tests.log
   ```

4. **Read every FAIL.** A test that fails because the server lacks something
   (a service, a mount) is named in the table below, not counted as passing.
   Any other FAIL blocks the promotion until it is fixed.

5. **Put the counts in the release notes**: commit, PASS / SKIP / FAIL, and
   which server ran them.

6. **Reset the test server** again. The tests create and delete accounts.

### What still skips, and where it runs

Run as root on the nspawn test server (no quotas, AppArmor, auditd or
Docker), these skip with the variable set. The two tenant tests run once
step 3's tenant is set; the rest still skip. The reasons are the tests'
own skip messages:

| Tests | Why they skip there | Where they run |
|---|---|---|
| 16 FTP tests: `TestFtpAccountCreate_*`, `TestFtpAccountDelete_*`, `TestFtpAccountList_*`, `TestFtpAccountSetPassword_*`, `TestFtpReownOrphans_*`, `TestReownDeletedAccountFiles_*` | they need a regular user (uid 1000 or more, home under `/home`) and refuse root | GitHub CI, whose runner is a regular user; they have no host guard. Generate the list as a regular user and they are not in it |
| `TestFtpAccountLifecycle_Host` | as root it needs `JABALI_TEST_TENANT=<an existing tenant>` | the test server, with the tenant from step 3 |
| `TestFilesWriteHandler_NewFileGroupWwwData` | it needs `JABALI_FMTEST_USER=<an existing hosting user>`, root and the `www-data` group | the test server, with the tenant from step 3 |
| `TestPgReown_RealPostgres`, `..._DatabaseWithEventTriggersIsLeftAlone`, `..._TenantFunctionsNeverRunAsSuperuser` | `JABALI_TEST_PG_BIN` must name a folder of PostgreSQL binaries | any machine with PostgreSQL installed |
| `TestHomeOwnership_PutsBackWhatItSaved`, `TestHomeOwnership_NeverPutsBackAnotherOwner`, `TestAccountRestore_HomeKeepsItsOwnerAndMode` | the user running them has no supplementary group (root there has none) | as a user that belongs to a second group |
| `TestDomain{Create,Delete,Enable,Disable}Handler_RequiresRootNginx`, `TestNginx{Test,Reload}Handler_Success` | an unconditional `t.Skip("requires root + nginx")` | nowhere: placeholders |
| `TestUserCreateHandler_Integration` | an unconditional skip after the guard | nowhere: placeholder (`TestUserDeleteHandler_Integration` creates a real account) |
| `TestGeneratedUnitLibexecHelpersAreShipped` | the generated unit names no libexec helper today | runs once one is added |
| `TestScanDropHelperHoldLock` | it is a helper process, started by `TestScanDropIngest_LockedFileWaits` | inside that test |

## Verification

The first run on the nspawn test server (December 2026), with a list of 117
tests generated as root (so the 16 FTP tests were in it): 84 PASS, 0 FAIL,
33 SKIP, all 33 named in the table above. `TestUserDeleteHandler_Integration`
is among the passes: it creates a throwaway account with files and units,
deletes it through the agent, and checks that an account created later with
the same name finds none of them.

A later run with step 3's tenant set and a list of 113 (the four slice tests
no longer need the guard): 82 PASS, 0 FAIL, 31 SKIP. A first try of it with
`umask 077` left on failed two mode checks ("mode 700, want 755"); that is
the umask, not the code.
