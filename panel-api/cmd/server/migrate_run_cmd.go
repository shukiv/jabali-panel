// `jabali migrate run` cobra subcommand. Walks one migration_jobs
// row through the four-stage pipeline (analyze → fix_perms →
// validate → restore) using the source-kind-appropriate writers.
//
// Operator-driven workflow (until the admin REST + UI Step 8 lands):
//  1. Pre-create the destination jabali user via /admin/users
//  2. Insert a migration_jobs row + extract a cpmove tarball
//     under /var/lib/jabali-migrations/<job-id>/extracted/
//  3. Run: jabali migrate run --job-id <ulid> --target-user <username>
//
// Resume after a partial failure: same command — runner skips
// already-done stages, picks up at the first failed/pending one.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
	internalbackup "git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/fsperm"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/cpanel"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/directadmin"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/hestiacp"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/plesk"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

// appConfigRoots is where ImportAppConfigs and the index.html quarantine
// look for an application: every docroot, plus the application roots an
// adapter found inside one (a second WordPress at public_html/<dir>/). The
// setgid repair takes the docroots alone: it already walks each recursively.
func appConfigRoots(docroots []string, parsed *cpanel.ParsedTarball) []string {
	roots := append(make([]string, 0, len(docroots)+len(parsed.ExtraAppRoots)), docroots...)
	return append(roots, parsed.ExtraAppRoots...)
}

// daNativeParseKind routes the parse step for a DirectAdmin user backup
// restored offline (`jabali migrate restore --directadmin`). It is not a
// migration_jobs.source_kind: the job's kind stays "directadmin".
const daNativeParseKind = "directadmin-native"

// defaultOwnerEmail sets the owner's default mailbox, <source user>@<primary
// domain>, when the parser left it empty. The agent's ImportMailboxes uses it
// to import the mail/{cur,new,tmp,.Drafts,...} root tree a cPanel owner reads
// as their default mailbox.
//
// A DirectAdmin backup restored offline is left as parsed: its parser already
// decided, and an empty address there means the owner's mailbox is not
// carried because the domain had no mail on the source. Filling it in would
// create that mailbox, and turn mail on for the domain, anyway.
func defaultOwnerEmail(parsed *cpanel.ParsedTarball, parseKind, sourceUser, primaryDomain string) {
	if parsed == nil || parsed.OwnerEmail != "" || primaryDomain == "" || parseKind == daNativeParseKind {
		return
	}
	parsed.OwnerEmail = sourceUser + "@" + primaryDomain
}

// accountMetaUser is the name the extracted cpmove files the account meta
// (contact email, primary domain) under. A Plesk job carries the
// subscription's domain, but the Plesk pull names its cpmove after the slug
// (cpmove-<slug>/cp/<slug>), so looking under the domain found nothing and
// the new user got a <user>@<source host> placeholder email.
func accountMetaUser(sourceKind, sourceUser string) string {
	if sourceKind == models.MigrationSourcePlesk {
		return plesk.Slug(sourceUser)
	}
	return sourceUser
}

// userByIDFinder is the one lookup importTargetUsername makes.
type userByIDFinder interface {
	FindByID(ctx context.Context, id string) (*models.User, error)
}

// importTargetUsername is the account name an import takes when the caller gave
// no --target-user. A job the admin mapped to a panel account (TargetUserID set)
// targets that account (mapped = true). A mapped account that no longer exists
// is an error, never a fall back to the source name: that would silently create
// a new account. An unmapped job gets the source-derived name.
func importTargetUsername(ctx context.Context, users userByIDFinder, conts migrate.ContainmentGetter, job *models.MigrationJob) (name string, mapped bool, err error) {
	if job.TargetUserID != nil && *job.TargetUserID != "" {
		u, ferr := users.FindByID(ctx, *job.TargetUserID)
		if ferr != nil && !errors.Is(ferr, repository.ErrNotFound) {
			return "", true, fmt.Errorf("migration job %s: lookup of mapped account %q failed: %w", job.ID, *job.TargetUserID, ferr)
		}
		if ferr != nil || u == nil || u.Username == nil || *u.Username == "" {
			return "", true, fmt.Errorf("migration job %s is mapped to panel account %q, which no longer exists; map it again or clear the mapping", job.ID, *job.TargetUserID)
		}
		if ierr := migrate.CheckImportTarget(ctx, conts, u); ierr != nil {
			return "", true, fmt.Errorf("migration job %s is mapped to account %q: %w", job.ID, *u.Username, ierr)
		}
		return *u.Username, true, nil
	}
	return accountMetaUser(job.SourceKind, job.SourceUser), false, nil
}

// autoKickTarget decides whether a finished pull starts the import on its own,
// and under which account name. A job mapped to an existing account it did not
// create waits for the admin to confirm the adoption on the job page.
func autoKickTarget(ctx context.Context, users userByIDFinder, conts migrate.ContainmentGetter, job *models.MigrationJob) (name string, kick bool, err error) {
	name, mapped, err := importTargetUsername(ctx, users, conts, job)
	if err != nil {
		return "", false, err
	}
	if mapped && !migrate.TargetCreatedByJob(job, *job.TargetUserID) {
		return name, false, nil
	}
	return name, true, nil
}

// targetUserBinder is the one write adoptOrRefuseExistingTarget makes.
type targetUserBinder interface {
	UpdateTargetUser(ctx context.Context, id, targetUserID string) error
}

// auditAdoptExistingUser writes the CLI audit entry for an adoption, naming
// the job and the account.
func auditAdoptExistingUser(ctx context.Context, job *models.MigrationJob, user *models.User, account string) {
	cliAuditOKMeta(ctx, "migration.adopt_existing_user", "migration_job", job.ID, &user.ID, map[string]any{
		"job_id": job.ID, "account": account, "user_id": user.ID,
	})
}

// adoptOrRefuseExistingTarget decides an import into an account that already
// exists. It is allowed when this job created the account (a re-run or resume),
// or when the admin passed --adopt-existing-user; otherwise it returns the
// target_user_exists refusal before anything has changed. An adoption is
// audited and binds the job row to that account, so validate accepts exactly it.
func adoptOrRefuseExistingTarget(
	ctx context.Context,
	jobs targetUserBinder,
	conts migrate.ContainmentGetter,
	job *models.MigrationJob,
	user *models.User,
	account string,
	adopt bool,
	audit func(context.Context, *models.MigrationJob, *models.User, string),
) error {
	if err := migrate.CheckImportTarget(ctx, conts, user); err != nil {
		return fmt.Errorf("destination account %q: %w", account, err)
	}
	if migrate.TargetCreatedByJob(job, user.ID) {
		return nil
	}
	if !adopt {
		return fmt.Errorf("%s: destination account %q already exists and this migration job did not create it; "+
			"pick another --target-user, or pass --adopt-existing-user to confirm importing into that account",
			migrate.ConflictTargetUserExists, account)
	}
	audit(ctx, job, user, account)
	if err := jobs.UpdateTargetUser(ctx, job.ID, user.ID); err != nil {
		return fmt.Errorf("bind migration job to adopted user %q: %w", account, err)
	}
	job.TargetUserID, job.TargetUserCreated = &user.ID, false
	return nil
}

func newMigrateImportCmd() *cobra.Command {
	var jobID, targetUser, targetEmail, targetPassword, targetPackageID string
	var keepStaging bool
	var allowDegraded bool
	var preserveSourceState bool
	var adoptExisting bool
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Run (or resume) a migration job through the four-stage pipeline",
		Long: `Walks the named migration_jobs row through analyze → fix_perms →
validate → restore. Without --target-user the destination defaults to the
source user. A destination account that already exists is refused unless this
job created it (a re-run or resume) or --adopt-existing-user confirms it.

The cpmove tarball must already be extracted at:
  /var/lib/jabali-migrations/<job-id>/extracted/cp/<source-user>/

Resume: re-run the same command after fixing the cause of any
failed stage. Already-done stages are skipped.`,
		PreRunE: requireDBAndAgent,
		RunE: func(cmd *cobra.Command, args []string) error {
			if jobID == "" {
				return errors.New("--job-id is required")
			}
			// #496: accept the target password from the environment so it never
			// has to ride argv (/proc/<pid>/cmdline). The agent's systemd-run
			// passes it via an EnvironmentFile and the offline restore via the
			// child env, both as JABALI_TARGET_PASSWORD.
			if targetPassword == "" {
				targetPassword = os.Getenv("JABALI_TARGET_PASSWORD")
			}
			// Consume + delete the secret env-file the agent wrote (#496).
			if f := os.Getenv("JABALI_TARGET_PASSWORD_FILE"); f != "" {
				_ = os.Remove(f)
			}
			ctx := cmd.Context()

			jobsRepo := repository.NewMigrationJobRepository(sharedDB)
			usersRepo := repository.NewUserRepository(sharedDB)
			dbsRepo := repository.NewDatabaseRepository(sharedDB)
			dbUsersRepo := repository.NewDatabaseUserRepository(sharedDB)
			dbGrantsRepo := repository.NewDatabaseUserGrantRepository(sharedDB)
			cronsRepo := repository.NewCronJobRepository(sharedDB)
			sshRepo := repository.NewSSHKeyRepository(sharedDB)
			domainsRepo := repository.NewDomainRepository(sharedDB)
			dnsZonesRepo := repository.NewDNSZoneRepository(sharedDB)
			dnsRecordsRepo := repository.NewDNSRecordRepository(sharedDB)
			mbRepo := repository.NewMailboxRepository(sharedDB)
			fwdRepo := repository.NewEmailForwarderRepository(sharedDB)
			arRepo := repository.NewEmailAutoresponderRepository(sharedDB)
			filtersRepo := repository.NewEmailFilterRepository(sharedDB)
			phpPoolsRepo := repository.NewPHPPoolRepository(sharedDB)
			sslCertsRepo := repository.NewSSLCertificateRepository(sharedDB)
			kc := kratosclient.NewClient(sharedCfg.Auth.Kratos.PublicURL, sharedCfg.Auth.Kratos.AdminURL)

			job, err := jobsRepo.FindByID(ctx, jobID)
			if err != nil {
				return fmt.Errorf("load job: %w", err)
			}
			failJob := func(err error) error {
				msg := err.Error()
				if uErr := jobsRepo.UpdateState(ctx, job.ID, models.MigrationStateFailed, &msg); uErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: mark job failed: %v\n", uErr)
				}
				return err
			}

			// GH #954 jabali: Path-Y import. The source account was backed up to a
			// restic repo pulled into staging; restore it via the DR account-restore
			// path, which CREATES the destination user (with the source's ULID) and
			// reconstructs its domains/DBs/etc. This BYPASSES the cpanel tarball
			// pipeline below, so it MUST branch out here — before the user-resolution
			// block auto-creates the target user. Pre-creating it makes the DR restore
			// hit a create-conflict and land the data ORPHANED (no panel rows / no
			// vhost) — the drill's #1 failure. Do NOT move this after L~214.
			if job.SourceKind == models.MigrationSourceJabali {
				if err := runJabaliImport(ctx, cmd, job, jobsRepo, usersRepo, domainsRepo,
					repository.NewDatabaseRepository(sharedDB), repository.NewDockerAppRepository(sharedDB), targetUser, targetPackageID, keepStaging); err != nil {
					return failJob(err)
				}
				return nil
			}

			// DA preflight pivot: SSH principals (root/admin) aren't
			// hosting accounts on DA. Resolve the real account up
			// front so target-user creation + cpmove paths use the
			// correct ID. Single-tenant → auto-pick; multi-tenant →
			// fail with the visible list. Skipped silently when the
			// preflight SSH dial fails (analyze stage will surface).
			if job.SourceKind == models.MigrationSourceDirectAdmin &&
				(job.SourceUser == "root" || job.SourceUser == "admin") {
				if pivoted, perr := preflightDAPivot(ctx, job); perr == nil && pivoted != "" && pivoted != job.SourceUser {
					if uErr := jobsRepo.UpdateSourceUser(ctx, job.ID, pivoted); uErr == nil {
						fmt.Printf("  → DA source-user pivoted from %q to %q (real hosting account)\n",
							job.SourceUser, pivoted)
						job.SourceUser = pivoted
						// If a target user was previously stamped with the SSH-
						// principal username (root/admin), clear the FK so the
						// downstream auto-create path provisions a fresh user
						// matching the pivoted account. The orphaned panel
						// user row stays — operator removes manually via
						// /admin/users to avoid silent collateral deletion.
						if job.TargetUserID != nil {
							if u, lookupErr := usersRepo.FindByID(ctx, *job.TargetUserID); lookupErr == nil &&
								u != nil && u.Username != nil &&
								(*u.Username == "root" || *u.Username == "admin") {
								if uErr := jobsRepo.ClearTargetUser(ctx, job.ID); uErr == nil {
									fmt.Printf("  → cleared stale target_user_id (was %q); auto-create will re-key to %q\n",
										*u.Username, pivoted)
									job.TargetUserID = nil
								}
							}
						}
					}
				}
			}

			// Default-from-source resolution. Operator can still pass
			// --target-user / --target-email / --target-password to
			// override; absent values fall through to:
			//   user → job.SourceUser (always present)
			//   email → cpmove contactemail file or CONTACTEMAIL kv
			//   password → only when the user must be created: 16-char
			//              random, shown once on an interactive terminal
			//              and never in a non-interactive run's output
			//              (findOrPrepareTargetUser)
			// Source's crypt(3) shadow hash isn't reusable (Kratos
			// expects Argon2/bcrypt) but is surfaced so the operator
			// can verify the hash style before sending a reset link.
			extractDir := filepath.Join("/var/lib/jabali-migrations", jobID, "extracted")
			meta, _ := cpanel.PeekAccountMeta(extractDir, accountMetaUser(job.SourceKind, job.SourceUser))
			if job.SourceKind == models.MigrationSourceDirectAdmin && meta == nil {
				// A DirectAdmin user backup restored offline: its contact email,
				// primary domain and shadow hash are in backup/user.conf and
				// backup/.shadow, read off the staged archive before extraction.
				if p := directadmin.NativeStagedPath(filepath.Join("/var/lib/jabali-migrations", jobID), job.SourceUser); p != "" {
					if nm, nerr := directadmin.PeekNativeMeta(p); nerr == nil {
						meta = &cpanel.AccountMeta{Email: nm.Email, PasswordHash: nm.ShadowHash, PrimaryDomain: nm.PrimaryDomain}
					} else {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: read DirectAdmin backup/user.conf: %v\n", nerr)
					}
				}
			}
			if targetUser == "" {
				def, _, derr := importTargetUsername(ctx, usersRepo, repository.NewAccountContainmentRepository(sharedDB), job)
				if derr != nil {
					return failJob(derr)
				}
				targetUser = def
				fmt.Printf("  → target-user defaulted: %s\n", targetUser)
			}
			// GH #429: never create / target a reserved system user (root,
			// admin, ...). This happens when a migration runs as the SSH
			// principal `root` and the source never resolves it to a real
			// hosting account, so SourceUser (and thus targetUser) stays
			// "root" — the old behaviour auto-created a bogus `root` jabali
			// user and imported nothing. Fail loudly instead.
			if accountguard.IsReservedNewAccountName(targetUser) {
				return failJob(fmt.Errorf("refusing to migrate into reserved system user %q (GH #429): the source account did not resolve to a real hosting account (a run as SSH `root` with no subscription/account selected). Re-run selecting a real source account, or pass an explicit --target-username", targetUser))
			}
			if targetEmail == "" && meta != nil && meta.Email != "" {
				targetEmail = meta.Email
				fmt.Printf("  → target-email detected from cpmove: %s\n", targetEmail)
			}
			if targetEmail == "" && job.SourceKind == models.MigrationSourceHestia {
				// GH #516: HestiaCP stores the account's contact email as
				// CONTACT='addr' in hestia/user.conf. The offline path hasn't
				// extracted yet, so read it from the staged tarball (mirrors the
				// contact-NAME peek below) — carry the real email instead of a
				// synthetic <user>@<host>.
				staging := filepath.Join("/var/lib/jabali-migrations", jobID)
				if e := hestiacp.PeekUserEmailFromStaging(staging, job.SourceUser); e != "" {
					targetEmail = e
					fmt.Printf("  → target-email from Hestia user.conf CONTACT: %s\n", targetEmail)
				} else if e := hestiacp.PeekUserEmail(extractDir); e != "" {
					targetEmail = e
					fmt.Printf("  → target-email from Hestia user.conf CONTACT: %s\n", targetEmail)
				}
			}
			if targetEmail == "" {
				// No contactemail file in the tarball (older pkgacct
				// versions or pre-extracted blob) — synthesize
				// <user>@<source-host> so auto-create can proceed.
				// Operator can fix the address post-migration via
				// /admin/users; the synthetic value is a placeholder,
				// not a delivery target.
				hostPart := job.SourceHost
				if hostPart == "" {
					hostPart = "migrated.local"
				}
				targetEmail = targetUser + "@" + hostPart
				fmt.Printf("  → target-email synthesized (no contactemail in tarball): %s\n", targetEmail)
			}
			// The lookup comes first: an existing user keeps its password, so
			// none is generated or printed for it. A password is resolved only
			// when the user has to be created.
			user, createPassword, err := findOrPrepareTargetUser(ctx, usersRepo, cmd.OutOrStdout(),
				term.IsTerminal(int(os.Stdout.Fd())), targetUser, targetPassword,
				meta != nil && meta.PasswordHash != "")
			if err != nil {
				return failJob(err)
			}
			if user != nil {
				// Before any change: refuse an account this job did not create
				// unless the admin confirmed it; an adoption is audited.
				if err := adoptOrRefuseExistingTarget(ctx, jobsRepo, repository.NewAccountContainmentRepository(sharedDB), job, user, targetUser, adoptExisting, auditAdoptExistingUser); err != nil {
					return failJob(err)
				}
			}
			if user == nil {
				targetPassword = createPassword
				// Auto-create when operator supplied --target-email
				// + --target-password. Otherwise fail with helpful
				// message pointing at the auto-create flags.
				if targetEmail == "" || targetPassword == "" {
					return failJob(fmt.Errorf("destination user %q does not exist. "+
						"Pre-create via /admin/users OR pass --target-email + --target-password to auto-create",
						targetUser))
				}
				cu := userops.CreateInput{
					Email:    targetEmail,
					Password: targetPassword,
					Username: &targetUser,
					IsAdmin:  false,
				}
				pkgID, fromDefault, pErr := migrationPackageID(ctx, targetPackageID, repository.NewServerSettingsRepository(sharedDB))
				if pErr != nil {
					return failJob(pErr)
				}
				if pkgID != "" {
					cu.PackageID = &pkgID
					if fromDefault {
						fmt.Printf("  → no target package given; using the default package %s (Server Settings → General)\n", pkgID)
					}
				}
				// GH #327 (johnnyq): carry the HestiaCP Contact Name onto the
				// created user's name. Read it from the STAGED tarball, not the
				// extractDir — the offline restore path hasn't extracted yet at
				// this point (extraction happens later in the parse step).
				if job.SourceKind == models.MigrationSourceHestia {
					stagingDir := filepath.Join("/var/lib/jabali-migrations", jobID)
					if fn, ln := hestiacp.PeekUserNameFromStaging(stagingDir, job.SourceUser); fn != "" || ln != "" {
						cu.NameFirst, cu.NameLast = fn, ln
						fmt.Printf("  → carried Hestia contact name: %s %s\n", fn, ln)
					}
				}
				// KratosClient nil → userops skips the kratos atomic
				// step (the panel row is still created cleanly).
				// Operator path: send a kratos password-reset link
				// post-migration; the identity gets lazy-created at
				// first login. v2 lifts the boot-time kratosclient
				// to a package var so the CLI can reuse it; for v1
				// nil-skip is the safer default than rebuilding a
				// kratosclient from config in cobra context.
				res, cErr := userops.Create(ctx, userops.Deps{
					Users:        usersRepo,
					Packages:     repository.NewPackageRepository(sharedDB),
					Agent:        sharedAgent,
					KratosClient: kc, // pass for atomic Kratos id provision
					BcryptCost:   bcrypt.DefaultCost,
				}, cu)
				if cErr != nil {
					return failJob(fmt.Errorf("auto-create destination user %q: %w", targetUser, cErr))
				}
				user = res.User
				fmt.Fprintf(cmd.OutOrStdout(), "Auto-created destination user %s (id=%s)\n",
					*user.Username, user.ID)
				if res.ProvisionWarning != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", res.ProvisionWarning)
				}
				// Restore the source's Linux shadow hash directly onto
				// /etc/shadow so the operator's source SSH/SFTP password
				// works on the destination box unchanged. Kratos panel
				// login keeps the random plaintext we just used because
				// crypt(3) and Argon2 are incompatible.
				// JAB-47: only carry the source's Linux shadow hash onto
				// /etc/shadow when the operator opts in. Default: the migrated
				// account uses the panel-set password (reset via panel) + SSH
				// keys, so a compromised/weak SOURCE SSH password is not silently
				// valid on the new host.
				preserveCreds := preserveSourceState || migrationPlanPreserve(job).Credentials
				if meta != nil && meta.PasswordHash != "" && userops.CheckPasswordChars(meta.PasswordHash) == nil && sharedAgent != nil && preserveCreds && user.LinuxUID != nil {
					hashCtx, hashCancel := context.WithTimeout(ctx, 10*time.Second)
					if _, perr := sharedAgent.Call(hashCtx, "user.password", map[string]any{
						"username":      *user.Username,
						"password_hash": meta.PasswordHash,
						"expected_uid":  *user.LinuxUID,
					}); perr != nil {
						fmt.Fprintf(cmd.ErrOrStderr(),
							"warning: source shadow-hash restore failed: %v\n", perr)
					} else {
						fmt.Printf("  → source Linux shadow hash restored on /etc/shadow (SSH/SFTP password unchanged from source)\n")
					}
					hashCancel()
				} else if meta != nil && meta.PasswordHash != "" && userops.CheckPasswordChars(meta.PasswordHash) == nil && sharedAgent != nil && preserveCreds {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: source shadow-hash restore skipped; OS account UID is not recorded as created by the panel\n")
				}
				// Record, in one write, that THIS job created the user. It is
				// the only proof that lets a resume reuse the account without
				// --adopt-existing-user, so a failure here must stop the run.
				if uErr := jobsRepo.MarkTargetUserCreated(ctx, job.ID, user.ID); uErr != nil {
					return failJob(fmt.Errorf("record that this job created destination user %q: %w "+
						"(the user exists; a re-run needs --adopt-existing-user)", targetUser, uErr))
				}
				job.TargetUserID, job.TargetUserCreated = &user.ID, true
			}
			if user.Username == nil {
				return failJob(fmt.Errorf("destination user %s has no Linux username", user.ID))
			}

			// cPanel + WHM-pkgacct share restore code-path: both
			// produce cpmove-<user>.tar.gz with identical layout.
			// WHM-pkgacct just skips the live-source SSH probe
			// (operator pre-uploaded the tarball). Future
			// directadmin / hestiacp land here as
			// they get per-area builders + tarball-pull wired.
			switch job.SourceKind {
			case models.MigrationSourceCpanel,
				models.MigrationSourceWHMpkgacct,
				models.MigrationSourceDirectAdmin,
				models.MigrationSourceHestia,
				models.MigrationSourceCloudPanel,
				models.MigrationSourceCyberPanel,
				models.MigrationSourcePlesk,
				models.MigrationSourceVirtualmin:
				// supported — fall through
			default:
				return failJob(fmt.Errorf("source kind %q not yet supported by jabali migrate import; "+
					"supported: %s, %s, %s, %s",
					job.SourceKind,
					models.MigrationSourceCpanel,
					models.MigrationSourceWHMpkgacct,
					models.MigrationSourceDirectAdmin,
					models.MigrationSourceHestia))
			}

			// extractDir is already resolved earlier (above the user
			// resolution block) — re-use the same value here.
			var parsed *cpanel.ParsedTarball
			// A DirectAdmin user backup restored offline (`jabali migrate
			// restore --directadmin`) is DA's own archive, not the cpmove the
			// SSH pull synthesizes: it has its own parser.
			parseKind := job.SourceKind
			daNativePath := ""
			var parseNotes []string
			if job.SourceKind == models.MigrationSourceDirectAdmin {
				daNativePath = directadmin.NativeStagedPath(filepath.Join("/var/lib/jabali-migrations", job.ID), job.SourceUser)
				if daNativePath != "" {
					parseKind = daNativeParseKind
				}
			}
			switch parseKind {
			case daNativeParseKind:
				nb, nerr := directadmin.ParseNativeBackup(daNativePath, extractDir)
				if nerr != nil {
					return failJob(fmt.Errorf("directadmin backup %s: %w", filepath.Base(daNativePath), nerr))
				}
				if nb.SourceUser != job.SourceUser {
					return failJob(fmt.Errorf("security: the backup's account %q (backup/user.conf) does not match the job's source account %q", nb.SourceUser, job.SourceUser))
				}
				fmt.Fprintf(cmd.ErrOrStderr(),
					"directadmin import: %d domain(s), %d subdomain(s), %d DNS zone(s), %d database dump(s), owner mailbox=%v\n",
					len(nb.Domains), len(nb.Subdomains), len(nb.ZoneFiles), len(nb.MySQLDumps), nb.OwnerMaildir)
				parsed = nb.ToCpanelParsed(*user.Username)
				parseNotes = nb.Skipped
			case models.MigrationSourceDirectAdmin:
				// DA pull-stage runs jabali's BackupUser script on the
				// source, which synthesises a cpmove-shaped tarball
				// (`cpmove-<user>/{cp,homedir,mysql}/`) so the cpanel
				// restore writers consume it unchanged. The pulled
				// file lands at user.<user>.tar.gz under the staging
				// dir.
				//
				// Use cpanel.ParseTarball — NOT directadmin.ParseDA-
				// Tarball — because the bytes on disk are cpmove
				// layout, not DA's native system-backup-user layout.
				// ParseDATarball would mis-identify SourceUser as
				// "cpmove-<user>" and point HomeDir at the wrapper
				// dir, so the per-domain rsync split would chase
				// `extracted/<user>/domains/...` which doesn't exist.
				daTarPath := filepath.Join("/var/lib/jabali-migrations", job.ID,
					fmt.Sprintf("user.%s.tar.gz", job.SourceUser))
				if cp, perr := cpanel.ParseTarball(daTarPath, extractDir); perr == nil {
					parsed = cp
					// DA's BackupUser-synthesised cpmove doesn't emit
					// dnszones/ or userdata/, so cpanel.ImportDomains
					// would see zero domains. Walk the extracted
					// homedir/domains/* (DA's per-site layout) and
					// populate DomainNames + DocRoots so the panel
					// creates one domain row + one nginx vhost per
					// hosted site. Per-domain rsync split (M35.8 P7)
					// uses DocRoots to land each public_html in the
					// right /home/<user>/domains/<dom>/ subtree.
					if parsed.HomeDir != "" {
						daDomainsRoot := filepath.Join(parsed.HomeDir, "domains")
						if entries, derr := os.ReadDir(daDomainsRoot); derr == nil {
							if parsed.DocRoots == nil {
								parsed.DocRoots = map[string]string{}
							}
							for _, e := range entries {
								if !e.IsDir() {
									continue
								}
								name := e.Name()
								if name == "" || strings.HasPrefix(name, ".") {
									continue
								}
								parsed.DomainNames = append(parsed.DomainNames, name)
								parsed.DocRoots[name] = filepath.Join("/home", *user.Username, "domains", name, "public_html")
							}
						}
					}
					// DA stores per-user maildirs at <HomeDir>/imap/<dom>/
					// <local>/Maildir (not cpanel's <HomeDir>/mail/ layout).
					// Override MailRoot so cpanel.ImportMailboxes walks the
					// right tree + insertMailboxPanelRows creates one
					// panel mailbox row per (dom, local). Forwarders /
					// autoresponders / DKIM staged under etc/<dom>/ by
					// BackupUser are NOT consumed yet (separate writer
					// pending).
					if parsed.HomeDir != "" {
						daMailRoot := filepath.Join(parsed.HomeDir, "imap")
						if st, derr := os.Stat(daMailRoot); derr == nil && st.IsDir() {
							parsed.MailRoot = daMailRoot
						}
					}
				} else {
					// Pre-extracted fallback — operator dropped the
					// cpmove tree under `<extractDir>/cp/<user>/`
					// out of band (`tar -xzf` before kicking the
					// job).
					parsed = &cpanel.ParsedTarball{
						ExtractDir: extractDir,
						HomeDir:    filepath.Join(extractDir, "cp", job.SourceUser, "homedir"),
						SourceUser: job.SourceUser,
					}
					fmt.Fprintf(cmd.ErrOrStderr(),
						"warning: cpanel.ParseTarball failed on DA tarball %s (%v); using pre-extracted cp/<user>/ assumption\n",
						daTarPath, perr)
				}
			case models.MigrationSourceCloudPanel, models.MigrationSourceCyberPanel:
				// CloudPanel + CyberPanel pull synthesise a cpmove-shaped
				// tarball (<source>/backup.go BackupUser) at
				// cpmove-<user>.tar.gz, so the cpanel restore writers consume
				// it unchanged. Both populate DomainNames/DocRoots from
				// domains-paths.txt (their authoritative domain list). CyberPanel
				// additionally ships dnszones/ once DNS lands, which ParseTarball
				// classifies into ZoneFiles automatically — additive, no change
				// here. (CyberPanel's account id is its primary domain.)
				// CloudPanel is web-only and doesn't bundle homedir/domains
				// or dnszones, so the AUTHORITATIVE domain list is
				// domains-paths.txt (written by BackupUser). Populate
				// DomainNames + DocRoots from it so ImportDomains creates one
				// panel domain + nginx vhost per site; the dest docroot is
				// jabali-native /home/<target>/domains/<dom>/public_html —
				// the per-domain rsync at the home stage lands the source
				// htdocs content there (rsyncRows below reads the same file).
				clpTar := filepath.Join("/var/lib/jabali-migrations", job.ID,
					fmt.Sprintf("cpmove-%s.tar.gz", job.SourceUser))
				if cp, perr := cpanel.ParseTarball(clpTar, extractDir); perr == nil {
					parsed = cp
					manifestPath := filepath.Join(extractDir, "cpmove-"+parsed.SourceUser, "domains-paths.txt")
					if raw, rerr := os.ReadFile(manifestPath); rerr == nil {
						if parsed.DocRoots == nil {
							parsed.DocRoots = map[string]string{}
						}
						for _, line := range strings.Split(string(raw), "\n") {
							line = strings.TrimSpace(line)
							if line == "" {
								continue
							}
							dom := strings.SplitN(line, "\t", 2)[0]
							if dom == "" {
								continue
							}
							parsed.DomainNames = append(parsed.DomainNames, dom)
							parsed.DocRoots[dom] = filepath.Join("/home", *user.Username, "domains", dom, "public_html")
						}
					}
				} else {
					// Pre-extracted fallback (operator dropped the cpmove
					// tree out of band).
					parsed = &cpanel.ParsedTarball{
						ExtractDir: extractDir,
						HomeDir:    filepath.Join(extractDir, "cpmove-"+job.SourceUser, "homedir"),
						SourceUser: job.SourceUser,
					}
					fmt.Fprintf(cmd.ErrOrStderr(),
						"warning: cpanel.ParseTarball failed on CloudPanel tarball %s (%v); using pre-extracted assumption\n",
						clpTar, perr)
				}
			case models.MigrationSourcePlesk:
				// Plesk pull synthesises a METADATA cpmove (cpmove-<slug>/
				// {cp,mysql,databases.txt,domains-paths.txt,mail-paths.txt,
				// dnszones}). DBs were streamed into mysql/ during pull;
				// docroots are rsynced source->dest at restore (below), NOT
				// staged — a real box carried a 6.9 GB DB. Parse the cpmove
				// for cp meta + the streamed mysql dumps, then take the
				// domain list from domains-paths.txt (no homedir to walk).
				pleskTar := filepath.Join("/var/lib/jabali-migrations", job.ID,
					fmt.Sprintf("user.%s.tar.gz", job.SourceUser))
				if cp, perr := cpanel.ParseTarball(pleskTar, extractDir); perr == nil {
					parsed = cp
					slug := plesk.Slug(job.SourceUser)
					manifest := filepath.Join(extractDir, "cpmove-"+slug, "domains-paths.txt")
					if raw, rerr := os.ReadFile(manifest); rerr == nil {
						if parsed.DocRoots == nil {
							parsed.DocRoots = map[string]string{}
						}
						for _, line := range strings.Split(string(raw), "\n") {
							line = strings.TrimSpace(line)
							if line == "" {
								continue
							}
							parts := strings.SplitN(line, "\t", 2)
							if len(parts) != 2 {
								continue
							}
							dom := parts[0]
							parsed.DomainNames = append(parsed.DomainNames, dom)
							parsed.DocRoots[dom] = filepath.Join("/home", *user.Username, "domains", dom, "public_html")
						}
					}
					// GH #746: the Plesk pull STREAMS each database dump into
					// cpmove-<slug>/mysql/<db>.sql AFTER extraction, so they are
					// NOT in the metadata-only tarball ParseTarball streamed —
					// MySQLDumps came back empty and no database migrated. Glob
					// the mysql/ dir so ImportDatabases has the dumps.
					if dumps, gerr := filepath.Glob(filepath.Join(extractDir, "cpmove-"+slug, "mysql", "*.sql")); gerr == nil {
						parsed.MySQLDumps = append(parsed.MySQLDumps, dumps...)
					}
				} else {
					return failJob(fmt.Errorf("plesk cpmove parse %s: %w", pleskTar, perr))
				}
			case models.MigrationSourceVirtualmin:
				vp, verr := virtualminParsed(extractDir, job, *user.Username)
				if verr != nil {
					return failJob(verr)
				}
				parsed = vp
				parseNotes = virtualminReportNotes(vp)
			case models.MigrationSourceHestia:
				// Hestia tar at /var/lib/jabali-migrations/<id>/
				// <user>.<ts>.tar (or .tar.gz). Hestia parser produces
				// a HestiaParsedTarball — for v1 we adapt the
				// MySQLDumps subset to *cpanel.ParsedTarball so
				// the cpanel restore writers can run; cron + ssh
				// keys via tarball deferred (Hestia's layout
				// doesn't contain a top-level cron/ or
				// .ssh/authorized_keys file the cpanel writers
				// recognise — operator hand-imports those today).
				// GH #327: the pull saves the Hestia backup as
				// user.<user>.tar.gz (migrate_pull_cmd.go), same as the DA
				// branch above — the import MUST use the same name or
				// ParseHestiaTarball 404s, falls through to an empty tarball,
				// and the job completes 'done' having imported only the user
				// (no domains/DBs/mail). This was the 'created the user but
				// nothing imported' bug.
				// GH #327: the Hestia pull (pullHestia) saves the tar under
				// its REMOTE basename to preserve .tar vs .tar.gz — e.g.
				// itflowapp.2026-07-05_16-10-38.tar — NOT user.<user>.tar.gz.
				// The old hardcoded name mismatched, so ParseHestiaTarball
				// 404'd, the import fell through to an empty tarball, and the
				// job finished "done" having created only the user (no
				// domains/DBs/mail). Glob the job dir for whatever single tar
				// the pull actually saved.
				hDir := filepath.Join("/var/lib/jabali-migrations", job.ID)
				hMatches, _ := filepath.Glob(filepath.Join(hDir, "*.tar"))
				if gz, _ := filepath.Glob(filepath.Join(hDir, "*.tar.gz")); len(gz) > 0 {
					hMatches = append(hMatches, gz...)
				}
				hTarPath := filepath.Join(hDir, fmt.Sprintf("user.%s.tar.gz", job.SourceUser))
				if len(hMatches) > 0 {
					hTarPath = hMatches[0]
				}
				if h, herr := hestiacp.ParseHestiaTarball(hTarPath, extractDir); herr == nil {
					// GH #327 diag: make an empty import self-explaining.
					fmt.Fprintf(cmd.ErrOrStderr(),
						"hestia import: parsed %d web domain(s), %d DNS zone(s), %d db dump(s); tar top-level=%v\n",
						len(h.DomainDirs), len(h.ZoneFiles), len(h.MySQLDumps), h.TopLevel)
					parsed = &cpanel.ParsedTarball{
						ExtractDir: extractDir,
						SourceUser: job.SourceUser,
						HomeDir:    h.WebRoot,  // Hestia rsync target = web/<dom>/public_html/...
						MailRoot:   h.MailRoot, // Hestia stores at mail/<dom>/<local>/Maildir
						MySQLDumps: h.MySQLDumps,
						// GH #1606: Hestia enumerates web dirs (DomainNames) and DNS
						// zones (ZoneFiles) INDEPENDENTLY, so a web dir without a
						// zone is a web-only domain and a zone without a web dir is a
						// DNS-only zone. Tell ImportDomains to honour that split
						// instead of creating every domain full-facet.
						SeparateWebDNSLists: true,
					}
					if h.SSHKeys != "" {
						parsed.SSHAuthorized = []string{h.SSHKeys}
					}
					if h.CronFile != "" {
						parsed.CronFiles = []string{h.CronFile}
					}
					// JAB-28: feed Hestia BIND zones (dns/<dom>/conf/<dom>.db)
					// to cpanel.ImportDNS so source records migrate instead of
					// only the generic bootstrap zone.
					if len(h.ZoneFiles) > 0 {
						parsed.ZoneFiles = h.ZoneFiles
					}
					// M35.4 Hestia DomainNames+DocRoots fallback for
					// ImportDomains (no BIND zones in Hestia tarball).
					// Target docroot mirrors the source layout:
					//   /home/<target>/web/<dom>/public_html
					// ImportHome rsync runs first + lands content there.
					if len(h.DomainDirs) > 0 {
						parsed.DomainNames = make([]string, 0, len(h.DomainDirs))
						parsed.DocRoots = make(map[string]string, len(h.DomainDirs))
						for name := range h.DomainDirs {
							parsed.DomainNames = append(parsed.DomainNames, name)
							parsed.DocRoots[name] = filepath.Join(
								"/home", *user.Username, "domains", name, "public_html")
						}
					}
					// GH #633: HestiaCP keeps each DB user's mysql_native_password
					// hash in db/<db>/hestia/db.conf (MD5= field). Recreate the
					// ORIGINAL DB users with those hashes (preserve-gated in
					// restore_dbs) so migrated apps keep their hardcoded db creds.
					if creds := hestiacp.ParseDBCredentials(extractDir); len(creds) > 0 {
						parsed.CompatUsers = make([]cpanel.CompatUser, 0, len(creds))
						for _, c := range creds {
							parsed.CompatUsers = append(parsed.CompatUsers, cpanel.CompatUser{
								Name:  c.User,
								Host:  "localhost",
								Hash:  c.Hash,
								Grant: []cpanel.CompatGrant{{SourceDB: c.DBName, Privs: []string{"ALL"}}},
							})
						}
					}
					// The PostgreSQL dumps the parser left out: the databases
					// stage reports them.
					for _, s := range h.Skipped {
						if strings.HasPrefix(s, "postgres_unsupported:") {
							parsed.Skipped = append(parsed.Skipped, s)
						}
					}
				} else if _, statErr := os.Stat(hTarPath); statErr == nil {
					// GH #327: the tar is PRESENT but unparseable — do NOT
					// silently fall through to an empty import + mark the job
					// done. That is exactly the "created the user, imported
					// nothing" failure. Fail loudly so the operator sees it.
					return fmt.Errorf("hestia import: backup %s exists but ParseHestiaTarball failed: %w", hTarPath, herr)
				} else {
					parsed = &cpanel.ParsedTarball{
						ExtractDir: extractDir,
						SourceUser: job.SourceUser,
					}
					fmt.Fprintf(cmd.ErrOrStderr(),
						"warning: ParseHestiaTarball failed (%v); using pre-extracted assumption\n", herr)
				}
			default:
				// cpanel + whm_pkgacct
				p, err := cpanel.ParseTarball(
					filepath.Join("/var/lib/jabali-migrations", job.ID, fmt.Sprintf("cpmove-%s.tar.gz", job.SourceUser)),
					extractDir,
				)
				if err != nil {
					p = &cpanel.ParsedTarball{
						ExtractDir: extractDir,
						HomeDir:    filepath.Join(extractDir, "cp", job.SourceUser, "homedir"),
						SourceUser: job.SourceUser,
					}
					fmt.Fprintf(cmd.ErrOrStderr(),
						"warning: ParseTarball failed (%v); falling back to assumed pre-extracted layout\n", err)
				}
				parsed = p
			}

			primaryDomain := ""
			if meta != nil {
				primaryDomain = meta.PrimaryDomain
			}
			defaultOwnerEmail(parsed, parseKind, job.SourceUser, primaryDomain)

			payload := &cpanelRunPayload{
				parsed:         parsed,
				targetUserID:   user.ID,
				targetUsername: *user.Username,
				notes:          parseNotes,
				nativeHome:     parseKind == daNativeParseKind,
			}

			runner := &migrate.Runner{
				Jobs:  jobsRepo,
				Agent: sharedAgent,
				StageCallbacks: map[string]migrate.StageCallback{
					migrate.StageAnalyze:  cpanelAnalyzeCallback(jobsRepo),
					migrate.StageValidate: validateStageCallback(usersRepo, domainsRepo, *user.Username, adoptExisting),
					migrate.StageRestore: cpanelRestoreCallback(
						sshRepo, cronsRepo, dbsRepo, dbUsersRepo, dbGrantsRepo, domainsRepo, mbRepo, fwdRepo, arRepo, filtersRepo, phpPoolsRepo, dnsZonesRepo, dnsRecordsRepo, usersRepo, sslCertsRepo, kc, preserveSourceState,
					),
				},
			}
			runner.WithContext(payload)
			runErr := runner.Run(ctx, job.ID)
			// JAB-31: the pipeline stamps 'done' on best-effort imports even when
			// core areas failed. If the restore recorded critical failures,
			// downgrade done→degraded and (unless --allow-degraded) exit non-zero
			// so operators don't trust an unusable account.
			if runErr == nil && len(payload.criticals) > 0 {
				msg := "critical failures: " + strings.Join(payload.criticals, "; ")
				if j, lerr := jobsRepo.FindByID(ctx, job.ID); lerr == nil && j != nil && shouldDowngradeToDegraded(j.State, payload.criticals) {
					if uErr := jobsRepo.UpdateState(ctx, job.ID, models.MigrationStateDegraded, &msg); uErr != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: mark degraded: %v\n", uErr)
					}
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "DEGRADED: restore completed but %s\n", msg)
				if !allowDegraded {
					runErr = fmt.Errorf("migration degraded — %s (re-run after fixing, or pass --allow-degraded to accept)", msg)
				}
			}
			// JAB-88: surface the restore stage summary (mailboxes, dbs, domains,
			// ssl, …) on the operator's terminal. The runner only folds these into
			// manifest_json (DB), so `jabali migrate restore` printed NOTHING about
			// mail — an operator couldn't see that a migrated mailbox got a fresh
			// password (silent lockout). Print them so the notice is actually read.
			if j, lerr := jobsRepo.FindByID(ctx, job.ID); lerr == nil && j != nil && j.ManifestJSON != nil {
				var stageMsgs []string
				if json.Unmarshal([]byte(*j.ManifestJSON), &stageMsgs) == nil && len(stageMsgs) > 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "  restore summary:")
					for _, msg := range stageMsgs {
						fmt.Fprintf(cmd.OutOrStdout(), "    - %s\n", msg)
					}
				}
			}

			// JAB-87: record where an offline restore landed (dest_user +
			// dest_domain) so the admin Migrations list/detail shows the
			// destination — only the SSH pull path set these before. Best-effort:
			// a successful restore must never fail because we couldn't stamp
			// observability columns. Gate on a terminal SUCCESS state (done or
			// degraded — the account was actually restored).
			if j, lerr := jobsRepo.FindByID(ctx, job.ID); lerr == nil && j != nil {
				switch j.State {
				case models.MigrationStateDone, models.MigrationStateDegraded:
					if payload.targetUsername != "" {
						if uerr := jobsRepo.UpdateDestUser(ctx, job.ID, payload.targetUsername); uerr != nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "warning: record dest_user: %v\n", uerr)
						}
					}
					destDomain := ""
					if meta != nil {
						destDomain = meta.PrimaryDomain // cpanel: authoritative DNS= value
					}
					if destDomain == "" && payload.parsed != nil && len(payload.parsed.DomainNames) > 0 {
						// Hestia/DirectAdmin tarballs carry no primary flag; the parser +
						// describe treat the FIRST scanned domain as primary
						// (hestiacp/describe.go). Follow the same convention.
						destDomain = payload.parsed.DomainNames[0]
					}
					if destDomain == "" {
						// Defensive: some jobs may carry a full AccountManifest here.
						destDomain = primaryDomainFromManifest(j.ManifestJSON)
					}
					if destDomain != "" {
						if derr := jobsRepo.UpdateDestDomain(ctx, job.ID, destDomain); derr != nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "warning: record dest_domain: %v\n", derr)
						}
					}
					registerImportedApps(ctx, cmd.OutOrStdout(), sharedAgent, domainsRepo,
						repository.NewApplicationInstallRepository(sharedDB), user)
				}
			}

			// Staging-dir cleanup. Re-load the job so we see the
			// terminal state the runner just stamped (done / failed).
			// Operator can suppress via --keep-staging when debugging.
			// JAB-43: degraded is terminal too — clean it like done so a
			// degraded restore doesn't silently leave GBs in /var/lib/jabali-
			// migrations (pass --keep-staging to retain for debugging).
			//
			// GH #746: a FAILED import is retryable — keep its staging so the
			// operator's retry doesn't re-pull the whole account (nor re-write
			// the source secret). The reaper's age-based sweep still reaps
			// abandoned failed staging after stagingMaxAge.
			if !keepStaging {
				if j, lerr := jobsRepo.FindByID(ctx, job.ID); lerr == nil && j != nil {
					switch j.State {
					case models.MigrationStateDone,
						models.MigrationStateCancelled, models.MigrationStateDegraded:
						stagingDir := filepath.Join("/var/lib/jabali-migrations", job.ID)
						if rmErr := os.RemoveAll(stagingDir); rmErr != nil {
							fmt.Fprintf(cmd.ErrOrStderr(),
								"warning: staging cleanup failed for %s: %v\n", stagingDir, rmErr)
						} else {
							fmt.Fprintf(cmd.OutOrStdout(),
								"staging dir %s removed (state=%s; pass --keep-staging to retain for debug)\n",
								stagingDir, j.State)
						}
					}
				}
			}
			return runErr
		},
	}
	cmd.Flags().StringVar(&jobID, "job-id", "", "migration_jobs.id (ULID) — required")
	cmd.Flags().BoolVar(&keepStaging, "keep-staging", false, "do NOT delete /var/lib/jabali-migrations/<job-id>/ after run (debug aid)")
	cmd.Flags().BoolVar(&allowDegraded, "allow-degraded", false, "exit 0 even if the restore ends degraded (a core area — DB/mail/health — failed)")
	cmd.Flags().BoolVar(&adoptExisting, "adopt-existing-user", false, "confirm importing into a destination account that already exists and that this job did not create. Audited. Without it such an import is refused.")
	cmd.Flags().BoolVar(&preserveSourceState, "preserve-source-state", false, "keep imported source state ACTIVE (mail forwarders/catchalls/filters/autoresponders, and — as later PRs land — credentials/SSL/SSH). Default OFF: imported artifacts land inert and the operator re-activates trusted ones in the panel. Only use for trusted same-owner migrations.")
	cmd.Flags().StringVar(&targetUser, "target-user", "", "destination jabali username — auto-created if --target-email + --target-password supplied")
	cmd.Flags().StringVar(&targetEmail, "target-email", "", "destination user email (only used when auto-creating)")
	cmd.Flags().StringVar(&targetPassword, "target-password", "", "destination user password (only used when auto-creating; ≥10 chars)")
	cmd.Flags().StringVar(&targetPackageID, "target-package-id", "", "hosting package ULID (only used when auto-creating)")
	return cmd
}

// runJabaliImport (GH #954) is the dest-side import arm for a Jabali source. The
// pull stage staged a restic account_backup repo (+ the source box's restic
// password) under /var/lib/jabali-migrations/<job>/. This restores it via the DR
// account-restore path: list the account's manifest snapshot, preflight for
// collisions, dispatch backup.restore with target_user_id=<source ULID> (so the
// user is CREATED, not looked up), then reconstruct the panel rows from the meta
// bundle — the step that makes the migrated resources panel-managed rather than
// orphaned. Bypasses migrate.Runner entirely, so it stamps its own state +
// migration_stages rows.
func runJabaliImport(
	ctx context.Context,
	cmd *cobra.Command,
	job *models.MigrationJob,
	jobsRepo repository.MigrationJobRepository,
	usersRepo repository.UserRepository,
	domainsRepo repository.DomainRepository,
	dbsRepo repository.DatabaseRepository,
	dockerAppsRepo repository.DockerAppRepository,
	targetUserFlag string,
	targetPackageID string,
	keepStaging bool,
) error {
	localDir := filepath.Join(jabaliMigrationsRoot, job.ID)
	repoDir := filepath.Join(localDir, "repo")
	pwPath := filepath.Join(localDir, "source-restic.password")
	if _, err := os.Stat(repoDir); err != nil {
		return fmt.Errorf("jabali import: staged repo %s missing — run `jabali migrate pull-source --job-id %s` first: %w", repoDir, job.ID, err)
	}
	if _, err := os.Stat(pwPath); err != nil {
		return fmt.Errorf("jabali import: staged source password %s missing — re-run pull-source: %w", pwPath, err)
	}

	// Destination username = the source account username (1:1), unless the
	// operator overrode it. Never a reserved system account.
	targetUser := targetUserFlag
	if targetUser == "" {
		def, _, derr := importTargetUsername(ctx, usersRepo, repository.NewAccountContainmentRepository(sharedDB), job)
		if derr != nil {
			return derr
		}
		targetUser = def
	}
	if accountguard.IsReservedNewAccountName(targetUser) {
		return fmt.Errorf("jabali import: refusing to migrate into reserved system user %q", targetUser)
	}

	_ = jobsRepo.UpdateState(ctx, job.ID, models.MigrationStateRestoring, nil)
	stRestore := wpMigStartStage(ctx, jobsRepo, job.ID, "restore")

	// Synthetic in-memory local destination over the pulled repo — no persisted
	// backup_destinations row (nothing to clean up). buildRestoreParams +
	// account_list_manifests only read .URL/.Kind/.Name off it.
	picked := &models.BackupDestination{
		Kind: models.BackupDestinationKindLocal,
		URL:  repoDir,
		Name: "jabali-migrate-" + job.ID,
	}

	ag := jabaliImportAgent()

	// The pulled repository is whatever the source server built, so the agent
	// restores it confined like an uploaded backup file. An agent that doesn't
	// know the confinement would restore it unconfined: refuse (fail closed).
	if !api.AgentHasCapability(ctx, ag, api.CapRestoreRepoConfinement) {
		return errors.New("jabali import: the server agent must be updated before a Jabali repository can be imported safely")
	}

	// 1. List the account's manifest snapshots in the pulled repo, opening it
	//    with the SOURCE box password via password_file (no rekey).
	listCtx, listCancel := context.WithTimeout(ctx, 5*time.Minute)
	rawList, err := ag.Call(listCtx, "backup.account_list_manifests", map[string]any{
		"repo_url":      repoDir,
		"password_file": pwPath,
	})
	listCancel()
	if err != nil {
		return fmt.Errorf("jabali import: list account manifests: %w", err)
	}
	var listResp struct {
		Manifests []accountManifestRow `json:"manifests"`
		Total     int                  `json:"total"`
	}
	if err := json.Unmarshal(rawList, &listResp); err != nil {
		return fmt.Errorf("jabali import: decode manifests: %w", err)
	}
	// The repo carries exactly one freshly-backed-up account. 0 manifests ⇒ the
	// source backup did not finish; >1 distinct user_id ⇒ wrong/dirty repo. Fail
	// loudly rather than silently restore the wrong thing (GH #327 scar).
	userIDs := map[string]bool{}
	for _, m := range listResp.Manifests {
		if m.UserID != "" {
			userIDs[m.UserID] = true
		}
	}
	if len(listResp.Manifests) == 0 || len(userIDs) == 0 {
		return fmt.Errorf("jabali import: no account manifests in the staged repo — the source backup did not complete; re-run pull-source")
	}
	if len(userIDs) > 1 {
		return fmt.Errorf("jabali import: staged repo carries %d distinct users — expected exactly 1; refusing", len(userIDs))
	}
	// Manifests are newest-first from the agent.
	snap := listResp.Manifests[0]
	sourceULID := snap.UserID
	snapshotID := snap.SnapshotID
	if sourceULID == "" || snapshotID == "" {
		return fmt.Errorf("jabali import: manifest missing user_id/snapshot_id (got user_id=%q snapshot=%q)", sourceULID, snapshotID)
	}

	// 2. Collision preflight (this replaces the bypassed Validate stage). Neither
	//    the target username NOR the source ULID may already exist on this box —
	//    the DR restore CREATES both, and a collision would clobber a live account.
	if u, lookupErr := usersRepo.FindByUsername(ctx, targetUser); lookupErr == nil && u != nil {
		return fmt.Errorf("jabali import: destination username %q already exists (id=%s) — pick a different --target-user or remove it first", targetUser, u.ID)
	} else if lookupErr != nil && !errors.Is(lookupErr, repository.ErrNotFound) {
		return fmt.Errorf("jabali import: lookup username %q: %w", targetUser, lookupErr)
	}
	if u, lookupErr := usersRepo.FindByID(ctx, sourceULID); lookupErr == nil && u != nil {
		return fmt.Errorf("jabali import: a user with the source's id %s already exists here — refusing (would collide). Migrate to a fresh box or remove it first", sourceULID)
	} else if lookupErr != nil && !errors.Is(lookupErr, repository.ErrNotFound) {
		return fmt.Errorf("jabali import: lookup id %s: %w", sourceULID, lookupErr)
	}

	// 3. Restore via the DR path (creates the user + reconstructs resources).
	restoreJobID := ids.NewULID()
	params := buildRestoreParams(restoreJobID, snapshotID, sourceULID, targetUser, true, picked)
	params["password_file"] = pwPath // open the foreign-password repo (no rekey)
	params["ftp_passwords"] = true   // this restore creates the account: its FTP passwords are the file's
	if err := jabaliImportConfineParams(ctx, ag, domainsRepo, dbsRepo, dockerAppsRepo, repoDir, pwPath, snapshotID, sourceULID, params); err != nil {
		return fmt.Errorf("jabali import: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(),
		"→ jabali account-restore job=%s target_user=%s(id=%s) snapshot=%s\n",
		restoreJobID, targetUser, sourceULID, snapshotID)
	callCtx, callCancel := context.WithTimeout(ctx, 1*time.Hour)
	rawRestore, err := ag.Call(callCtx, "backup.restore", params)
	callCancel()
	if err != nil {
		return fmt.Errorf("jabali import: agent backup.restore: %w", err)
	}
	fmt.Fprintln(cmd.OutOrStdout(), "✓ agent backup.restore returned")
	var confined struct {
		UploadConfinementEnforced bool `json:"upload_confinement_enforced"`
	}
	if jerr := json.Unmarshal(rawRestore, &confined); jerr != nil || !confined.UploadConfinementEnforced {
		return errors.New("jabali import: the agent did not confirm the confined restore; the import is not trusted")
	}

	// 4. Reconstruct the panel-DB rows from the meta stage. WITHOUT this the data
	//    lands on disk but no panel rows exist (orphaned) — the account-restore CLI
	//    runs the same step after its agent call, and so must we. The repository is
	//    the source server's work, so its rows are rebuilt as an uploaded file's:
	//    untrusted, a plain tenant, and only for what the agent restored.
	var resp struct {
		User     accountRestoreUserBlock `json:"user"`
		Metadata json.RawMessage         `json:"metadata"`
		Applied  []string                `json:"applied"`
		Warnings []string                `json:"warnings"`
		Stages   []restoreReplyStage     `json:"stages"`
	}
	if jerr := json.Unmarshal(rawRestore, &resp); jerr == nil {
		claims, cerr := api.ImportedClaims(rawRestore, targetPackageID)
		switch {
		case cerr != nil:
			fmt.Fprintf(cmd.OutOrStdout(), "WARNING: panel rows not rebuilt: %v\n", cerr)
		case len(resp.Metadata) > 0:
			pinned, perr := pinMetadataToAccount(resp.Metadata, sourceULID, targetUser)
			if perr != nil {
				return fmt.Errorf("jabali import: panel rows not rebuilt: %w", perr)
			}
			resp.Metadata = pinned
			applyImportedMetadata(ctx, cmd, resp.Metadata, claims)
		case resp.User.ID != "":
			pkgID := importFallbackPackage(ctx, targetPackageID)
			switch {
			case resp.User.IsAdmin:
				fmt.Fprintln(cmd.OutOrStdout(), "WARNING: panel user row not reconstructed: the repository's account is an administrator")
			case pkgID == "":
				fmt.Fprintln(cmd.OutOrStdout(), "WARNING: panel user row not reconstructed: no package was chosen and the server has no default package")
			default:
				resp.User.ID, resp.User.Username, resp.User.UIDAtSource = sourceULID, targetUser, 0
				if cerr := ensurePanelUserRow(ctx, cmd, resp.User, pkgID); cerr != nil {
					fmt.Fprintf(cmd.OutOrStdout(), "WARNING: panel user row reconstruction failed: %v\n", cerr)
				}
			}
		}
		for _, w := range resp.Warnings {
			fmt.Fprintf(cmd.OutOrStdout(), "  restore warning: %s\n", w)
		}
		printFailedRestoreStages(cmd.OutOrStdout(), resp.Stages)
	} else {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: decode restore reply: %v (data may be applied but panel rows unverified)\n", jerr)
	}
	regrantRestoredPostgresCLI(ctx, cmd.OutOrStdout(), ag, rawRestore, sourceULID)

	wpMigDoneStage(ctx, jobsRepo, stRestore)
	_ = jobsRepo.UpdateState(ctx, job.ID, models.MigrationStateDone, nil)

	// JAB-87 observability: stamp dest_user + dest_domain so the admin Migrations
	// list shows where it landed.
	if uerr := jobsRepo.UpdateDestUser(ctx, job.ID, targetUser); uerr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: record dest_user: %v\n", uerr)
	}
	if dom := firstDomainForUser(ctx, domainsRepo, sourceULID); dom != "" {
		if derr := jobsRepo.UpdateDestDomain(ctx, job.ID, dom); derr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: record dest_domain: %v\n", derr)
		}
	}

	fmt.Fprintf(cmd.OutOrStdout(),
		"✓ jabali migration complete: user %s restored (source id %s preserved).\n"+
			"  NOTE: check the \"login:\" line above — when it says NOT restored, issue a\n"+
			"  password-reset link with: jabali user password %s --link\n"+
			"  Mailbox message bodies are replayed into Stalwart (see the mail → line for\n"+
			"  the count); a source mailbox with no messages simply shows 0.\n",
		targetUser, sourceULID, targetUser)

	// Staging cleanup (mirrors the tarball path). This also removes the staged
	// source restic password. --keep-staging retains it for debugging.
	if !keepStaging {
		if rmErr := os.RemoveAll(localDir); rmErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: staging cleanup failed for %s: %v\n", localDir, rmErr)
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "staging dir %s removed (pass --keep-staging to retain)\n", localDir)
		}
	}
	return nil
}

// jabaliMigrationsRoot is where the pull stage stages a job; tests swap it.
var jabaliMigrationsRoot = "/var/lib/jabali-migrations"

// jabaliImportAgent is the agent client the Jabali import uses; tests swap it.
var jabaliImportAgent = func() agent.AgentInterface {
	return agent.NewClient(agent.Config{Timeout: 1 * time.Hour})
}

// jabaliImportConfineParams adds the confinement of an uploaded backup file to
// the backup.restore params of a Jabali import: the same builder, for an
// account that is new here, so it owns nothing and every database, docker app
// and domain that exists on this server is someone else's. Mail is restored
// only for the manifest's domains that don't exist here yet. A lookup that
// fails refuses the import rather than send a partial list.
func jabaliImportConfineParams(ctx context.Context, ag agent.AgentInterface, domainsRepo repository.DomainRepository,
	dbsRepo repository.DatabaseRepository, dockerAppsRepo repository.DockerAppRepository,
	repoDir, pwPath, snapshotID, sourceULID string, params map[string]any) error {
	if err := api.UploadRestoreParams(ctx, sourceULID, dbsRepo, domainsRepo, dockerAppsRepo, params); err != nil {
		return err
	}
	raw, err := ag.Call(ctx, "backup.manifest_read", map[string]any{
		"repo_url":             repoDir,
		"password_file":        pwPath,
		"manifest_snapshot_id": snapshotID,
	})
	if err != nil {
		return fmt.Errorf("read the manifest's domains: %w", err)
	}
	var man struct {
		Domains []string `json:"domains"`
	}
	if err := json.Unmarshal(raw, &man); err != nil {
		return fmt.Errorf("decode the manifest's domains: %w", err)
	}
	allowed := []string{}
	for _, d := range man.Domains {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" {
			continue
		}
		_, ferr := domainsRepo.FindByName(ctx, d)
		switch {
		case ferr == nil:
			// exists here: its mail is not the source's to write
		case errors.Is(ferr, repository.ErrNotFound):
			allowed = append(allowed, d)
		default:
			return fmt.Errorf("look up domain %s: %w", d, ferr)
		}
	}
	params["allowed_mail_domains"] = allowed
	return nil
}

// firstDomainForUser returns the name of the user's first domain (JAB-87
// observability best-effort), or "" if none / on error.
func firstDomainForUser(ctx context.Context, domainsRepo repository.DomainRepository, userID string) string {
	doms, _, err := domainsRepo.ListByUserID(ctx, userID, repository.ListOptions{Limit: 1})
	if err != nil || len(doms) == 0 {
		return ""
	}
	return doms[0].Name
}

// cpanelRunPayload is the opaque payload threaded through every
// stage callback. The runner forwards it via WithContext.
type cpanelRunPayload struct {
	parsed         *cpanel.ParsedTarball
	targetUserID   string
	targetUsername string
	// criticals (JAB-31) collects core-area failures observed during the restore
	// stage (DB dumps all skipped, mail found-but-not-pushed, 0 healthy domains).
	// The run command reads it after the runner finishes and, when non-empty,
	// downgrades the job from done to degraded + exits non-zero.
	criticals []string
	// notes are the parse step's lines for the restore summary: what an
	// adapter read but does not carry (DirectAdmin's FTP accounts, pointers,
	// local-name forwarders, ...), so the report lists them.
	notes []string
	// nativeHome: parsed.HomeDir is already the jabali home layout (a
	// DirectAdmin user backup), copied docroot by docroot, then the rest.
	nativeHome bool
}

// Core-area failure thresholds (JAB-31). Each returns true when an area ran but
// produced nothing usable — a "done" job in that state is misleading.
// dbDumpsAllSkipped reports the JAB-31 core failure: dumps were present and
// NONE of them ended up as a database on this box.
//
// JAB-215: a database left in place by an earlier run of the same account
// counts as handled. Otherwise every recovery re-run of an account that got
// past the DB stage ends degraded even though its databases are complete —
// the flag then means nothing when a database is genuinely missing.
func dbDumpsAllSkipped(dumps, created, alreadyPresent int) bool {
	return dumps > 0 && created == 0 && alreadyPresent == 0
}
func mailFoundNonePushed(found int, pushed int64) bool { return found > 0 && pushed == 0 }

// postgresNotMigrated turns the parser's postgres_unsupported entries into
// report lines: the archive's PostgreSQL databases are not migrated.
func postgresNotMigrated(skipped []string) []string {
	var out []string
	for _, s := range skipped {
		if path, ok := strings.CutPrefix(s, "postgres_unsupported:"); ok {
			out = append(out, fmt.Sprintf("databases: %s: PostgreSQL database not migrated (PostgreSQL databases are not carried over)", path))
		}
	}
	return out
}

// shouldDowngradeToDegraded gates the done→degraded transition: the runner
// stamped done but the restore recorded at least one core-area failure.
func shouldDowngradeToDegraded(state string, criticals []string) bool {
	return state == models.MigrationStateDone && len(criticals) > 0
}

// validateStageCallback bridges the runner's StageCallback shape
// to migrate.Validate. Reports projection counts via warnings;
// blockers fail the stage so the runner halts before restore.
func validateStageCallback(users repository.UserRepository, domains repository.DomainRepository, targetUsername string, adoptExisting bool) migrate.StageCallback {
	return func(ctx context.Context, job *models.MigrationJob, payload any) (int64, []string, error) {
		p, ok := payload.(*cpanelRunPayload)
		if !ok {
			return 0, nil, fmt.Errorf("validate: bad payload type")
		}
		// Hand-roll a minimal manifest from what the parsed
		// tarball + job row already tells us. Full
		// AccountManifest assembly lives on the Discoverer; this
		// stage runs against the post-pull data.
		mf := &migrate.AccountManifest{
			SchemaVersion: migrate.ManifestSchemaVersion,
			Source: migrate.SourceRef{
				Kind: job.SourceKind,
				Host: job.SourceHost,
				User: job.SourceUser,
			},
		}
		// JAB-55: populate the manifest from the parsed backup so Validate can
		// actually catch domain/DB conflicts before any destructive restore stage
		// runs — it used to validate an empty manifest (zero projections, no
		// blockers). Domains come from ZoneFiles (cPanel BIND) or DomainNames
		// (DA/Hestia fallback); databases from the per-DB SQL dumps.
		if p != nil && p.parsed != nil {
			seenDom := map[string]bool{}
			addDom := func(name string) {
				name = strings.TrimSpace(name)
				if name == "" || seenDom[name] {
					return
				}
				seenDom[name] = true
				mf.Domains = append(mf.Domains, migrate.DomainSpec{Name: name, DocRoot: p.parsed.DocRoots[name]})
			}
			for _, zf := range p.parsed.ZoneFiles {
				addDom(strings.TrimSuffix(filepath.Base(zf), ".db"))
			}
			for _, name := range p.parsed.DomainNames {
				addDom(name)
			}
			seenDB := map[string]bool{}
			for _, dump := range p.parsed.MySQLDumps {
				name := strings.TrimSuffix(filepath.Base(dump), ".sql")
				if name == "" || seenDB[name] {
					continue
				}
				seenDB[name] = true
				mf.Databases = append(mf.Databases, migrate.DatabaseSpec{Engine: "mysql", Name: name})
			}
		}
		// target_user_exists is suppressed only for the account this job
		// created, or one the admin explicitly adopted. A bare
		// target_user_id proves neither: a wizard mapping or a name match
		// stamps it too.
		acceptUserID := ""
		if job.TargetUserID != nil && migrate.AcceptExistingTarget(job, *job.TargetUserID, adoptExisting) {
			acceptUserID = *job.TargetUserID
		}
		// GH #646: a refresh job legitimately targets its own already-present
		// domain; accept-existing-domain is same-user-only inside Validate.
		acceptDomain := job.Mode == "refresh"
		rpt, err := migrate.Validate(ctx, migrate.ValidateDeps{
			Users: users, Domains: domains,
		}, mf, targetUsername, acceptUserID, acceptDomain)
		if err != nil {
			return 0, nil, fmt.Errorf("validate: %w", err)
		}
		warnings := []string{
			fmt.Sprintf("projections: domains=%d dbs=%d mailboxes=%d",
				rpt.Projections.DomainsToCreate,
				rpt.Projections.DBsToCreate,
				rpt.Projections.MailboxesToCreate),
		}
		if len(rpt.Blockers) > 0 {
			return 0, warnings, fmt.Errorf("validate blockers: %d (first: %s)",
				len(rpt.Blockers), rpt.Blockers[0].Detail)
		}
		_ = p
		return 0, warnings, nil
	}
}

// cpanelRestoreCallback orchestrates every per-area writer in a
// fixed safe order: ssh keys → cron → databases → DNS → home.
// Each writer's Skipped slice is folded into the warnings.
//
// agent.AgentInterface is read off the package-level sharedAgent at
// callback time rather than passed in — avoids the awkward
// interface-vs-concrete dance and matches how every other panel-api
// CLI subcommand reaches the agent.
func cpanelRestoreCallback(
	sshRepo repository.SSHKeyRepository,
	cronRepo repository.CronJobRepository,
	dbsRepo repository.DatabaseRepository,
	dbUsersRepo repository.DatabaseUserRepository,
	dbGrantsRepo repository.DatabaseUserGrantRepository,
	domainsRepo repository.DomainRepository,
	mbRepo repository.MailboxRepository,
	fwdRepo repository.EmailForwarderRepository,
	arRepo repository.EmailAutoresponderRepository,
	filtersRepo repository.EmailFilterRepository,
	phpPoolsRepo repository.PHPPoolRepository,
	dnsZonesRepo repository.DNSZoneRepository,
	dnsRecordsRepo repository.DNSRecordRepository,
	usersRepo repository.UserRepository,
	sslCertsRepo repository.SSLCertificateRepository,
	kc *kratosclient.Client,
	preserveSourceState bool,
) migrate.StageCallback {
	return func(ctx context.Context, job *models.MigrationJob, payload any) (int64, []string, error) {
		var _ agent.AgentInterface = sharedAgent // compile-time guard
		p, ok := payload.(*cpanelRunPayload)
		if !ok {
			return 0, nil, fmt.Errorf("restore: bad payload type")
		}

		// JAB-46: what imported source state may come in ACTIVE. Read the
		// wizard's per-concern opt-in from PlanJSON (absent/malformed => preserve
		// nothing = secure); the --preserve-source-state CLI flag forces all-on
		// for trusted same-owner migrations.
		preserve := migrationPlanPreserve(job)
		if preserveSourceState {
			preserve = planPreserve{MailRouting: true, Credentials: true, SSL: true, SSH: true}
		}
		var warnings []string
		var bytes int64
		warnings = append(warnings, p.notes...)

		// The migration imports (home rsync, mailbox maildirs, big DB
		// loads) routinely run far longer than the shared agent client's
		// default per-call deadline (config default 30s / 120s fallback),
		// which killed every big account with
		// "agent.migration.import_home: agent: read: i/o timeout". Use a
		// dedicated long-deadline client for the whole restore stage —
		// same as account-restore (1h) and system-restore (4h) already do.
		restoreAgent := agent.NewClient(agent.Config{Timeout: 4 * time.Hour})

		plan, planOK := migrationPlanAreasChecked(job)
		if !planOK {
			// JAB-56: fail closed on a malformed plan instead of importing all.
			return bytes, warnings, fmt.Errorf("migration plan (PlanJSON) is malformed — refusing to import; fix or clear the plan")
		}

		// JAB-56: SSH keys are account/shell data — gate under the websites area
		// (the account-hosting toggle). Skipped areas are reported, not imported.
		var err error
		var sshRes *cpanel.SSHKeyImportResult
		if plan.Websites {
			sshRes, err = cpanel.ImportSSHKeys(ctx, sshRepo, p.parsed, p.targetUserID, preserve.SSH)
			if err != nil {
				return bytes, warnings, fmt.Errorf("ssh: %w", err)
			}
			warnings = append(warnings, fmt.Sprintf("ssh: created=%d", sshRes.Created))
			warnings = append(warnings, sshRes.Skipped...)
			// #327: when keys were found but none imported, say WHY prominently —
			// the per-key skip lines above are easy to miss. Two common reasons:
			// migrations reset SSH access by default (JAB-53), and keys weaker than
			// RSA-2048 are rejected.
			if sshRes.Created == 0 && len(sshRes.Skipped) > 0 && !preserve.SSH {
				warnings = append(warnings, "ssh: NO keys imported — SSH access is RESET on migration by default; re-add trusted keys in the SSH Keys page, or re-run with --preserve-source-state. (Keys weaker than RSA-2048 are always rejected as too weak — regenerate as ed25519 or RSA>=2048.)")
			} else if sshRes.Created == 0 && len(sshRes.Skipped) > 0 {
				warnings = append(warnings, "ssh: keys were found but none imported — see the ssh: lines above (a common cause is a key weaker than RSA-2048, which is rejected; regenerate as ed25519 or RSA>=2048).")
			}
		} else {
			warnings = append(warnings, "ssh: skipped (websites disabled in plan)")
		}

		// Non-nil so a disabled databases area still yields empty Credentials for
		// the app-config rewriter below (no nil deref).
		dbsRes := &cpanel.DBImportResult{}
		if plan.Databases {
			dbsRes, err = cpanel.ImportDatabases(ctx, dbsRepo, dbUsersRepo, dbGrantsRepo, restoreAgent, p.parsed, p.targetUserID, p.targetUsername, preserve.Credentials)
			if err != nil {
				return bytes, warnings, fmt.Errorf("databases: %w", err)
			}
			warnings = append(warnings, fmt.Sprintf("databases: created=%d verified_existing=%d",
				dbsRes.Created, dbsRes.AlreadyPresent))
			warnings = append(warnings, dbsRes.Skipped...)
			warnings = append(warnings, postgresNotMigrated(p.parsed.Skipped)...)
			// JAB-31: DB dumps present but none imported is a core failure, not a
			// warning — a "done" job here has no databases.
			if dbDumpsAllSkipped(len(p.parsed.MySQLDumps), dbsRes.Created, dbsRes.AlreadyPresent) {
				p.criticals = append(p.criticals, fmt.Sprintf(
					"databases: %d dump(s) present but 0 imported", len(p.parsed.MySQLDumps)))
			}
		} else {
			warnings = append(warnings, "databases: skipped (databases disabled in plan)")
		}

		// cPanel/WHM SSH pull: pkgacct ran with --skiphomedir, which on cPanel
		// excludes homedir/* — the Maildirs under ~/mail included. Nothing else
		// copies ~/mail, so the import walked an empty tree and moved ZERO
		// mailboxes while the job reported done. Same gap JAB-152 closed for
		// Plesk and CyberPanel.
		//
		// The copy runs HERE, before ImportDomains: a domain's mail facet is
		// decided from the ~/mail/<domain> directories (scanMailDomains), and on
		// an SSH pull they only exist once this copy has run. Copied after the
		// domains, every domain of a live pull was created mail-off and every
		// mailbox came in send-only ("hosted elsewhere"), though the source
		// received its mail. The password-hash files are still copied right
		// before the mailbox import (below), so they sit on disk for that step
		// only, not through the docroot rsync.
		cpanelMailCrit := ""
		if plan.Mailboxes {
			root, lines, crit := cpanelPullMail(ctx, restoreAgent.Call, job, p.parsed.SourceUser, p.targetUsername)
			warnings = append(warnings, lines...)
			if crit != "" {
				cpanelMailCrit = crit
				p.criticals = append(p.criticals, crit)
			}
			if root != "" {
				p.parsed.MailRoot = root
			}
		}

		// JAB-56: gate all website content (home/docroot rsync + domain rows) on
		// the websites plan area. Skipped => no home copy, no domain creation.
		if plan.Websites {
			// JAB-28 follow-up: DNS import moved to AFTER ImportDomains (below) so the
			// bootstrap zone that domain.create renders can't clobber the imported
			// source records (QA saw dns: zones=2 records=28 in the manifest but only
			// bootstrap records in PowerDNS).

			// DA flow (2026-05-14 rework): backup tarball intentionally
			// EXCLUDES the home tree. domains-paths.txt manifest inside
			// the tar lists one source-side docroot per domain. Dispatch
			// agent.migration.rsync_remote_home once per row — pull
			// straight from source over SSH instead of tar middleware.
			// Survives transient failures (rsync resumes) + skips files
			// already on dest.
			// Source-of-truth for the per-domain (dom, src-path) list:
			//   - DA:         cpmove-<user>/domains-paths.txt
			//                 (absolute source paths, written by BackupUser)
			//   - cpanel/WHM: cpmove-<user>/userdata/<dom> YAMLs
			//                 (documentroot line; absolute on source)
			type rsyncPair struct{ Dom, SrcPath string }
			var rsyncRows []rsyncPair
			switch job.SourceKind {
			case models.MigrationSourceDirectAdmin, models.MigrationSourcePlesk, models.MigrationSourceCloudPanel, models.MigrationSourceCyberPanel, models.MigrationSourceVirtualmin:
				manifest := filepath.Join(p.parsed.ExtractDir, "cpmove-"+p.parsed.SourceUser, "domains-paths.txt")
				if raw, rerr := os.ReadFile(manifest); rerr == nil {
					for _, line := range strings.Split(string(raw), "\n") {
						line = strings.TrimSpace(line)
						if line == "" {
							continue
						}
						parts := strings.SplitN(line, "\t", 2)
						if len(parts) == 2 {
							rsyncRows = append(rsyncRows, rsyncPair{Dom: parts[0], SrcPath: parts[1]})
						}
					}
				}
			case models.MigrationSourceCpanel, models.MigrationSourceWHMpkgacct:
				// The remote-rsync home pull below requires an SSH source
				// (host + per-job secret env). It belongs ONLY to the
				// online `jabali migrate pull-source` flow. An OFFLINE
				// restore (`jabali migrate restore` / tarball upload) has
				// job.SourceHost == "" and ships the home tree INSIDE the
				// cpmove (cpmove-<user>/homedir/). For offline, leave
				// rsyncRows empty so daHomeHandled stays false and the
				// local ImportHomeSplit/ImportHome (tarball copy) runs —
				// without this gate offline restores called
				// migration.rsync_remote_home with an empty host →
				// invalid_argument → home bytes=0 (silent: job still
				// marked done). DA is intentionally remote-only (its
				// tarball excludes the home tree) and not gated here.
				if job.SourceHost == "" {
					break
				}
				// The JAB-45 guard below scopes docroots to /home/<parsed
				// SourceUser>, read from the pulled tarball. Pin it to the
				// account the operator picked before any rsync dials the source.
				if p.parsed.SourceUser != job.SourceUser {
					p.criticals = append(p.criticals, fmt.Sprintf(
						"security: tarball account %q does not match the job's source account %q — home rsync refused",
						p.parsed.SourceUser, job.SourceUser))
					break
				}
				// Addon sites come back keyed by their addon domain, not the
				// backing subdomain their userdata file is named after.
				for _, s := range cpanel.UserdataSiteDocroots(p.parsed) {
					rsyncRows = append(rsyncRows, rsyncPair{Dom: s.Domain, SrcPath: s.DocRoot})
				}
			}
			daHomeHandled := false
			if len(rsyncRows) > 0 {
				// JAB-45: the remote source paths must live under the SOURCE ACCOUNT
				// home (/home/<SourceUser>/), not just /home/. A tampered manifest
				// pointing a docroot at /home/victim/... would otherwise copy another
				// source tenant's files (the SSH session is root/admin). Reject rows
				// outside the account root (clean path, no traversal) as a security
				// critical — the job degrades rather than silently copying.
				if job.SourceKind == models.MigrationSourcePlesk {
					// SECURITY (cross-tenant), airtight: Plesk has NO
					// per-subscription filesystem root (each domain is its
					// own /var/www/vhosts/<domain>/), so we allowlist ONLY
					// the docroots of the domains this subscription owns per
					// the SOURCE's psa DB — queried fresh here, never trusting
					// the staged manifest. FAIL CLOSED: if the source can't be
					// verified, refuse every home rsync rather than risk
					// copying another source tenant's files (SSH is root).
					allowed, aerr := pleskAuthorizedDocroots(ctx, job, sharedDB)
					if aerr != nil {
						p.criticals = append(p.criticals, fmt.Sprintf(
							"security: could not verify Plesk subscription domains from source psa (%v) — home rsync refused (fail-closed)", aerr))
						rsyncRows = nil
					} else {
						kept := rsyncRows[:0]
						for _, r := range rsyncRows {
							cl := filepath.Clean(r.SrcPath)
							ok := false
							for a := range allowed {
								if cl == a || strings.HasPrefix(cl, a+"/") {
									ok = true
									break
								}
							}
							if ok {
								kept = append(kept, r)
							} else {
								p.criticals = append(p.criticals, fmt.Sprintf(
									"security: rsync source %q for domain %q is not an authoritative docroot of subscription %q — refused",
									r.SrcPath, r.Dom, job.SourceUser))
							}
						}
						rsyncRows = kept
					}
				} else if p.parsed.SourceUser != "" {
					srcRoot := "/home/" + p.parsed.SourceUser
					kept := rsyncRows[:0]
					for _, r := range rsyncRows {
						cl := filepath.Clean(r.SrcPath)
						if cl == srcRoot || strings.HasPrefix(cl, srcRoot+"/") {
							kept = append(kept, r)
						} else {
							p.criticals = append(p.criticals, fmt.Sprintf(
								"security: rsync source %q for domain %q is outside the source account %s — refused",
								r.SrcPath, r.Dom, srcRoot))
						}
					}
					rsyncRows = kept
				}
			}
			if len(rsyncRows) > 0 {
				secretPath := fmt.Sprintf("/etc/jabali-panel/migration-secrets/%s.env", job.ID)
				// JAB-52: reuse the operator's pull-source SSH login instead of
				// hardcoding root. migrationSSHUser resolves it per source kind —
				// cPanel/DA use SourceUser (the SSH login), HestiaCP forces root
				// since its accounts have no SSH shell (GH #327). Legacy jobs with
				// no source_user fall back to root with a warning.
				remoteSSHUser := migrationSSHUser(job)
				if job.SourceUser == "" {
					warnings = append(warnings, "home_rsync_remote: job has no source_user — defaulting to root")
				}
				totalBytes := int64(0)
				domCount := 0
				// GH #746: Plesk docroots live under /var/www/vhosts, not
				// /home/<account>, so the agent's JAB-45 /home/<src_account>
				// guard refused every Plesk file rsync. Tell the agent the
				// allowed source root; the panel already scoped each SrcPath to
				// the subscription's real docroots (pleskAuthorizedDocroots).
				// Empty for other kinds → agent keeps the /home/<src_account>
				// guard.
				srcRootOverride := ""
				if job.SourceKind == models.MigrationSourcePlesk {
					srcRootOverride = "/var/www/vhosts"
				}
				srcPaths := make([]string, len(rsyncRows))
				for i, r := range rsyncRows {
					srcPaths[i] = r.SrcPath
				}
				nested := nestedDocrootExcludes(srcPaths)
				for i, r := range rsyncRows {
					destPath := filepath.Join("/home", p.targetUsername, "domains", r.Dom, "public_html")
					rawResp, rerr := restoreAgent.Call(ctx, "migration.rsync_remote_home", map[string]any{
						"port":   srcSSHPort(job),
						"job_id": job.ID,
						// src_account scopes the agent-side rsync to
						// /home/<account> (JAB-45). The agent REQUIRES it; the
						// call previously omitted it, so every DA-family home
						// rsync (DA/CloudPanel/CyberPanel) failed with
						// "src_account required" (found in the live CloudPanel
						// E2E). The source home is /home/<SourceUser> for these
						// sources (CyberPanel's SourceUser is its dotted domain,
						// which the agent now accepts).
						"src_account":       p.parsed.SourceUser,
						"host":              job.SourceHost,
						"ssh_user":          remoteSSHUser,
						"secret_path":       secretPath,
						"expected_host_key": job.ExpectedHostKey,
						"src_path":          r.SrcPath,
						"src_root":          srcRootOverride,
						"dest_path":         destPath,
						"dest_user":         p.targetUsername,
						// A docroot nested in this one (a cPanel addon domain
						// in public_html/<addon>) is copied to its own
						// docroot, so not a second time inside this one.
						"excludes": nested[i],
					})
					if rerr != nil {
						warnings = append(warnings, fmt.Sprintf("home_rsync_remote: %s: %v", r.Dom, rerr))
						continue
					}
					var rs struct {
						BytesCopied int64 `json:"bytes_copied"`
						Files       int64 `json:"files"`
					}
					_ = json.Unmarshal(rawResp, &rs)
					if note := rsyncPartialNote("home_rsync_remote: "+r.Dom, rawResp); note != "" {
						warnings = append(warnings, note)
					}
					totalBytes += rs.BytesCopied
					domCount++
				}
				bytes += totalBytes
				warnings = append(warnings, fmt.Sprintf("home: bytes=%d domains=%d (direct-rsync source→dest, no tar middleware)", totalBytes, domCount))

				// GH #429 follow-up: a Plesk subscription keeps real data
				// OUTSIDE its docroots under its one vhost dir (private/,
				// app storage, scripts). One extra rsync copies the vhost
				// root into ~/plesk-files/, EXCLUDING every docroot already
				// rsynced per-domain plus Plesk system dirs. The source path
				// is DERIVED from the job's validated subscription name —
				// never read from the staged manifest — and the agent's
				// /var/www/vhosts src_root guard still applies, so a
				// tampered manifest cannot widen this copy (excludes can
				// only shrink it).
				if job.SourceKind == models.MigrationSourcePlesk && plesk.ValidSubscription(job.SourceUser) {
					vhostRoot := "/var/www/vhosts/" + job.SourceUser
					docroots := make([]string, 0, len(rsyncRows))
					for _, r := range rsyncRows {
						docroots = append(docroots, r.SrcPath)
					}
					excludes := pleskExtraExcludes(vhostRoot, docroots)
					extraDest := filepath.Join("/home", p.targetUsername, "plesk-files")
					rawResp, rerr := restoreAgent.Call(ctx, "migration.rsync_remote_home", map[string]any{
						"port":              srcSSHPort(job),
						"job_id":            job.ID,
						"src_account":       p.parsed.SourceUser,
						"host":              job.SourceHost,
						"ssh_user":          remoteSSHUser,
						"secret_path":       secretPath,
						"expected_host_key": job.ExpectedHostKey,
						"src_path":          vhostRoot,
						"src_root":          srcRootOverride,
						"dest_path":         extraDest,
						"dest_user":         p.targetUsername,
						"excludes":          excludes,
					})
					if rerr != nil {
						warnings = append(warnings, fmt.Sprintf("plesk_extra_files: %v", rerr))
					} else {
						var rs struct {
							BytesCopied int64 `json:"bytes_copied"`
						}
						_ = json.Unmarshal(rawResp, &rs)
						bytes += rs.BytesCopied
						warnings = append(warnings, fmt.Sprintf(
							"plesk_extra_files: bytes=%d dest=~/plesk-files (non-docroot subscription files; excluded %d docroots + %d system dirs)",
							rs.BytesCopied, len(excludes)-len(pleskSystemExcludes), len(pleskSystemExcludes)))
						if note := rsyncPartialNote("plesk_extra_files", rawResp); note != "" {
							warnings = append(warnings, note)
						}
					}
				}
				daHomeHandled = true
			}

			// M35.8 P7: per-domain rsync split. cpanel ships all sites
			// under <homedir>/public_html/(<addon>/) flat layout; jabali
			// uses /home/<user>/domains/<dom>/public_html/. ImportHomeSplit
			// reads per-domain documentroot from cpmove userdata YAML and
			// dispatches one rsync per docroot, then a final pass for the
			// rest of the homedir (mail/ etc/ application_backups/) minus
			// public_html. Falls back to the legacy whole-homedir rsync
			// when no userdata YAML is present.
			if !daHomeHandled && p.nativeHome {
				// A DirectAdmin user backup: each docroot without --delete (a
				// resumed job keeps what the site wrote since), then the rest of
				// the home, like the cPanel split below.
				nhRes, err := directadmin.ImportNativeHome(ctx, restoreAgent, p.parsed, job.ID, p.targetUsername)
				if err != nil {
					return bytes, warnings, fmt.Errorf("home: %w", err)
				}
				bytes += nhRes.BytesCopied
				warnings = append(warnings, fmt.Sprintf("home: bytes=%d files=%d domains=%d (per-domain docroots, then the rest of the home)", nhRes.BytesCopied, nhRes.Files, nhRes.DomainsCopied))
				warnings = append(warnings, nhRes.Skipped...)
			} else if !daHomeHandled && job.SourceKind == models.MigrationSourceHestia {
				// JAB-26: Hestia web content must land in the configured docroot
				// /home/<user>/web/<dom>/public_html, not /home/<user>/<dom> via the
				// legacy full-homedir rsync. Per-domain copy into DocRoots.
				hhRes, err := cpanel.ImportHomeHestia(ctx, restoreAgent, p.parsed, job.ID, p.targetUsername)
				if err != nil {
					return bytes, warnings, fmt.Errorf("home_hestia: %w", err)
				}
				bytes += hhRes.BytesCopied
				warnings = append(warnings, fmt.Sprintf("home: bytes=%d files=%d domains=%d (hestia per-domain docroot)", hhRes.BytesCopied, hhRes.Files, hhRes.DomainsCopied))
				warnings = append(warnings, hhRes.Skipped...)
			} else if !daHomeHandled {
				hsRes, err := cpanel.ImportHomeSplit(ctx, restoreAgent, p.parsed, job.ID, p.targetUsername)
				if err != nil {
					return bytes, warnings, fmt.Errorf("home_split: %w", err)
				}
				if homeSplitNeedsLegacyFallback(hsRes) {
					homeRes, err := cpanel.ImportHome(ctx, restoreAgent, p.parsed, job.ID, p.targetUsername)
					if err != nil {
						return bytes, warnings, fmt.Errorf("home: %w", err)
					}
					bytes += homeRes.BytesCopied
					warnings = append(warnings, fmt.Sprintf("home: bytes=%d files=%d (legacy full-homedir mode)", homeRes.BytesCopied, homeRes.Files))
					warnings = append(warnings, homeRes.Skipped...)
					warnings = append(warnings, hsRes.Skipped...)
				} else {
					bytes += hsRes.BytesCopied
					warnings = append(warnings, fmt.Sprintf("home: bytes=%d files=%d domains=%d (per-domain split)", hsRes.BytesCopied, hsRes.Files, hsRes.DomainsCopied))
					warnings = append(warnings, hsRes.Skipped...)
				}
			}

			// Shuki 11-28: a domain whose public DNS or MX is not the source
			// server's keeps it there — DNS hosted elsewhere / mail "custom".
			hosting := &cpanel.SourceHosting{ImportsDNS: plan.DNS}
			if s, serr := repository.NewServerSettingsRepository(sharedDB).Get(ctx); serr == nil && s != nil {
				hosting.ServerNS = []string{s.NS1Name, s.NS2Name}
				hosting.ServerIPs = []string{s.PublicIPv4, s.PublicIPv6}
			}
			domainsRes, err := cpanel.ImportDomainsWith(ctx, domainsRepo, restoreAgent, p.parsed, p.targetUserID, p.targetUsername, hosting, importDomainGuards(sharedDB))
			if err != nil {
				return bytes, warnings, fmt.Errorf("domains: %w", err)
			}
			warnings = append(warnings, fmt.Sprintf("domains: created=%d email_enabled=%d", domainsRes.Created, domainsRes.EmailEnabled))
			// JAB-214: a domain that FAILED to create is not a skip. Everything
			// downstream cascades off it — no DNS zone, mailbox rows report
			// "domain not found in panel", email never enabled — and the run
			// used to exit 0 with a green summary while the site was
			// unreachable and mail unroutable. Promote to criticals so the run
			// is marked DEGRADED and exits non-zero unless --allow-degraded.
			for _, f := range domainsRes.Failed {
				p.criticals = append(p.criticals, "domain create failed: "+f)
			}
			warnings = append(warnings, domainsRes.Skipped...)
			if job.SourceKind == models.MigrationSourceVirtualmin {
				warnings = append(warnings, virtualminImportAliases(ctx, newVirtualminAliasDeps(sharedDB), p.parsed, p.targetUserID)...)
			}
		} else {
			warnings = append(warnings, "websites: skipped (websites disabled in plan) — no home/docroot or domain import")
		}

		// JAB-28 follow-up: import source DNS records AFTER domain create so they
		// overlay the bootstrapped zone instead of being clobbered by it. Apex
		// NS + apex A/AAAA are filtered in ImportDNS (jabali owns the apex).
		if plan.DNS {
			// #327: pass this server's public IPv4 so ImportDNS can repoint any
			// record that pointed at the source box (mail A, custom subdomains).
			var serverIPv4 string
			var dnsTTL int
			if s, serr := repository.NewServerSettingsRepository(sharedDB).Get(ctx); serr == nil && s != nil {
				serverIPv4 = s.PublicIPv4
				dnsTTL = models.EffectiveDNSTTL(s) // GH #527: normalize migrated TTLs
			}
			dnsRes, derr := cpanel.ImportDNS(ctx, dnsZonesRepo, dnsRecordsRepo, domainsRepo, p.targetUserID, p.parsed, serverIPv4, dnsTTL)
			if derr != nil {
				return bytes, warnings, fmt.Errorf("dns: %w", derr)
			}
			warnings = append(warnings, fmt.Sprintf("dns: zones=%d records=%d", dnsRes.Zones, dnsRes.Records))
			warnings = append(warnings, dnsRes.Skipped...)
		} else {
			warnings = append(warnings, "dns: skipped per migration plan")
		}

		// Cron import runs HERE — after ImportHomeSplit rsynced the
		// docroots + ImportDomains created the domains — so the curl→php
		// self-target rewrite can resolve URL paths to real .php files
		// that exist on the dest disk (rewrite rule 5 "must exist").
		if plan.Cron {
			cronRes, err := cpanel.ImportCron(ctx, cronRepo, p.parsed, p.targetUserID, p.targetUsername)
			if err != nil {
				return bytes, warnings, fmt.Errorf("cron: %w", err)
			}
			warnings = append(warnings, fmt.Sprintf("cron: created=%d", cronRes.Created))
			warnings = append(warnings, cronRes.Skipped...)
		} else {
			warnings = append(warnings, "cron: skipped per migration plan")
		}

		// CyberPanel mail: Maildirs live at /home/vmail/<domain>/<local>/Maildir,
		// OUTSIDE the account home, so they aren't in the cpmove tarball. rsync
		// each one (manifested in mail-paths.txt) into the target's home mail
		// tree via the shared rsync_remote_home: src_account=vmail scopes the
		// source to /home/vmail, dest is /home/<target>/mail/<domain>/<local>.
		// The agent copies <Maildir>/ CONTENTS (trailing slash), so cur/new/tmp
		// land directly under <local>/ — exactly the layout ImportMailboxes
		// walks. Point MailRoot there so the generic import below picks it up.
		// JAB-152: Plesk has the SAME shape as CyberPanel here — Maildirs live
		// outside the account home (/var/qmail/mailnames/<domain>/<local>/
		// Maildir) and the Plesk tarball is metadata-only by design, so
		// ImportMailboxes below finds nothing to walk. The live E2E against a
		// Plesk Obsidian 18.0.79 box migrated files and databases correctly and
		// silently moved ZERO of 3 mailboxes, reporting the job done. Reuse the
		// same rsync-then-point-MailRoot approach; the source paths differ, and
		// for Plesk they are verified against the source psa DB rather than the
		// staged manifest.
		if plan.Mailboxes && job.SourceKind == models.MigrationSourcePlesk && job.SourceHost != "" {
			mailManifest := filepath.Join(p.parsed.ExtractDir, "cpmove-"+plesk.Slug(job.SourceUser), "mail-paths.txt")
			raw, rerr := os.ReadFile(mailManifest)
			if rerr != nil {
				warnings = append(warnings, "mail_rsync: no mail-paths.txt in the Plesk tarball — no mailboxes to migrate")
			} else if allowed, aerr := pleskAuthorizedMaildirs(ctx, job, sharedDB); aerr != nil {
				// FAIL CLOSED, and loudly: silently skipping mail is exactly the
				// failure this fix exists to remove.
				p.criticals = append(p.criticals, fmt.Sprintf(
					"security: could not verify Plesk mailboxes from source psa (%v) — mail rsync refused (fail-closed)", aerr))
			} else {
				secretPath := fmt.Sprintf("/etc/jabali-panel/migration-secrets/%s.env", job.ID)
				remoteSSHUser := migrationSSHUser(job)
				destMailRoot := filepath.Join("/home", p.targetUsername, "mail")
				mboxCount := 0
				for _, line := range strings.Split(string(raw), "\n") {
					parts := strings.SplitN(strings.TrimSpace(line), "\t", 2)
					if len(parts) != 2 {
						continue
					}
					addr, srcMaildir := strings.TrimSpace(parts[0]), filepath.Clean(strings.TrimSpace(parts[1]))
					at := strings.LastIndex(addr, "@")
					if at < 1 {
						continue
					}
					// The manifest may name a path; only the SOURCE decides
					// which paths are ours.
					if want, ok := allowed[addr]; !ok || want != srcMaildir {
						p.criticals = append(p.criticals, fmt.Sprintf(
							"security: mail source %q for %q is not an authoritative Maildir of subscription %q — refused",
							srcMaildir, addr, job.SourceUser))
						continue
					}
					local, mdom := addr[:at], addr[at+1:]
					mrRaw, mrErr := restoreAgent.Call(ctx, "migration.rsync_remote_home", map[string]any{
						"port":              srcSSHPort(job),
						"job_id":            job.ID,
						"src_account":       p.parsed.SourceUser,
						"src_root":          "/var/qmail/mailnames",
						"host":              job.SourceHost,
						"ssh_user":          remoteSSHUser,
						"secret_path":       secretPath,
						"expected_host_key": job.ExpectedHostKey,
						"src_path":          srcMaildir,
						"dest_path":         filepath.Join(destMailRoot, mdom, local),
						"dest_user":         p.targetUsername,
					})
					if mrErr != nil {
						warnings = append(warnings, fmt.Sprintf("mail_rsync: %s: %v", addr, mrErr))
						continue
					}
					if note := rsyncPartialNote("mail_rsync: "+addr, mrRaw); note != "" {
						warnings = append(warnings, note)
					}
					mboxCount++
				}
				if mboxCount > 0 {
					p.parsed.MailRoot = destMailRoot
					warnings = append(warnings, fmt.Sprintf("mail: rsynced %d maildir(s) -> %s (Plesk /var/qmail/mailnames)", mboxCount, destMailRoot))
				}
			}
		}

		if plan.Mailboxes && job.SourceKind == models.MigrationSourceCyberPanel && job.SourceHost != "" {
			mailManifest := filepath.Join(p.parsed.ExtractDir, "cpmove-"+p.parsed.SourceUser, "mail-paths.txt")
			if raw, rerr := os.ReadFile(mailManifest); rerr == nil {
				secretPath := fmt.Sprintf("/etc/jabali-panel/migration-secrets/%s.env", job.ID)
				remoteSSHUser := migrationSSHUser(job) // root for CyberPanel
				destMailRoot := filepath.Join("/home", p.targetUsername, "mail")
				mboxCount := 0
				for _, line := range strings.Split(string(raw), "\n") {
					line = strings.TrimSpace(line)
					if line == "" {
						continue
					}
					parts := strings.SplitN(line, "\t", 2)
					if len(parts) != 2 {
						continue
					}
					addr, srcMaildir := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
					at := strings.LastIndex(addr, "@")
					if at < 1 {
						continue
					}
					// SECURITY: only a source Maildir under /home/vmail/ — a
					// tampered manifest must not rsync an arbitrary source path
					// (the SSH login is root). The agent re-checks via
					// src_account=vmail; this is defence in depth.
					if !strings.HasPrefix(filepath.Clean(srcMaildir), "/home/vmail/") {
						warnings = append(warnings, fmt.Sprintf("mail_rsync: %s: source %q not under /home/vmail — refused", addr, srcMaildir))
						continue
					}
					local, mdom := addr[:at], addr[at+1:]
					destPath := filepath.Join(destMailRoot, mdom, local)
					mrRaw, mrErr := restoreAgent.Call(ctx, "migration.rsync_remote_home", map[string]any{
						"port":              srcSSHPort(job),
						"job_id":            job.ID,
						"src_account":       "vmail",
						"host":              job.SourceHost,
						"ssh_user":          remoteSSHUser,
						"secret_path":       secretPath,
						"expected_host_key": job.ExpectedHostKey,
						"src_path":          srcMaildir,
						"dest_path":         destPath,
						"dest_user":         p.targetUsername,
					})
					if mrErr != nil {
						warnings = append(warnings, fmt.Sprintf("mail_rsync: %s: %v", addr, mrErr))
						continue
					}
					if note := rsyncPartialNote("mail_rsync: "+addr, mrRaw); note != "" {
						warnings = append(warnings, note)
					}
					mboxCount++
				}
				if mboxCount > 0 {
					p.parsed.MailRoot = destMailRoot
					warnings = append(warnings, fmt.Sprintf("mail: rsynced %d maildir(s) -> %s (CyberPanel /home/vmail)", mboxCount, destMailRoot))
				}
			}
		}

		if job.SourceKind == models.MigrationSourceVirtualmin {
			if virtualminMailStage(ctx, p, job, plan.Mailboxes && job.SourceHost != "", preserve.Credentials, restoreAgent, &warnings) {
				defer func() { _ = dropMailShadow(p.parsed) }()
			}
		}

		// The cPanel/WHM SSH pull's ~/mail copy ran before the domains (above).
		if plan.Mailboxes {
			// The same pull leaves out <home>/etc/<domain>/shadow, so every
			// mailbox got a new password even with --preserve-source-state.
			// Copy just those files; the import reads them and they are
			// removed as soon as it is over (dropMailShadow, deferred as a
			// backstop).
			if cpanelMailCrit == "" {
				shadowDir, unreadable, shadowLines, notCopied := cpanelPullMailShadow(ctx, restoreAgent.Call, job, p.parsed.SourceUser, preserve.Credentials)
				warnings = append(warnings, shadowLines...)
				p.parsed.MailShadowUnreadable = unreadable
				p.parsed.MailShadowNotCopied = notCopied
				if shadowDir != "" {
					p.parsed.MailShadowDir = shadowDir
					defer func() { _ = dropMailShadow(p.parsed) }()
				}
			}
		}

		if plan.Mailboxes {
			mailRes, err := cpanel.ImportMailboxes(ctx, p.parsed, restoreAgent, job.ID, mbRepo, domainsRepo, preserve.Credentials, p.targetUsername, p.targetUserID)
			if line := dropMailShadow(p.parsed); line != "" {
				warnings = append(warnings, line)
			}
			if err != nil {
				return bytes, warnings, fmt.Errorf("mailboxes: %w", err)
			}
			warnings = append(warnings, fmt.Sprintf(
				"mailboxes: count=%d messages_found=%d messages_pushed=%d bytes_pushed=%d",
				mailRes.MailboxesCreated, mailRes.MessagesFound, mailRes.MessagesPushed, mailRes.BytesPushed))
			warnings = append(warnings, mailRes.Skipped...)
			// JAB-31: messages found but none pushed means the mailbox import hit
			// an error (e.g. a JMAP failure) — core failure, not a warning.
			if mailFoundNonePushed(mailRes.MessagesFound, mailRes.MessagesPushed) {
				p.criticals = append(p.criticals, fmt.Sprintf(
					"mailboxes: %d message(s) found but 0 pushed", mailRes.MessagesFound))
			}
		} else {
			warnings = append(warnings, "mailboxes: skipped per migration plan")
		}

		// M35.8 P3: per-domain custom SSL certs from apache_tls/.
		if plan.SSL {
			sslRes, err := cpanel.ImportSSL(ctx, cpanel.SSLImport{
				Agent:    restoreAgent,
				Domains:  domainsRepo,
				Certs:    sslCertsRepo,
				UserID:   p.targetUserID,
				Preserve: preserve.SSL,
				Now:      time.Now,
			}, p.parsed)
			if err != nil {
				return bytes, warnings, fmt.Errorf("ssl: %w", err)
			}
			warnings = append(warnings, fmt.Sprintf("ssl: installed=%d", sslRes.Installed))
			warnings = append(warnings, sslRes.Skipped...)
		} else {
			warnings = append(warnings, "ssl: skipped per migration plan")
		}

		// M35.8 P2+P5: catch-all + subdomains + forwarders restore.
		// M35.8 P8: rewrite WP/Drupal/Joomla/Magento config files
		// with the new (db_name, db_user, db_pass) triples just
		// created. ImportDatabases captured them in dbsRes.Credentials;
		// the rewriter reads each per-domain docroot under
		// /home/<u>/domains/<dom>/public_html and splices values in.
		// Best-effort: missing app config = silent skip.
		// JAB-32: pass the resolved per-domain docroots so the scanner finds
		// Hestia's web/<dom>/public_html (and any non-default cPanel layout),
		// not just the hardcoded /home/<user>/domains tree.
		appDocroots := make([]string, 0, len(p.parsed.DocRoots))
		for _, dr := range p.parsed.DocRoots {
			appDocroots = append(appDocroots, dr)
		}
		appRoots := appConfigRoots(appDocroots, p.parsed)
		if plan.Websites {
			appRes, aerr := cpanel.ImportAppConfigs(ctx, restoreAgent, p.targetUserID, p.targetUsername, dbsRes.Credentials, appRoots)
			if aerr != nil {
				warnings = append(warnings, fmt.Sprintf("appconfigs: %v", aerr))
			} else {
				warnings = append(warnings, fmt.Sprintf(
					"appconfigs: wordpress=%d joomla=%d drupal=%d magento=%d itflow=%d caches_cleared=%d php_ini_fixed=%d",
					appRes.WordPress, appRes.Joomla, appRes.Drupal, appRes.Magento, appRes.ITFlow, appRes.CachesCleared, appRes.PhpIniFixed))
				warnings = append(warnings, appRes.Skipped...)
			}
		} else {
			warnings = append(warnings, "appconfigs: skipped (websites disabled in plan)")
		}

		// JAB-223: a leftover index.html in a WordPress docroot shadows
		// index.php under `index index.html index.php;` and the site serves a
		// parked page at HTTP 200. Run this even when ImportAppConfigs was
		// skipped for want of credentials — the shadow does not care whether
		// the database was re-credentialed.
		if plan.Websites {
			shadowRes := cpanel.QuarantineShadowingIndexHTML(ctx, restoreAgent, p.targetUserID, p.targetUsername, appRoots)
			warnings = append(warnings, fmt.Sprintf(
				"index_shadow: quarantined=%d flagged=%d",
				len(shadowRes.Quarantined), len(shadowRes.Flagged)))
			warnings = append(warnings, shadowRes.Quarantined...)
			warnings = append(warnings, shadowRes.Flagged...)
			warnings = append(warnings, shadowRes.Skipped...)
		}

		// JAB-229: re-apply setgid + group www-data across every restored
		// docroot, AFTER the files are on disk.
		//
		// jabali's isolation model relies on docroots being setgid www-data so
		// that anything the tenant's PHP-FPM worker creates inherits group
		// www-data — nginx serves as www-data and must be able to traverse it.
		// The rsync'd tree arrives with the SOURCE's ownership and no setgid on
		// the subtree, and the pipeline's own fix_perms stage cannot help: it
		// runs BEFORE restore, and has no registered callback for cPanel at all
		// ("a no-op for cPanel").
		//
		// The damage is delayed, which is what makes it expensive. Existing
		// directories were chgrp'd by the restore, so the site looks fine. The
		// first directory WordPress creates on its own — a new uploads/YYYY/MM
		// on the 1st of the month, a plugin cache dir — inherits the tenant's
		// primary group instead, and with the FPM umask (027) comes out
		// drwxr-x--- <user>:<user>. nginx cannot traverse it, so new uploads
		// 404 as blank thumbnails while old media still serves. A fleet sweep
		// found every migrated account affected, each waiting on its own month
		// rollover.
		if plan.Websites && len(appDocroots) > 0 {
			if gid, gerr := wwwDataGid(); gerr != nil {
				warnings = append(warnings, fmt.Sprintf("docroot_perms: resolve www-data gid: %v", gerr))
			} else {
				fixed, failed := 0, 0
				for _, dr := range appDocroots {
					home := userHomeOf(dr)
					if dr == "" || home == "" {
						continue
					}
					if err := fsperm.RepairDocrootGroup(home, dr, gid); err != nil {
						failed++
						warnings = append(warnings, fmt.Sprintf("docroot_perms_skip:%s:%v", dr, err))
						continue
					}
					fixed++
				}
				warnings = append(warnings, fmt.Sprintf("docroot_perms: setgid_www_data fixed=%d failed=%d", fixed, failed))
			}
		}

		extrasRes, err := cpanel.ImportExtrasWith(ctx, domainsRepo, mbRepo, fwdRepo, arRepo, filtersRepo, phpPoolsRepo, restoreAgent, p.parsed, p.targetUserID, p.targetUsername, preserve.MailRouting, importDomainGuards(sharedDB))
		if err != nil {
			return bytes, warnings, fmt.Errorf("extras: %w", err)
		}
		warnings = append(warnings, fmt.Sprintf(
			"extras: catchalls=%d subdomains=%d/%d forwarders=%d forwarders_orphan=%d autoresponders=%d autoresponders_orphan=%d filters=%d php_pools=%d php_domains_bound=%d php_version=%s ftp_accounts=%d dkim_keys=%d",
			extrasRes.CatchallsSet, extrasRes.SubdomainsCreated, extrasRes.SubdomainsDetected,
			extrasRes.ForwardersCreated, extrasRes.ForwardersOrphaned,
			extrasRes.AutorespondersCreated, extrasRes.AutorespondersOrphaned,
			extrasRes.FiltersImported,
			extrasRes.PHPPoolsCreated, extrasRes.PHPDomainsBound,
			extrasRes.PHPVersionApplied+" php_versions_detected="+extrasRes.PHPVersionsDetected,
			extrasRes.FTPAccountsObserved,
			extrasRes.DKIMKeysPreserved))
		warnings = append(warnings, extrasRes.Skipped...)

		// DA forwarder import — walks etc/<dom>/aliases staged by
		// BackupUser + inserts standalone EmailForwarder rows
		// (MailboxID=NULL). Stalwart push deferred to a domain-scoped
		// reconciler phase.
		if job.SourceKind == models.MigrationSourceDirectAdmin {
			fwdRes, ferr := directadmin.ImportForwarders(ctx, fwdRepo, domainsRepo, p.parsed.ExtractDir, p.parsed.SourceUser, preserve.MailRouting)
			if ferr != nil {
				warnings = append(warnings, fmt.Sprintf("da_forwarders: %v", ferr))
			} else {
				warnings = append(warnings, fmt.Sprintf("da_forwarders: inserted=%d", fwdRes.Inserted))
				warnings = append(warnings, fwdRes.Skipped...)
			}
		}

		// Ensure the migrated user has a Kratos identity so they can log in.
		if kc != nil && usersRepo != nil {
			targetUser, uErr := usersRepo.FindByID(ctx, p.targetUserID)
			if uErr != nil {
				warnings = append(warnings, fmt.Sprintf("kratos: load user %s: %v", p.targetUserID, uErr))
			} else {
				status, newID, _ := rebuildOne(ctx, kc, usersRepo, targetUser, "168h")
				// Annotate the ambiguous statuses so the manifest reads
				// unambiguously. skipped_live is the COMMON + healthy
				// path on auto-create migrations: the user was just
				// minted with --target-password (its Kratos identity +
				// password already set), so this "ensure identity"
				// rebuild correctly finds it live and does nothing. It
				// does NOT mean a password step was skipped — login
				// works with the password from user creation.
				note := ""
				switch string(status) {
				case "skipped_live":
					note = " (identity already live — login works; password was set at user creation, no rebuild needed)"
				case "ok":
					note = " (identity rebuilt — recovery link issued)"
				case "probe_failed", "create_failed", "link_failed", "recovery_missing":
					note = " (NEEDS ATTENTION — see status; user may not be able to log in)"
				}
				warnings = append(warnings, fmt.Sprintf("kratos: status=%s new_id=%s%s", status, newID, note))
			}
		}

		// Post-migration WP/site health probe. The vhosts are live
		// (ImportDomains rendered them synchronously); the per-user FPM
		// pool converges just after, so the agent retries 502/503. A
		// migrated app that crashes on jabali (e.g. WP fatal on malformed
		// option data that survived on the source via an object cache)
		// shows up here as a 500 — caught at migration time, in the
		// report, instead of from the customer. Best-effort: never fails
		// the migration.
		if len(p.parsed.DomainNames) > 0 {
			probeCtx, probeCancel := context.WithTimeout(ctx, 5*time.Minute)
			if raw, perr := restoreAgent.Call(probeCtx, "migration.http_probe", map[string]any{
				"domains": p.parsed.DomainNames,
			}); perr != nil {
				warnings = append(warnings, fmt.Sprintf("health_probe: %v", perr))
			} else {
				var pr struct {
					Results []struct {
						Domain string `json:"domain"`
						Status int    `json:"status"`
						OK     bool   `json:"ok"`
						Note   string `json:"note"`
					} `json:"results"`
				}
				_ = json.Unmarshal(raw, &pr)
				okCount := 0
				serverErrCount := 0
				for _, r := range pr.Results {
					if r.Status >= 500 {
						serverErrCount++
					}
					if r.OK {
						okCount++
						continue
					}
					warnings = append(warnings, fmt.Sprintf(
						"health_probe: ⚠ %s returned %d%s",
						r.Domain, r.Status,
						func() string {
							if r.Note != "" {
								return " — " + r.Note
							}
							return ""
						}()))
				}
				warnings = append(warnings, fmt.Sprintf("health_probe: %d/%d domains healthy", okCount, len(pr.Results)))
				// JAB-31: 0 healthy domains after a restore that probed some means
				// the account isn't serving — core failure, not a warning.
				// JAB-40: ANY domain not serving after a restore is a core problem
				// — 1/2 must not read as a clean `done`. The probe already retries
				// JAB-42: ONLY a 5xx is a hard degrade — the app is serving but
				// crashing (e.g. Nextcloud missing a PHP driver), which is JAB-40's
				// real case. A `0`/connection-refused is almost always the reconciler
				// not having rebound nginx for the just-created domain yet (the site
				// answers 200 seconds later), so it stays a warning, NOT a degrade —
				// otherwise a perfectly healthy restore false-degrades on probe
				// timing. okCount<total without any 5xx = still `done`.
				if serverErrCount > 0 {
					p.criticals = append(p.criticals, fmt.Sprintf(
						"health: %d/%d domains returned 5xx (crashing app) after restore",
						serverErrCount, len(pr.Results)))
				}
			}
			probeCancel()
		}

		return bytes, warnings, nil
	}
}

// cpanelAnalyzeCallback runs the cPanel Discoverer against the
// source host using credentials at /etc/jabali-panel/migration-
// secrets/<job-id>.env (per ADR-0094 §"tracked risks"). Records
// the produced AccountManifest into migration_jobs.manifest_json
// so the validate + restore stages can read it back without a
// second SSH round-trip.
//
// Falls back to skip-with-warning when the secret file is absent —
// operator-driven workflow today often has the cpmove tarball
// already on disk + no need to re-run discovery. Restore stage
// works without analyze having succeeded.
// migrationSSHUser is the source SSH login for all remote stages (analyze, DA
// pivot, pull, home rsync) — the operator-supplied job.SourceUser (JAB-58/52),
// falling back to root for legacy jobs that never persisted one.
func migrationSSHUser(job *models.MigrationJob) string {
	if job == nil {
		return "root"
	}
	// HestiaCP has no per-account SSH shell, and its provisioning commands
	// (v-list-web-domains, v-backup-user, …) require a root login. Here
	// SourceUser is the account being migrated (e.g. "itflowapp"), NOT an SSH
	// login — dialing as it fails auth with "[none password]" (GH #327). The
	// discovery/pull paths already force root; the import's remote analyze
	// stage went through this helper and inherited the account, so the online
	// Hestia flow broke at `stage analyze: connect:` even though discovery
	// (which runs as root) succeeded.
	//
	// cPanel accounts DO have SSH shells (SourceUser == login), and DirectAdmin
	// pivots SourceUser to its admin login upstream, so only Hestia needs the
	// override.
	//
	// CloudPanel + CyberPanel are the same case as Hestia: SourceUser is the
	// site user / primary domain, NOT an SSH login with the privileges the
	// source read needs. Their discover + BackupUser read the panel's config DB
	// (CloudPanel db.sq3, CyberPanel MySQL) + run mysqldump + read /home — all
	// root-only. The pull path forces root (--ssh-user); the analyze stage went
	// through this helper and inherited the account, so the online flow failed
	// at `stage analyze: connect:` (verified end-to-end against a live CloudPanel
	// source) even though pull-source succeeded as root.
	//
	// Plesk (GH #746, found in a live .88 E2E) is the SAME case and was the one
	// panel left out of this switch: SourceUser is the subscription (a domain,
	// e.g. "demolab.test"), and the `plesk` CLI needs a root/admin login. The
	// pull forced root via --ssh-user, but the import's analyze inherited the
	// subscription and died at `stage analyze: connect: plesk.Connect … [none
	// publickey]` on a source where the account is not an SSH principal.
	//
	// WHM (whm_pkgacct) is the same case again. The wizard discovers accounts
	// with `whmapi1 listaccts` and the pull runs pkgacct, both over the
	// operator's WHM ROOT session (pull-source is kicked with ssh_user=root);
	// SourceUser is the picked cPanel account, not the login. Dialing the
	// account with root's credentials fails, and an account whose shell is
	// cPanel's noshell can never be an rsync login at all — so the analyze stage
	// and every docroot/mail rsync of a WHM job failed after a good pull.
	switch job.SourceKind {
	case models.MigrationSourceHestia,
		models.MigrationSourceCloudPanel,
		models.MigrationSourceCyberPanel,
		models.MigrationSourcePlesk,
		models.MigrationSourceWHMpkgacct,
		models.MigrationSourceVirtualmin:
		return "root"
	}
	if job.SourceUser != "" {
		return job.SourceUser
	}
	return "root"
}

// agentCallFunc is the one agent call the cPanel pull mail leg makes;
// (*agent.Client).Call satisfies it, and tests pass a recorder.
type agentCallFunc func(ctx context.Context, command string, params any) (json.RawMessage, error)

// cpanelPullMail copies the source account's ~/mail tree for a cPanel or WHM
// SSH pull into /home/<target>/mail and returns that path as the MailRoot for
// ImportMailboxes. The pull runs pkgacct --skiphomedir, which leaves the
// Maildirs out of the tarball, so without this leg the pull migrated no mail.
//
// It does nothing for other source kinds, and nothing for an offline restore
// (SourceHost == ""), whose full cpmove already carries homedir/mail. The
// agent's JAB-45 guard scopes the source path to /home/<srcUser>.
//
// A failed copy is returned as a critical, not a warning: it means every
// mailbox of the account is lost, which must not end as a clean "done".
//
// Returns the new MailRoot ("" when nothing was copied), lines for the run
// summary, and a critical message ("" when none).
func cpanelPullMail(ctx context.Context, call agentCallFunc, job *models.MigrationJob, srcUser, targetUser string) (string, []string, string) {
	if job == nil || job.SourceHost == "" {
		return "", nil, ""
	}
	if job.SourceKind != models.MigrationSourceCpanel && job.SourceKind != models.MigrationSourceWHMpkgacct {
		return "", nil, ""
	}
	if srcUser == "" || srcUser == "." || srcUser == ".." || strings.ContainsAny(srcUser, "/\x00") {
		return "", nil, fmt.Sprintf("mail_rsync: source account %q is not a valid cPanel user — ~/mail not copied, no mailboxes migrated", srcUser)
	}
	// srcUser is read from the pulled tarball; job.SourceUser is the account the
	// operator picked. They must agree before a root rsync reads /home/<srcUser>.
	if srcUser != job.SourceUser {
		return "", nil, fmt.Sprintf("security: tarball account %q does not match the job's source account %q — ~/mail not copied, no mailboxes migrated", srcUser, job.SourceUser)
	}
	src := "/home/" + srcUser + "/mail"
	dest := filepath.Join("/home", targetUser, "mail")
	raw, err := call(ctx, "migration.rsync_remote_home", map[string]any{
		"port":              srcSSHPort(job),
		"job_id":            job.ID,
		"src_account":       srcUser,
		"host":              job.SourceHost,
		"ssh_user":          migrationSSHUser(job),
		"secret_path":       fmt.Sprintf("/etc/jabali-panel/migration-secrets/%s.env", job.ID),
		"expected_host_key": job.ExpectedHostKey,
		"src_path":          src,
		"dest_path":         dest,
		"dest_user":         targetUser,
	})
	if err != nil {
		return "", nil, fmt.Sprintf("mail_rsync: copying %s from the source failed — no mailboxes migrated: %v", src, err)
	}
	var rs struct {
		BytesCopied int64 `json:"bytes_copied"`
		Files       int64 `json:"files"`
	}
	_ = json.Unmarshal(raw, &rs)
	lines := []string{fmt.Sprintf(
		"mail: rsynced %s -> %s (bytes=%d files=%d; cPanel pull ships no homedir)",
		src, dest, rs.BytesCopied, rs.Files)}
	// A live inbox changes during the copy (rsync exit 24): the rest is copied
	// and imported, and the summary says what was left for a re-run.
	if note := rsyncPartialNote("mail_rsync: "+src, raw); note != "" {
		lines = append(lines, note)
	}
	return dest, lines, ""
}

func cpanelAnalyzeCallback(jobsRepo repository.MigrationJobRepository) migrate.StageCallback {
	return func(ctx context.Context, job *models.MigrationJob, payload any) (int64, []string, error) {
		secretPath := fmt.Sprintf("/etc/jabali-panel/migration-secrets/%s.env", job.ID)
		if _, err := osStat(secretPath); err != nil {
			return 0, []string{
				fmt.Sprintf("analyze_skip:no_secret_file:%s", secretPath),
				"analyze_skip:operator_supplied_tarball — restore stage will use the pre-extracted tree",
			}, nil
		}
		// Pick the right Discoverer based on source kind. Pre-M35.8
		// this stage hard-wired cpanel.New() which caused DA jobs
		// to error with "uapi: command not found" — uapi is a
		// cpanel-only CLI. migrate.Get returns the registered
		// per-kind factory; whm_pkgacct shares cpanel's impl per
		// the registry init.
		disc, err := migrate.Get(job.SourceKind)
		if err != nil {
			return 0, nil, fmt.Errorf("no_discoverer:%s:%w", job.SourceKind, err)
		}
		// Honor server_settings.migration_allow_private_hosts so the
		// analyze stage's SSH dial matches what the discover/pull
		// paths already use. Best-effort lookup; default safe.
		settingsRepo := repository.NewServerSettingsRepository(sharedDB)
		if s, sErr := settingsRepo.Get(ctx); sErr == nil && s != nil {
			migrate.ApplyAllowPrivate(disc, s.MigrationAllowPrivateHosts)
		}
		// GH #429: honor the custom source SSH port in the analyze stage.
		// The API test-connection + size probe already apply it, but this
		// stage dialed the default 22 regardless (lxsdevcode: "stage
		// analyze: connect: plesk.Connect: tcp dial remote_ip:22").
		migrate.ApplyPort(disc, job.SourcePort)
		s, err := disc.Connect(ctx, job.SourceHost, migrationSSHUser(job), migrate.SecretRef{Path: secretPath, ExpectedHostKey: job.ExpectedHostKey})
		if err != nil {
			return 0, nil, fmt.Errorf("connect: %w", err)
		}
		defer func() { _ = disc.Close(ctx, s) }()

		mf, err := disc.DescribeAccount(ctx, s, job.SourceUser)
		if err != nil {
			return 0, nil, fmt.Errorf("describe %s: %w", job.SourceUser, err)
		}
		// Persist analyze-time pivot: DA's single-account auto-pick
		// (root → only hosting user) needs to propagate so downstream
		// backup/restore stages target the real account. Best-effort:
		// failure here just leaves the row with the SSH user, which
		// surfaces as a backup-stage failure operator can see.
		if mf.Source.User != "" && mf.Source.User != job.SourceUser {
			if uErr := jobsRepo.UpdateSourceUser(ctx, job.ID, mf.Source.User); uErr == nil {
				job.SourceUser = mf.Source.User
			}
		}
		// GH #429: an account that resolves to nothing (0 domains, databases,
		// mailboxes and apps) must NOT proceed to restore and report "done" —
		// that produced the misleading "finished, 0 imported" result and, via
		// the target-user default, a bogus destination user. Fail analyze with
		// a clear message so the operator picks a real account instead.
		if len(mf.Domains) == 0 && len(mf.Databases) == 0 && len(mf.Mailboxes) == 0 && len(mf.Apps) == 0 {
			return 0, nil, fmt.Errorf("no migratable objects found for account %q on the source (0 domains, databases, mailboxes and apps) — nothing to import; re-check the source account/subscription selection", job.SourceUser)
		}
		// Persist manifest to migration_jobs.manifest_json so resume
		// + validate + restore can read without re-doing discovery.
		// Best-effort marshal — payload is small (single account)
		// so this rarely fails.
		raw, mErr := jsonMarshal(mf)
		if mErr == nil && raw != "" {
			if uErr := job.UpdatedAt.IsZero(); !uErr {
				// no-op stub — cobra cmd reaches the repo through
				// closure; analyze callback receives only the job
				// model. Future commits thread the repo into the
				// callback so manifest_json persists. For now,
				// surface the manifest summary in warnings so the
				// operator sees it in the migration_jobs row anyway.
			}
			_ = raw
		}
		warnings := []string{
			fmt.Sprintf("analyze: domains=%d mailboxes=%d databases=%d cron=%d ssh=%d",
				len(mf.Domains), len(mf.Mailboxes), len(mf.Databases),
				len(mf.Cron), len(mf.SSH)),
		}
		for _, w := range mf.Warnings {
			warnings = append(warnings, fmt.Sprintf("analyze_warning:%s:%s", w.Code, w.Detail))
		}
		return 0, warnings, nil
	}
}

// osStat is a thin wrapper for testability — swappable in tests
// without monkey-patching os.Stat. Production path is os.Stat.
func osStat(name string) (os.FileInfo, error) { return os.Stat(name) }

func homeSplitNeedsLegacyFallback(res *cpanel.HomeSplitResult) bool {
	if res == nil {
		return false
	}
	for _, skipped := range res.Skipped {
		if strings.HasPrefix(skipped, "home_split_skip:no_userdata_yaml") {
			return true
		}
	}
	return false
}

// jsonMarshal returns a JSON encoding of v. Returns "" on error so
// the caller can decide whether to surface that as a non-fatal
// warning.
func jsonMarshal(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// randomPassword returns an N-byte URL-safe random string trimmed
// of any padding. Strong enough for a one-time generated user
// password the operator hands to the customer; the customer is
// expected to rotate via Kratos.
func randomPassword(n int) (string, error) {
	if n < 12 {
		n = 16
	}
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("rand.Read: %w", err)
	}
	s := base64.RawURLEncoding.EncodeToString(raw)
	if len(s) > n {
		s = s[:n]
	}
	return strings.ReplaceAll(s, "_", "x"), nil
}

// preflightDAPivot is a one-shot Connect+ListAccounts dance against
// a DA source whose source_user is the SSH principal (root/admin)
// rather than a real hosting account. Returns the auto-picked
// account when the source has exactly one hosting user; "" + nil
// when the source has zero or multiple accounts (caller leaves the
// job alone so analyze surfaces a clear error to the operator).
//
// Best-effort: if the secret file is missing or SSH dial fails,
// returns "" + nil so the CLI doesn't fail before analyze even
// starts. Analyze stage will hit the same wall + report properly.
func preflightDAPivot(ctx context.Context, job *models.MigrationJob) (string, error) {
	secretPath := fmt.Sprintf("/etc/jabali-panel/migration-secrets/%s.env", job.ID)
	if _, err := os.Stat(secretPath); err != nil {
		return "", nil
	}
	disc := directadmin.New()
	// Honor server_settings.migration_allow_private_hosts so private
	// IP source hosts work the same as in the analyze stage.
	settingsRepo := repository.NewServerSettingsRepository(sharedDB)
	if s, sErr := settingsRepo.Get(ctx); sErr == nil && s != nil {
		migrate.ApplyAllowPrivate(disc, s.MigrationAllowPrivateHosts)
	}
	// GH #429: DA single-account auto-pick also honors the custom SSH port.
	migrate.ApplyPort(disc, job.SourcePort)
	subctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, err := disc.Connect(subctx, job.SourceHost, migrationSSHUser(job), migrate.SecretRef{Path: secretPath, ExpectedHostKey: job.ExpectedHostKey})
	if err != nil {
		return "", nil
	}
	defer func() { _ = disc.Close(subctx, s) }()
	accounts, err := disc.ListAccounts(subctx, s)
	if err != nil {
		return "", nil
	}
	if len(accounts) == 1 {
		return accounts[0].ID, nil
	}
	return "", nil
}

// planAreas is the per-area import selection (GH #665). Zero value = nothing;
// but migrationPlanAreas defaults to all-true when no plan is set, preserving
// the import-everything behavior.
type planAreas struct {
	Websites  bool `json:"websites"`
	Databases bool `json:"databases"`
	Mailboxes bool `json:"mailboxes"`
	DNS       bool `json:"dns"`
	SSL       bool `json:"ssl"`
	Cron      bool `json:"cron"`
}

// migrationPlanAreas reads job.PlanJSON; when absent, every area is included.
// A MALFORMED plan is NOT silently treated as import-all (JAB-56): it fails
// closed via ok=false so the caller aborts instead of copying everything the
// operator may have intended to exclude.
func migrationPlanAreas(job *models.MigrationJob) planAreas {
	pa, _ := migrationPlanAreasChecked(job)
	return pa
}

func migrationPlanAreasChecked(job *models.MigrationJob) (planAreas, bool) {
	all := planAreas{true, true, true, true, true, true}
	if job == nil || job.PlanJSON == nil || *job.PlanJSON == "" {
		return all, true // no plan supplied -> import everything (intended default)
	}
	var wrap struct {
		Areas planAreas `json:"areas"`
	}
	if err := json.Unmarshal([]byte(*job.PlanJSON), &wrap); err != nil {
		return planAreas{}, false // malformed -> fail closed
	}
	return wrap.Areas, true
}

// planPreserve is the per-concern opt-in to keep imported source state ACTIVE
// (JAB-46 and the wider migration-security cluster). Zero value = preserve
// nothing = the secure default: imported forwarders/catchalls/filters/
// autoresponders (and, as later PRs land, credentials/SSL/SSH) arrive INERT and
// the operator re-activates the trusted ones in the panel's existing Mail / SSL
// / SSH pages. Stored as an object even though the CLI exposes a single
// --preserve-source-state flag, so granular per-concern opt-in stays a purely
// additive change with no re-migration.
type planPreserve struct {
	MailRouting bool `json:"mail_routing"`
	Credentials bool `json:"credentials"`
	SSL         bool `json:"ssl"`
	SSH         bool `json:"ssh"`
}

// migrationPlanPreserve reads job.PlanJSON's "preserve" object. Absent or
// malformed => preserve nothing (fail closed = secure). Unlike planAreas
// (which defaults to import-everything), the safe default here is the ZERO
// value, so a missing/old plan never silently re-activates source mail routing.
func migrationPlanPreserve(job *models.MigrationJob) planPreserve {
	if job == nil || job.PlanJSON == nil || *job.PlanJSON == "" {
		return planPreserve{}
	}
	var wrap struct {
		Preserve planPreserve `json:"preserve"`
	}
	if err := json.Unmarshal([]byte(*job.PlanJSON), &wrap); err != nil {
		return planPreserve{}
	}
	return wrap.Preserve
}

// primaryDomainFromManifest extracts the primary domain (is_primary, else the
// first) from a migration_jobs.manifest_json blob. Empty on nil/parse error/no
// domains. Source-agnostic — works for cpanel + hestia manifests (JAB-87).
func primaryDomainFromManifest(manifestJSON *string) string {
	if manifestJSON == nil || *manifestJSON == "" {
		return ""
	}
	var mf struct {
		Domains []struct {
			Name      string `json:"name"`
			IsPrimary bool   `json:"is_primary"`
		} `json:"domains"`
	}
	if err := json.Unmarshal([]byte(*manifestJSON), &mf); err != nil {
		return ""
	}
	for _, d := range mf.Domains {
		if d.IsPrimary && d.Name != "" {
			return d.Name
		}
	}
	if len(mf.Domains) > 0 {
		return mf.Domains[0].Name
	}
	return ""
}

// pleskAuthorizedDocroots connects to the Plesk source and returns the SET
// of docroots the subscription legitimately owns, per the source's psa DB
// (authoritative — not the staged manifest). The import rsync guard rsyncs
// ONLY paths under these. Returns an error (→ fail-closed refuse-all) when
// the source can't be reached/verified or reports zero domains.
// pleskAuthorizedMaildirs returns address -> Maildir for every mailbox the
// subscription owns, read fresh from the SOURCE psa DB. Mail counterpart of
// pleskAuthorizedDocroots and fail-closed for the same reason: the rsync runs
// as root over SSH and every Plesk subscription's mail sits side by side under
// /var/qmail/mailnames/, so a manifest-trusting import could pull another
// tenant's mail (JAB-152).
func pleskAuthorizedMaildirs(ctx context.Context, job *models.MigrationJob, db *gorm.DB) (map[string]string, error) {
	allowPrivate := false
	if s, err := repository.NewServerSettingsRepository(db).Get(ctx); err == nil && s != nil {
		allowPrivate = s.MigrationAllowPrivateHosts
	}
	d := plesk.New()
	d.AllowPrivate = allowPrivate
	d.Port = srcSSHPort(job)
	secret := migrate.SecretRef{Path: fmt.Sprintf("/etc/jabali-panel/migration-secrets/%s.env", job.ID), ExpectedHostKey: job.ExpectedHostKey}
	sess, err := d.Connect(ctx, job.SourceHost, migrationSSHUser(job), secret)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = d.Close(ctx, sess) }()
	boxes, err := d.AuthoritativeMaildirs(ctx, sess, job.SourceUser)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for addr, md := range boxes {
		// Defence in depth on (untrusted) psa output: only Maildirs physically
		// under the Plesk mailnames root, never /etc, /root, …
		if cl := filepath.Clean(md); strings.HasPrefix(cl, "/var/qmail/mailnames/") {
			out[addr] = cl
		}
	}
	return out, nil
}

func pleskAuthorizedDocroots(ctx context.Context, job *models.MigrationJob, db *gorm.DB) (map[string]bool, error) {
	allowPrivate := false
	if s, err := repository.NewServerSettingsRepository(db).Get(ctx); err == nil && s != nil {
		allowPrivate = s.MigrationAllowPrivateHosts
	}
	d := plesk.New()
	d.AllowPrivate = allowPrivate
	d.Port = srcSSHPort(job)
	secret := migrate.SecretRef{Path: fmt.Sprintf("/etc/jabali-panel/migration-secrets/%s.env", job.ID), ExpectedHostKey: job.ExpectedHostKey}
	sess, err := d.Connect(ctx, job.SourceHost, migrationSSHUser(job), secret)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = d.Close(ctx, sess) }()
	// GH #746: read each domain's REAL docroot from psa hosting.www_root, not
	// the /httpdocs assumption — a subscription domain can live at
	// /var/www/vhosts/<sub>/site1, which the old httpdocs-only allowlist
	// refused, so no files migrated.
	docroots, err := d.AuthoritativeDocroots(ctx, sess, job.SourceUser)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, root := range docroots {
		cl := filepath.Clean(root)
		// Defence-in-depth on (untrusted) psa output: only allowlist real
		// docroots physically under the Plesk vhost root — never /etc, /root,
		// … even if psa were tampered.
		if strings.HasPrefix(cl, "/var/www/vhosts/") {
			out[cl] = true
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("source psa reported no hosted domains (with a docroot) for subscription %q", job.SourceUser)
	}
	return out, nil
}

// isHostnameLike accepts a DNS-hostname-shaped string (lowercase letters,
// digits, dot, hyphen; at least one dot; no path separators or traversal).
// Used by the Plesk rsync guard to bound a source docroot to its domain.
func isHostnameLike(h string) bool {
	if h == "" || len(h) > 253 || !strings.Contains(h, ".") {
		return false
	}
	for _, r := range h {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '-':
		default:
			return false
		}
	}
	return !strings.Contains(h, "..")
}

// pleskSystemExcludes are Plesk-managed vhost-root dirs that must never
// migrate: logs/statistics are regenerable server artifacts, conf/.plesk/
// system are Plesk internals that would leak source-panel config into the
// destination account.
// Patterns are ANCHORED to the transfer root (leading /) and carry no
// trailing slash — E2E on the live box showed the chroot template's
// bin/lib/lib64 are SYMLINKS, which a "name/" pattern does not match
// (dirs only), and an unanchored "bin/" would also wrongly exclude a
// user's own private/bin/ deeper in the tree.
var pleskSystemExcludes = []string{
	"/logs", "/statistics", "/conf", "/.plesk", "/system", "/error_docs",
	// Plesk chroot shell template (observed on Obsidian 18.0.79: the vhost
	// root carries a full chroot toolchain, partly as symlinks). Copying
	// it would land /bin, /lib64 etc. into ~/plesk-files. User data lives
	// in private/ and custom-named dirs, which still copy.
	"/bin", "/dev", "/etc", "/lib", "/lib64", "/sbin", "/usr", "/var", "/tmp",
}

// nestedDocrootExcludes returns, for each source docroot in srcPaths, the
// rsync excludes of the other docroots nested inside it, anchored to its
// transfer root ("/<rel>/"). cPanel puts an addon domain's docroot inside the
// main one (public_html/<addon>), and each site is copied to its own docroot:
// without these the main site's copy carried every addon a second time, a
// stale copy served under the main domain's path. The tarball restore
// (cpanel.ImportHomeSplit) already leaves nested docroots out.
func nestedDocrootExcludes(srcPaths []string) [][]string {
	out := make([][]string, len(srcPaths))
	for i, outer := range srcPaths {
		outer = filepath.Clean(outer)
		for j, inner := range srcPaths {
			if i == j {
				continue
			}
			rel, err := filepath.Rel(outer, filepath.Clean(inner))
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
				continue
			}
			ex := "/" + rel + "/"
			if !slices.Contains(out[i], ex) {
				out[i] = append(out[i], ex)
			}
		}
		sort.Strings(out[i])
	}
	return out
}

// pleskExtraExcludes builds the --exclude list for the vhost-extra rsync
// (GH #429 follow-up): every already-rsynced docroot, expressed RELATIVE to
// the vhost root, plus the Plesk system dirs. A docroot outside the vhost
// root (shouldn't happen post-allowlist) is skipped rather than emitting a
// traversal pattern the agent would reject.
func pleskExtraExcludes(vhostRoot string, docroots []string) []string {
	out := append([]string{}, pleskSystemExcludes...)
	for _, dr := range docroots {
		rel, err := filepath.Rel(vhostRoot, filepath.Clean(dr))
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		out = append(out, "/"+rel)
	}
	return out
}

// registerImportedApps adds the application_installs rows for the WordPress /
// Joomla / Drupal / Magento sites an import brought over, the rows a fresh
// install or `jabali app scan` gives them; without them the panel lists none
// of the account's apps. Best-effort: the account is restored either way.
func registerImportedApps(ctx context.Context, out io.Writer, ag agent.AgentInterface, domains appScanDomains, installs appScanInstalls, u *models.User) {
	sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	scanned, added, report, err := registerScannedApps(sctx, ag, domains, installs, u, u.Email)
	if err != nil {
		fmt.Fprintf(out, "warning: apps not registered: %v (run: jabali app scan --user %s)\n", err, *u.Username)
		return
	}
	fmt.Fprintf(out, "apps: %d found, %d registered\n", scanned, added)
	fctx, fcancel := context.WithTimeout(ctx, 10*time.Minute)
	defer fcancel()
	for _, r := range report {
		if r.Action != "added" && r.Action != "skipped_already_present" {
			fmt.Fprintf(out, "  apps: %s %s/%s not registered: %s\n", r.AppType, r.Domain, r.Subdirectory, r.Action)
			continue
		}
		if r.AppType == "wordpress" {
			fixImportedUploadPath(fctx, out, ag, *u.Username, r)
		}
	}
}

// fixImportedUploadPath clears a WordPress upload_path that still names the
// source server's folder (cPanel keeps an addon site's as
// /home/<u>/public_html/<addon>/wp-content/uploads), which otherwise sends
// media uploads and generated CSS to a directory that does not exist here.
// The agent decides, and changes nothing it cannot tell is stale.
func fixImportedUploadPath(ctx context.Context, out io.Writer, ag agent.AgentInterface, username string, r appScanRow) {
	site := strings.TrimSuffix(r.Domain+"/"+r.Subdirectory, "/")
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	raw, err := ag.Call(cctx, "wordpress.upload_path_fix", map[string]any{
		"os_user": username,
		"path":    filepath.Join("/home", username, "domains", r.Domain, "public_html", r.Subdirectory),
	})
	if err != nil {
		fmt.Fprintf(out, "  wordpress %s: upload_path not checked: %v\n", site, err)
		return
	}
	var res struct {
		Before string `json:"before"`
		Action string `json:"action"`
		Reason string `json:"reason"`
	}
	if jErr := json.Unmarshal(raw, &res); jErr != nil {
		fmt.Fprintf(out, "  wordpress %s: upload_path not checked: %v\n", site, jErr)
		return
	}
	switch res.Action {
	case "cleared":
		fmt.Fprintf(out, "  wordpress %s: upload_path %s was the old server's folder; cleared, so uploads go to the site's own wp-content/uploads\n", site, res.Before)
	case "kept":
		fmt.Fprintf(out, "  wordpress %s: upload_path %s left as is (%s); check that media uploads work\n", site, res.Before, res.Reason)
	}
}

// migrationPackageID is the package a migration gives the user it creates:
// the target package when one is named, else the server's default package
// (Server Settings → General), else none. fromDefault reports the second case.
func migrationPackageID(ctx context.Context, target string, settings interface {
	Get(context.Context) (*models.ServerSettings, error)
}) (id string, fromDefault bool, err error) {
	if target != "" {
		return target, false, nil
	}
	s, err := settings.Get(ctx)
	if errors.Is(err, repository.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read the default package for migrations: %w", err)
	}
	if s.DefaultPackageID == nil || *s.DefaultPackageID == "" {
		return "", false, nil
	}
	return *s.DefaultPackageID, true, nil
}

// importDomainGuards wires the stores the importer's domain name guards read:
// web aliases, the mail hostname setting and the account containment record.
func importDomainGuards(db *gorm.DB) *cpanel.DomainGuards {
	return &cpanel.DomainGuards{
		Aliases:      repository.NewWebDomainAliasRepository(db),
		Settings:     repository.NewServerSettingsRepository(db),
		Containments: repository.NewAccountContainmentRepository(db),
	}
}

// applyImportedMetadata rebuilds the panel rows of a Jabali import; tests swap
// it to see what the rebuild is given.
var applyImportedMetadata = applyPanelMetadataWith

// pinMetadataToAccount refuses a bundle that is not the imported account's and
// sets its username to the one the account was created under. The bundle's user
// id is the id the restore created the account under: a bundle of another id
// would have its rows, and SSH keys, applied to that account instead.
func pinMetadataToAccount(raw json.RawMessage, accountID, username string) (json.RawMessage, error) {
	// The typed form is what the rebuild reads, so what is checked here is what
	// it will use; keys it does not know are dropped.
	var meta internalbackup.AccountMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("the repository's panel metadata can't be read: %w", err)
	}
	if meta.User.ID != accountID {
		return nil, errors.New("the repository's panel metadata is of another account than the one restored")
	}
	meta.User.Username = &username
	return json.Marshal(&meta)
}

// importFallbackPackage is the package of a user row rebuilt without metadata:
// the one the admin picked, else the server's default package, else none.
func importFallbackPackage(ctx context.Context, target string) string {
	id, _, err := migrationPackageID(ctx, target, repository.NewServerSettingsRepository(sharedDB))
	if err != nil {
		return ""
	}
	return id
}
