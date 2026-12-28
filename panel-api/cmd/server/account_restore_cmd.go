// `jabali backup account-restore` — operator-facing CLI to restore one
// account's snapshot directly via the agent. Bypasses the panel-api
// HTTP path so it works even when the panel UI is offline. Mirrors
// the parameter shape that POST /admin/backups/restore now sends.
//
// Two modes:
//
//   - Scriptable: every required flag set on the command line.
//   - Interactive: --interactive, OR no flags on a TTY. Prompts the
//     operator through destination → snapshot → user (existing or
//     disaster-recovery) → confirmation. Same dispatch as scriptable.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
	internalbackup "git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/kratosclient"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupmetadata"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/backupwrapperhelpers"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/cronops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dbops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/mailaddrowner"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/stalwartadmin"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

// applyPanelMetadata parses the metadata.json bytes from the agent
// reply and runs backupmetadata.Apply with the full set of repos.
// Prints a summary table so the operator sees what was reinstated.
func applyPanelMetadata(ctx context.Context, cmd *cobra.Command, raw json.RawMessage) {
	applyPanelMetadataWith(ctx, cmd, raw, nil)
}

// applyPanelMetadataWith is applyPanelMetadata for a bundle from a repository
// another server built when claims is not nil (a Jabali import): it is rebuilt
// as an uploaded file's is, untrusted and for what the agent restored
// (api.UploadedClaims.ApplyTo). Nil is this server's own backup.
func applyPanelMetadataWith(ctx context.Context, cmd *cobra.Command, raw json.RawMessage, claims *api.UploadedClaims) {
	var meta internalbackup.AccountMetadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "WARNING: failed to parse metadata bundle: %v\n", err)
		return
	}
	source := api.RestoreFromOwnBackup
	if claims != nil {
		source = api.RestoreFromUpload
	}
	deps := backupmetadata.Deps{
		Users:          repository.NewUserRepository(sharedDB),
		Domains:        repository.NewDomainRepository(sharedDB),
		Databases:      repository.NewDatabaseRepository(sharedDB),
		DatabaseUsers:  repository.NewDatabaseUserRepository(sharedDB),
		DatabaseGrants: repository.NewDatabaseUserGrantRepository(sharedDB),
		AppInstalls:    repository.NewApplicationInstallRepository(sharedDB),
		DockerApps:     repository.NewDockerAppRepository(sharedDB),
		SSLCerts:       repository.NewSSLCertificateRepository(sharedDB),
		PHPPools:       repository.NewPHPPoolRepository(sharedDB),
		PHPPoolIni:     repository.NewPHPPoolIniOverrideRepository(sharedDB),

		PHPPoolTenantOpcache: repository.NewPHPPoolTenantOpcacheRepository(sharedDB),
		SSHKeys:              repository.NewSSHKeyRepository(sharedDB),
		CronJobs:             repository.NewCronJobRepository(sharedDB),
		FtpAccounts:          repository.NewFtpAccountRepository(sharedDB),
		Mailboxes:            repository.NewMailboxRepository(sharedDB),
		Forwarders:           repository.NewEmailForwarderRepository(sharedDB),
		Autoresponders:       repository.NewEmailAutoresponderRepository(sharedDB),
		MailboxShares:        repository.NewMailboxShareRepository(sharedDB),
		TrustedSenders:       repository.NewMailboxTrustedSenderRepository(sharedDB),
		DNSZones:             repository.NewDNSZoneRepository(sharedDB),
		DNSRecords:           repository.NewDNSRecordRepository(sharedDB),
		KratosClient:         kratosclient.NewClient(sharedCfg.Auth.Kratos.PublicURL, sharedCfg.Auth.Kratos.AdminURL),
		// The account's package limits on databases and database users hold
		// for what the restore adds.
		Packages: repository.NewPackageRepository(sharedDB),
		// The default package, for an account whose backup package is a
		// reseller's or is gone; the audit row records that fallback.
		ServerSettings: repository.NewServerSettingsRepository(sharedDB),
		Audit:          newCLIAuditRecorder(),
		Agent:          sharedAgent, // push restored forwarders to Stalwart (GH #1795)
		// GH #1898: a restored domain passes the create-time checks.
		CheckDomain: api.RestoreDomainCheck(repository.NewDomainRepository(sharedDB),
			repository.NewWebDomainAliasRepository(sharedDB), repository.NewServerSettingsRepository(sharedDB),
			sharedCertRepoFromDB(), repository.NewDomainRepository(sharedDB), repository.NewAccountContainmentRepository(sharedDB), source,
			repository.NewDomainTeardownRepository(sharedDB)),
		// A restored mailbox's address comes off Stalwart's registry first.
		MailAddresses: mailaddrowner.Releaser{Registry: stalwartadmin.NewClient()},
		// The CLI restores from this server's own backup destinations, so the
		// backup's certificates come back when they pass the checks (GH #1993).
		RestoreCertificates: true,
		// The DNS step below publishes the domains' records, MTA-STS's too, so
		// a domain's MTA-STS comes back on (GH #1993).
		RestoresDNS: true,
		// A restored web domain alias passes the alias page's checks (GH #1993).
		WebDomainAliases: repository.NewWebDomainAliasRepository(sharedDB),
		CheckAlias: api.RestoreAliasCheck(repository.NewDomainRepository(sharedDB),
			repository.NewWebDomainAliasRepository(sharedDB), repository.NewServerSettingsRepository(sharedDB), sharedCertRepoFromDB()),
		// Each domain's webmail branding (GH #2502).
		WebmailBranding: repository.NewDomainWebmailBrandingRepository(sharedDB),
	}
	if claims != nil {
		claims.ApplyTo(&deps)
	}
	r := backupmetadata.Apply(ctx, &meta, deps)
	w := cmd.OutOrStdout()
	fmt.Fprintln(w, "✓ panel state reconstructed from metadata bundle:")
	fmt.Fprintf(w, "  user:           %s\n", boolMark(r.UserCreated))
	fmt.Fprintf(w, "  php_pools:      %d (ini overrides: %d)\n", r.PHPPools, r.PHPPoolIni)
	fmt.Fprintf(w, "  domains:        %d (ssl_certs: %d)\n", r.Domains, r.SSLCerts)
	fmt.Fprintf(w, "  mailboxes:      %d (forwarders: %d)\n", r.Mailboxes, r.Forwarders)
	fmt.Fprintf(w, "  databases:      %d (users: %d, grants: %d)\n", r.Databases, r.DatabaseUsers, r.DatabaseGrants)
	fmt.Fprintf(w, "  app_installs:   %d\n", r.AppInstalls)
	fmt.Fprintf(w, "  docker_apps:    %d\n", r.DockerApps)
	fmt.Fprintf(w, "  ssh_keys:       %d\n", r.SSHKeys)
	fmt.Fprintf(w, "  cron_jobs:      %d\n", r.CronJobs)
	fmt.Fprintf(w, "  ftp_accounts:   %d\n", r.FtpAccounts)
	fmt.Fprintf(w, "  webmail_brand:  %d\n", r.WebmailBranding)
	fmt.Fprintf(w, "  skipped:        %d (already present)\n", r.Skipped)
	// GH #954: definitive login status — resolved against live Kratos after
	// the apply, not inferred from which restore path ran.
	if r.LoginNote != "" {
		mark := "NOT restored"
		if r.LoginRestored {
			mark = "restored"
		}
		fmt.Fprintf(w, "  login:          %s — %s\n", mark, r.LoginNote)
	}
	for _, e := range r.Warnings {
		fmt.Fprintf(w, "  WARNING: %s\n", e)
	}
	for _, e := range r.Errors {
		fmt.Fprintf(w, "  ERR: %s\n", e)
	}

	// Provision systemd timers for restored cron jobs
	if r.CronJobs > 0 && meta.User.ID != "" {
		if username := getUsernameFromMeta(&meta); username != "" {
			skipped, timerErr := provisionRestoredCronTimers(ctx, meta.User.ID, username, deps, repository.NewPackageRepository(sharedDB), repository.NewAccountContainmentRepository(sharedDB))
			for _, id := range skipped {
				fmt.Fprintf(w, "  WARNING: cron job %s runs a shell script and the account's package has no SSH; its timer starts once the package includes SSH\n", id)
			}
			if errors.Is(timerErr, errRestoreCronHeld) || errors.Is(timerErr, errRestoreCronStateUnreadable) {
				fmt.Fprintf(w, "  WARNING: cron timers not provisioned: %v\n", timerErr)
			} else if timerErr != nil {
				fmt.Fprintf(w, "  WARNING: cron timer provisioning failed: %v\n", timerErr)
			} else {
				fmt.Fprintf(w, "✓ cron timers provisioned for %d jobs\n", r.CronJobs-len(skipped))
			}
		} else {
			fmt.Fprintln(w, "  WARNING: skipping cron timer provisioning — no username available")
		}
	}

	// GH #1993: the domains' custom DNS records. This process has no
	// reconciler: the panel's periodic pass creates the zones (within a
	// minute) and RestoreBundleDNS waits for them.
	if bundleHasDNSRecords(&meta) {
		fmt.Fprintln(w, "  dns:            waiting for the domains' DNS zones, then adding the backup's records…")
		applied, warnings := api.RestoreBundleDNS(ctx, api.RestoreDNSDeps{
			Domains:  repository.NewDomainRepository(sharedDB),
			Zones:    repository.NewDNSZoneRepository(sharedDB),
			Records:  repository.NewDNSRecordRepository(sharedDB),
			Settings: repository.NewServerSettingsRepository(sharedDB),
		}, raw, meta.User.ID)
		for _, a := range applied {
			fmt.Fprintf(w, "  %s\n", a)
		}
		for _, e := range warnings {
			fmt.Fprintf(w, "  WARNING: %s\n", e)
		}
	}

	fmt.Fprintln(w, "Note: mailbox + forwarder ROWS are reconstructed above and their stored")
	fmt.Fprintln(w, "Maildir MESSAGES are replayed into Stalwart via JMAP (see the mail →")
	fmt.Fprintln(w, "line in the agent output for the count). DNSSEC keys are not in this")
	fmt.Fprintln(w, "bundle — re-enable with `jabali pdns dnssec enable`.")
}

// bundleHasDNSRecords reports whether meta carries custom DNS records, or a
// domain whose MTA-STS records the DNS step publishes.
func bundleHasDNSRecords(meta *internalbackup.AccountMetadata) bool {
	for _, d := range meta.Domains {
		if len(d.DNSRecords) > 0 || d.MTASTSEnabled {
			return true
		}
	}
	return false
}

func boolMark(b bool) string {
	if b {
		return "created"
	}
	return "already present"
}

// accountRestoreUserBlock mirrors the manifest-user JSON shape the
// agent surfaces in backup.restore replies (`user` field). Kept here
// instead of importing internal/backup just to keep this CLI package
// self-contained on the wire side.
type accountRestoreUserBlock struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	Email       string `json:"email,omitempty"`
	UIDAtSource uint32 `json:"uid_at_source,omitempty"`
	IsAdmin     bool   `json:"is_admin"`
}

// ensurePanelUserRow inserts users{ID, Username, Email, IsAdmin,
// LinuxUID, locked PasswordHash} when the row is missing. No-op when
// the row exists. Email defaults to <username>@localhost when the
// manifest carries no email (older snapshots) so the NOT NULL +
// uniqueIndex doesn't reject. Operator must set a real password via
// Kratos recovery — `jabali user password <username> --link`.
func ensurePanelUserRow(ctx context.Context, cmd *cobra.Command, mu accountRestoreUserBlock, packageID string) error {
	users := repository.NewUserRepository(sharedDB)
	if existing, err := users.FindByID(ctx, mu.ID); err == nil && existing != nil {
		return nil
	} else if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return fmt.Errorf("lookup user: %w", err)
	}
	if err := userops.ValidateNewUsername(mu.Username); err != nil {
		return fmt.Errorf("restore: the account name %q is not allowed: %w", mu.Username, err)
	}
	if accountguard.IsReservedNewAccountName(mu.Username) {
		return fmt.Errorf("restore: the account name %q is not allowed: %w: reserved account name", mu.Username, userops.ErrInvalidUsername)
	}
	email := mu.Email
	if email == "" {
		email = mu.Username + "@localhost"
	}
	usernamePtr := mu.Username
	now := time.Now().UTC()
	u := &models.User{
		ID:           mu.ID,
		Email:        email,
		Username:     &usernamePtr,
		IsAdmin:      mu.IsAdmin,
		PasswordHash: "!", // locked — Kratos recovery sets the real value
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if packageID != "" {
		u.PackageID = &packageID
	}
	if mu.UIDAtSource != 0 {
		uid := mu.UIDAtSource
		u.LinuxUID = &uid
	}
	if err := users.Create(ctx, u); err != nil {
		return fmt.Errorf("create user row: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(),
		"✓ panel user row reconstructed: id=%s username=%s email=%s is_admin=%t\n"+
			"  Password is LOCKED. Set a new one via:\n"+
			"    jabali user password %s --link\n",
		u.ID, mu.Username, email, mu.IsAdmin, mu.Username)
	return nil
}

// accountManifestRow mirrors the payload returned by
// backup.account_list_manifests.
type accountManifestRow struct {
	SnapshotID string    `json:"snapshot_id"`
	Time       time.Time `json:"time"`
	Hostname   string    `json:"hostname,omitempty"`
	UserID     string    `json:"user_id,omitempty"`
	JobID      string    `json:"job_id,omitempty"`
	Tags       []string  `json:"tags,omitempty"`
}

// handleRestoreReply is what the CLI does with the agent's backup.restore
// reply. On an applied restore it walks the meta-stage payload and reinstates
// every panel-DB row (user, php_pools, domains, ssl_certs, mailboxes, DNS,
// databases, db_users + grants, app_installs, ssh_keys, cron_jobs), falling
// back to a manifest-only user-row reconstruction when the snapshot carries
// no meta stage (older schema_version=1 snapshots).
//
// In recon mode (--apply=false) it writes nothing. The agent still returns
// the metadata bundle, and reinstating it would rewrite live panel rows, Kratos
// and Stalwart: exactly what a staging-only smoke test must not touch.
// regrantRestoredPostgres is dbops.RegrantRestoredPostgres; tests swap it.
var regrantRestoredPostgres = dbops.RegrantRestoredPostgres

// regrantRestoredPostgresCLI grants the account's PostgreSQL database users
// on the databases a backup.restore reply says it loaded again, so the first
// takes over the restored objects (GH #1993; see
// dbops.RegrantRestoredPostgres).
func regrantRestoredPostgresCLI(ctx context.Context, w io.Writer, ag dbops.AgentCaller, raw json.RawMessage, accountID string) {
	var resp struct {
		RestoredPostgresDBs []string `json:"restored_postgres_databases"`
	}
	if json.Unmarshal(raw, &resp) != nil || len(resp.RestoredPostgresDBs) == 0 {
		return
	}
	errs, notes := regrantRestoredPostgres(ctx, ag, repository.NewDatabaseRepository(sharedDB),
		repository.NewDatabaseUserGrantRepository(sharedDB), repository.NewDatabaseUserRepository(sharedDB),
		accountID, resp.RestoredPostgresDBs)
	for _, e := range errs {
		fmt.Fprintf(w, "WARNING: %s\n", e)
	}
	for _, n := range notes {
		fmt.Fprintf(w, "  note: %s\n", n)
	}
}

// restoreReplyForPrint is the agent's reply as the operator sees it. The
// account metadata is left out, whatever it holds: it carries the database
// users' password hashes and the domains' TLS private keys, and the CLI
// applies it without showing it.
func restoreReplyForPrint(raw json.RawMessage) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		pretty, _ := json.MarshalIndent(raw, "  ", "  ")
		return pretty
	}
	if md, ok := m["metadata"]; ok && len(md) > 0 && string(md) != "null" {
		m["metadata"] = json.RawMessage(strconv.Quote(fmt.Sprintf("%d bytes, not shown", len(md))))
	}
	pretty, _ := json.MarshalIndent(m, "  ", "  ")
	return pretty
}

// restoreReplyStage is one stage of an agent backup.restore reply.
type restoreReplyStage struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// printFailedRestoreStages prints each failed stage of a restore with its
// error, such as a home copy that stopped on the account's disk quota.
func printFailedRestoreStages(w io.Writer, stages []restoreReplyStage) {
	for _, s := range stages {
		if s.Status == "failed" {
			fmt.Fprintf(w, "  restore stage failed: %s: %s\n", s.Name, s.Error)
		}
	}
}

// failedRestoreStages prints one line to w for each stage of the agent's
// restore reply raw that failed, and then returns an error, so the command
// exits 1. A reply with no failed stage returns nil.
func failedRestoreStages(w io.Writer, raw json.RawMessage) error {
	var resp struct {
		Stages []restoreReplyStage `json:"stages"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil
	}
	failed := 0
	for _, s := range resp.Stages {
		if s.Status == "failed" {
			failed++
		}
	}
	if failed == 0 {
		return nil
	}
	printFailedRestoreStages(w, resp.Stages)
	return fmt.Errorf("the restore did not finish: %d stage(s) failed", failed)
}

func handleRestoreReply(w io.Writer, raw json.RawMessage, apply bool,
	applyMeta func(json.RawMessage), ensureUser func(accountRestoreUserBlock) error) {
	var resp struct {
		User     accountRestoreUserBlock `json:"user"`
		Metadata json.RawMessage         `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return
	}
	if !apply {
		fmt.Fprintln(w, "recon mode (--apply=false): panel state NOT reconstructed; nothing applied to the live system.")
		return
	}
	if len(resp.Metadata) > 0 {
		applyMeta(resp.Metadata)
		return
	}
	if resp.User.ID != "" {
		if err := ensureUser(resp.User); err != nil {
			fmt.Fprintf(w,
				"WARNING: panel user row reconstruction failed: %v\n"+
					"  Run `jabali user create --user-id %s --username %s --email %s` manually.\n",
				err, resp.User.ID, resp.User.Username, resp.User.Email)
		}
	}
}

func newBackupAccountRestoreCmd() *cobra.Command {
	var (
		username       string
		userID         string
		targetUserID   string
		targetUsername string
		snapshotID     string
		destName       string
		applyFlag      bool
		force          bool
		interactive    bool
	)
	cmd := &cobra.Command{
		Use:   "account-restore",
		Short: "Restore one account's backup snapshot via the agent (bypass UI)",
		Long: `End-to-end account restore from the CLI. Resolves the destination
the snapshot lives on, dispatches backup.restore, prints the per-stage
result + applied list + warnings.

Two modes:

  - Scriptable: every flag set on the command line.
  - Interactive: --interactive, OR no flags on a TTY. Walks destination
    → snapshot → user (existing or disaster-recovery) → confirmation.

Examples:
  # Interactive (most common — operator picks from real lists)
  jabali backup account-restore --force

  # Scriptable
  jabali backup account-restore --user shukivaknin --destination test \
      --snapshot <manifest-snapshot-id> --force

  # Recon mode: materialize to staging only, do not apply
  jabali backup account-restore --user shukivaknin --destination test \
      --snapshot <manifest-snapshot-id> --apply=false --force

  # Disaster recovery (system account auto-created if missing)
  jabali backup account-restore \
      --target-user-id <orig-ulid> --target-username shukivaknin \
      --destination test --snapshot <manifest-snapshot-id> --force`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !force {
				return errors.New("account-restore requires --force; refusing on a live host")
			}
			if err := initConfig(); err != nil {
				return err
			}
			if err := initDB(); err != nil {
				return err
			}
			// The panel rebuild creates the database users' accounts and
			// pushes the forwarders through the shared agent client.
			if err := initAgent(); err != nil {
				return err
			}

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			defer cancel()

			useInteractive := interactive ||
				(destName == "" && snapshotID == "" && username == "" &&
					userID == "" && targetUserID == "" && targetUsername == "" &&
					term.IsTerminal(int(os.Stdin.Fd())))

			var picked *models.BackupDestination
			var resolvedID, resolvedName string

			if useInteractive {
				p, ok, err := runAccountRestorePrompts(cmd, ctx,
					&destName, &snapshotID, &username, &userID,
					&targetUserID, &targetUsername, &applyFlag)
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(cmd.OutOrStdout(), "aborted.")
					return nil
				}
				picked = p
			}

			// (Re-)resolve dest from flag if non-interactive, OR
			// interactive returned only IDs.
			if picked == nil {
				if destName == "" {
					return errors.New("--destination required (matches backup_destinations.name)")
				}
				dests := repository.NewBackupDestinationRepository(sharedDB)
				all, err := dests.ListEnabled(ctx)
				if err != nil {
					return fmt.Errorf("list destinations: %w", err)
				}
				for i := range all {
					if all[i].Name == destName {
						picked = &all[i]
						break
					}
				}
				if picked == nil {
					names := make([]string, 0, len(all))
					for _, d := range all {
						names = append(names, d.Name)
					}
					return fmt.Errorf("destination %q not found; available: %v", destName, names)
				}
			}

			if snapshotID == "" {
				return errors.New("--snapshot required (manifest snapshot id)")
			}
			if snapshotID == "latest" {
				return errors.New("--snapshot=latest not yet supported in scriptable mode; use --interactive or pass an explicit manifest snapshot id")
			}

			// Resolve target user (panel-managed OR disaster recovery).
			if resolvedName == "" || resolvedID == "" {
				switch {
				case targetUserID != "" && targetUsername != "":
					// Disaster recovery rebuilds a missing row: a refused name stops before the agent runs.
					if err := checkDRTargetName(ctx, repository.NewUserRepository(sharedDB), targetUserID, targetUsername); err != nil {
						return err
					}
					resolvedID = targetUserID
					resolvedName = targetUsername
				case username != "" || userID != "":
					users := repository.NewUserRepository(sharedDB)
					if userID != "" {
						u, err := users.FindByID(ctx, userID)
						if err != nil || u == nil {
							return fmt.Errorf("user lookup by id %q: %w (use --target-user-id+--target-username for disaster recovery)", userID, err)
						}
						resolvedID = u.ID
						if u.Username != nil {
							resolvedName = *u.Username
						}
					} else {
						u, err := users.FindByUsername(ctx, username)
						if err != nil || u == nil {
							return fmt.Errorf("user lookup by username %q: %w (use --target-user-id+--target-username for disaster recovery)", username, err)
						}
						resolvedID = u.ID
						if u.Username != nil {
							resolvedName = *u.Username
						}
					}
					if resolvedName == "" {
						return fmt.Errorf("user %q has NULL username (admin user?) — restore needs a Linux account", resolvedID)
					}
				default:
					return errors.New("need --user OR --user-id OR (--target-user-id + --target-username) for disaster recovery")
				}
			}

			jobID := ids.NewULID()
			params := buildRestoreParams(jobID, snapshotID, resolvedID, resolvedName, applyFlag, picked)

			fmt.Fprintf(cmd.OutOrStdout(),
				"→ backup.restore job=%s user=%s snapshot=%s dest=%s(%s) apply=%v\n",
				jobID, resolvedName, snapshotID, picked.Name, picked.ID, applyFlag)

			ag := agent.NewClient(agent.Config{Timeout: 1 * time.Hour})
			callCtx, callCancel := context.WithTimeout(ctx, 1*time.Hour)
			defer callCancel()
			raw, err := ag.Call(callCtx, "backup.restore", params)
			if err != nil {
				return fmt.Errorf("agent backup.restore: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "✓ agent returned:")
			fmt.Fprintln(cmd.OutOrStdout(), "  "+string(restoreReplyForPrint(raw)))

			handleRestoreReply(cmd.OutOrStdout(), raw, applyFlag,
				func(meta json.RawMessage) { applyPanelMetadata(ctx, cmd, meta) },
				func(u accountRestoreUserBlock) error { return ensurePanelUserRow(ctx, cmd, u, "") })
			if applyFlag {
				regrantRestoredPostgresCLI(ctx, cmd.OutOrStdout(), ag, raw, resolvedID)
			}
			// The metadata is applied above whatever failed; a failed stage
			// still fails the command. Its lines say what failed, so no usage.
			if err := failedRestoreStages(cmd.ErrOrStderr(), raw); err != nil {
				cmd.SilenceUsage = true
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&username, "user", "", "username (e.g. shukivaknin) — looks up panel row")
	cmd.Flags().StringVar(&userID, "user-id", "", "user ULID — looks up panel row (alternative to --user)")
	cmd.Flags().StringVar(&targetUserID, "target-user-id", "", "disaster recovery: panel row gone; use this ULID directly (pair with --target-username)")
	cmd.Flags().StringVar(&targetUsername, "target-username", "", "disaster recovery: system account name to chown into (pair with --target-user-id)")
	cmd.Flags().StringVar(&snapshotID, "snapshot", "", "manifest snapshot id (long form preferred)")
	cmd.Flags().StringVar(&destName, "destination", "", "destination name (e.g. 'test', 'b2-prod')")
	cmd.Flags().BoolVar(&applyFlag, "apply", true, "apply home+db onto live system (false = staging-only smoke test)")
	cmd.Flags().BoolVar(&force, "force", false, "required — restore overwrites home tree + reloads databases")
	cmd.Flags().BoolVar(&interactive, "interactive", false, "force interactive prompts even when flags are set")
	return cmd
}

// runAccountRestorePrompts walks: destination pick → manifest list →
// snapshot pick → user pick (panel-managed or disaster recovery) →
// confirmation. Returns (picked, ok, err). ok=false means the operator
// answered no at the final confirmation; caller exits cleanly.
func runAccountRestorePrompts(
	cmd *cobra.Command, ctx context.Context,
	destName, snapshotID, username, userID,
	targetUserID, targetUsername *string,
	applyFlag *bool,
) (*models.BackupDestination, bool, error) {
	w := cmd.OutOrStdout()
	r := bufio.NewReader(os.Stdin)

	// 1. Destination.
	dests := repository.NewBackupDestinationRepository(sharedDB)
	all, err := dests.ListEnabled(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("list destinations: %w", err)
	}
	if len(all) == 0 {
		return nil, false, errors.New("no enabled destinations — create one first via panel UI or `jabali backup destinations …`")
	}
	fmt.Fprintln(w, "\nDestinations:")
	for i, d := range all {
		fmt.Fprintf(w, "  [%d] %s — kind=%s url=%s\n", i+1, d.Name, d.Kind, d.URL)
	}
	pickIdx, err := promptInt(w, r, "Pick destination number: ", 1, len(all))
	if err != nil {
		return nil, false, err
	}
	picked := &all[pickIdx-1]
	*destName = picked.Name

	// 2. List manifests via agent.
	fmt.Fprintln(w, "Listing manifest snapshots (this can take a few seconds for remote dests)…")
	listParams := map[string]any{
		"repo_url": picked.URL,
		"sftp":     backupwrapperhelpers.SFTPWireParams(picked),
	}
	if picked.CredentialsRef != nil {
		listParams["credentials_ref"] = *picked.CredentialsRef
	}
	ag := agent.NewClient(agent.Config{Timeout: 90 * time.Second})
	listCtx, listCancel := context.WithTimeout(ctx, 90*time.Second)
	defer listCancel()
	raw, err := ag.Call(listCtx, "backup.account_list_manifests", listParams)
	if err != nil {
		return nil, false, fmt.Errorf("agent backup.account_list_manifests: %w", err)
	}
	var listResp struct {
		Manifests []accountManifestRow `json:"manifests"`
		Total     int                  `json:"total"`
	}
	if err := json.Unmarshal(raw, &listResp); err != nil {
		return nil, false, fmt.Errorf("decode manifests: %w", err)
	}
	if len(listResp.Manifests) == 0 {
		return nil, false, fmt.Errorf("no account_backup manifests found on destination %q", picked.Name)
	}

	// 3. Group by user-id; render with username if panel knows the row.
	users := repository.NewUserRepository(sharedDB)
	type userBlock struct {
		UserID    string
		Username  string // "(unknown)" when panel row is gone
		Manifests []accountManifestRow
	}
	byUser := map[string]*userBlock{}
	order := []string{}
	for _, m := range listResp.Manifests {
		blk, ok := byUser[m.UserID]
		if !ok {
			blk = &userBlock{UserID: m.UserID, Username: "(unknown)"}
			if u, err := users.FindByID(ctx, m.UserID); err == nil && u != nil && u.Username != nil {
				blk.Username = *u.Username
			}
			byUser[m.UserID] = blk
			order = append(order, m.UserID)
		}
		blk.Manifests = append(blk.Manifests, m)
	}

	fmt.Fprintln(w, "\nUsers with manifests on this destination:")
	for i, uid := range order {
		blk := byUser[uid]
		fmt.Fprintf(w, "  [%d] %s (%s) — %d snapshot(s)\n", i+1, blk.Username, blk.UserID, len(blk.Manifests))
	}
	uIdx, err := promptInt(w, r, "Pick user number: ", 1, len(order))
	if err != nil {
		return nil, false, err
	}
	pickedBlock := byUser[order[uIdx-1]]

	// 4. Snapshot pick.
	fmt.Fprintf(w, "\nSnapshots for %s (%s) — newest first:\n", pickedBlock.Username, pickedBlock.UserID)
	for i, m := range pickedBlock.Manifests {
		fmt.Fprintf(w, "  [%d] %s  job=%s  host=%s\n",
			i+1, m.Time.Format(time.RFC3339), m.JobID, m.Hostname)
	}
	sIdx, err := promptInt(w, r, "Pick snapshot number (or [L] for latest): ", 1, len(pickedBlock.Manifests))
	if err != nil {
		// promptInt returned an error which could be "L" — handle below.
		// Re-prompt with a string parser to support "L".
		val, perr := promptLine(w, r, "Pick snapshot number, or 'L' for latest: ")
		if perr != nil {
			return nil, false, perr
		}
		val = strings.TrimSpace(strings.ToUpper(val))
		if val == "L" {
			sIdx = 1 // newest first; index 0
		} else {
			n, cerr := strconv.Atoi(val)
			if cerr != nil || n < 1 || n > len(pickedBlock.Manifests) {
				return nil, false, fmt.Errorf("invalid snapshot pick %q", val)
			}
			sIdx = n
		}
	}
	pickedSnap := pickedBlock.Manifests[sIdx-1]
	*snapshotID = pickedSnap.SnapshotID

	// 5. Resolve user (panel row OR disaster recovery prompts).
	if pickedBlock.Username == "(unknown)" {
		fmt.Fprintf(w, "\nUser %s has no panel row — disaster-recovery mode.\n", pickedBlock.UserID)
		val, err := promptLine(w, r,
			fmt.Sprintf("Target system username (will be created if missing) [%s]: ", pickedBlock.UserID))
		if err != nil {
			return nil, false, err
		}
		val = strings.TrimSpace(val)
		if val == "" {
			return nil, false, errors.New("disaster recovery needs a username")
		}
		*targetUserID = pickedBlock.UserID
		*targetUsername = val
	} else {
		*username = pickedBlock.Username
	}

	// 6. Apply mode.
	applyVal, err := promptLine(w, r, "Apply onto live system (rsync home + mariadb load)? [Y/n]: ")
	if err != nil {
		return nil, false, err
	}
	applyVal = strings.TrimSpace(strings.ToLower(applyVal))
	*applyFlag = !(applyVal == "n" || applyVal == "no")

	// 7. Final confirmation.
	fmt.Fprintln(w, "\nReady to dispatch:")
	fmt.Fprintf(w, "  destination : %s (%s)\n", picked.Name, picked.URL)
	fmt.Fprintf(w, "  user        : %s (%s)\n", pickedBlock.Username, pickedBlock.UserID)
	fmt.Fprintf(w, "  snapshot    : %s @ %s\n", pickedSnap.SnapshotID[:12], pickedSnap.Time.Format(time.RFC3339))
	fmt.Fprintf(w, "  apply       : %v\n", *applyFlag)
	confirm, err := promptLine(w, r, "Type 'yes' to dispatch (anything else aborts): ")
	if err != nil {
		return nil, false, err
	}
	if strings.TrimSpace(strings.ToLower(confirm)) != "yes" {
		return picked, false, nil
	}
	return picked, true, nil
}

func buildRestoreParams(
	jobID, snapshotID, resolvedID, resolvedName string,
	applyFlag bool,
	picked *models.BackupDestination,
) map[string]any {
	params := map[string]any{
		"job_id":               jobID,
		"manifest_snapshot_id": snapshotID,
		"target_user_id":       resolvedID,
		"target_username":      resolvedName,
		"overwrite":            true,
		"apply_staged":         applyFlag,
		"repo_url":             picked.URL,
		"destination_kind":     picked.Kind,
		"sftp":                 backupwrapperhelpers.SFTPWireParams(picked),
	}
	if picked.CredentialsRef != nil {
		params["credentials_ref"] = *picked.CredentialsRef
	}
	if picked.Kind == models.BackupDestinationKindSFTP {
		if s := picked.ExtraOptionsTyped().SFTP; s != nil {
			params["sftp"] = map[string]any{
				"host":     s.Host,
				"user":     s.User,
				"port":     s.Port,
				"path":     s.Path,
				"auth":     s.Auth,
				"key_path": s.KeyPath,
			}
		}
	}
	return params
}

// promptInt reads a numeric pick from r constrained to [lo, hi].
// Returns an error if the input parses non-numeric (caller can fall
// back to a string-parse, e.g. snapshot pick supports "L").
func promptInt(w interface{ Write([]byte) (int, error) }, r *bufio.Reader, label string, lo, hi int) (int, error) {
	fmt.Fprint(w, label)
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return 0, err
	}
	s := strings.TrimSpace(line)
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid number %q", s)
	}
	if n < lo || n > hi {
		return 0, fmt.Errorf("out of range: %d (need %d..%d)", n, lo, hi)
	}
	return n, nil
}

// getUsernameFromMeta extracts username from AccountMetadata with nil checking.
// Returns empty string if username is not available.
func getUsernameFromMeta(meta *internalbackup.AccountMetadata) string {
	if meta == nil || meta.User.Username == nil {
		return ""
	}
	return *meta.User.Username
}

// provisionRestoredCronTimers creates systemd timers for all enabled cron jobs
// in the restored account. Follows the cronApplyOne pattern from reconciler.
// A job that runs the account's shell script gets no timer while the
// account's package has no SSH (GH #2290); its id is returned in skipped,
// and the reconciler installs the timer once the package includes SSH.
var (
	errRestoreCronHeld            = errors.New("the account is suspended or contained; the reconciler installs them once neither holds")
	errRestoreCronStateUnreadable = errors.New("account state unreadable")
)

func errRestoreOwnerMissing(u *models.User) error {
	if u == nil {
		return errors.New("owner not found")
	}
	return nil
}

// restoreCronAgent builds the agent client the timers are provisioned with;
// a variable so tests can inject a fake.
var restoreCronAgent = func() interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
} {
	return agent.NewClient(agent.Config{Timeout: 30 * time.Second})
}

func provisionRestoredCronTimers(ctx context.Context, userID, username string, deps backupmetadata.Deps, pkgs cronops.PackageFinder, containments repository.AccountContainmentRepository) (skipped []string, err error) {
	if deps.CronJobs == nil {
		return nil, fmt.Errorf("cron job repository not available")
	}

	// Get all cron jobs for the restored user
	jobs, err := deps.CronJobs.ListByUserID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list cron jobs: %w", err)
	}

	// Filter to enabled jobs only
	enabledJobs := make([]*models.CronJob, 0, len(jobs))
	for i := range jobs {
		if jobs[i].Enabled {
			enabledJobs = append(enabledJobs, jobs[i])
		}
	}

	if len(enabledJobs) == 0 {
		return nil, nil // No enabled jobs to provision
	}

	// A suspended or cron-contained account gets no timers (a restore is how
	// a contained account is cleaned); the reconciler installs them once
	// neither holds. Any doubt about either state means no install.
	if deps.Users == nil || containments == nil {
		return nil, fmt.Errorf("%w (not wired)", errRestoreCronStateUnreadable)
	}
	owner, uErr := deps.Users.FindByID(ctx, userID)
	if uErr != nil || owner == nil {
		return nil, fmt.Errorf("%w (%v)", errRestoreCronStateUnreadable, errors.Join(uErr, errRestoreOwnerMissing(owner)))
	}
	held, cErr := containops.CronHeld(ctx, containments, userID)
	if cErr != nil {
		return nil, fmt.Errorf("%w (%v)", errRestoreCronStateUnreadable, cErr)
	}
	if owner.Suspended || held {
		return nil, errRestoreCronHeld
	}

	// Build owned docroots list for security context
	var docroots []string
	if deps.Domains != nil {
		domains, _, err := deps.Domains.ListByUserID(ctx, userID, repository.ListOptions{Limit: 1000})
		if err != nil {
			return nil, fmt.Errorf("list domains for docroots: %w", err)
		}
		docroots = make([]string, 0, len(domains))
		for _, d := range domains {
			if d.DocRoot != "" {
				docroots = append(docroots, d.DocRoot)
			}
		}
	}

	// Create agent client for provisioning
	ag := restoreCronAgent()
	pol := cronops.ShellPolicy(ctx, deps.Users, pkgs, userID, false)

	// Provision each enabled cron job
	for _, job := range enabledJobs {
		if !pol.ShellScripts && cronvalidate.UsesShell(job.Command) {
			skipped = append(skipped, job.ID)
			continue
		}
		agentCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := ag.Call(agentCtx, "cron.apply", map[string]any{
			"user_id":             userID,
			"username":            username,
			"job_id":              job.ID,
			"name":                job.Name,
			"command":             job.Command,
			"schedule":            job.Schedule,
			"owned_docroots":      docroots,
			"allow_shell_scripts": pol.ShellScripts,
		})
		cancel()
		if err != nil {
			return skipped, fmt.Errorf("provision cron timer %s (%s): %w", job.ID, job.Name, err)
		}
	}

	return skipped, nil
}

// drTargetFinder is the one lookup checkDRTargetName needs.
type drTargetFinder interface {
	FindByID(ctx context.Context, id string) (*models.User, error)
}

// checkDRTargetName gates the disaster-recovery restore (--target-user-id +
// --target-username) before the agent runs. A missing row is rebuilt, so its
// name must pass the new-account rules; an existing row must already carry exactly that name. Any
// other lookup error fails closed: the name check cannot be skipped by a
// database that does not answer.
func checkDRTargetName(ctx context.Context, users drTargetFinder, targetUserID, targetUsername string) error {
	row, err := users.FindByID(ctx, targetUserID)
	switch {
	case err == nil:
		if row == nil || row.Username == nil || *row.Username != targetUsername {
			have := ""
			if row != nil && row.Username != nil {
				have = *row.Username
			}
			return fmt.Errorf("restore: target user %q has the account name %q, not %q", targetUserID, have, targetUsername)
		}
		return nil
	case errors.Is(err, repository.ErrNotFound):
		if verr := userops.ValidateNewUsername(targetUsername); verr != nil {
			return fmt.Errorf("restore: the account name %q is not allowed: %w", targetUsername, verr)
		}
		if accountguard.IsReservedNewAccountName(targetUsername) {
			return fmt.Errorf("restore: the account name %q is not allowed: %w: reserved account name", targetUsername, userops.ErrInvalidUsername)
		}
		return nil
	default:
		return fmt.Errorf("restore: look up target user %q: %w", targetUserID, err)
	}
}
