package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"gorm.io/gorm"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/mailaddr"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ids"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/cpanel"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

var virtualminSourceUserName = regexp.MustCompile(`^[a-z_][a-z0-9._-]{0,31}$`)
var virtualminHomeSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var parseVirtualminTarball = cpanel.ParseTarball

func virtualminParsed(extractDir string, job *models.MigrationJob, target string) (*cpanel.ParsedTarball, error) {
	if job == nil {
		return nil, fmt.Errorf("security: virtualmin migration job is nil")
	}
	if job.SourceUser == "." || job.SourceUser == ".." || !virtualminSourceUserName.MatchString(job.SourceUser) {
		return nil, fmt.Errorf("security: invalid virtualmin source account %q", job.SourceUser)
	}
	tar := filepath.Join("/var/lib/jabali-migrations", job.ID, "cpmove-"+job.SourceUser+".tar.gz")
	parsed, err := parseVirtualminTarball(tar, extractDir)
	if err != nil {
		return nil, err
	}
	if parsed.SourceUser != job.SourceUser {
		return nil, fmt.Errorf("security: virtualmin archive account %q does not match job source account %q", parsed.SourceUser, job.SourceUser)
	}
	base := filepath.Join(extractDir, "cpmove-"+job.SourceUser)
	parsed.ServiceHostnames = []string{"admin"}
	parsed.DocRoots = make(map[string]string)
	if raw, err := os.ReadFile(filepath.Join(base, "domains-paths.txt")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			parts := strings.SplitN(strings.TrimSpace(line), "\t", 2)
			if len(parts) != 2 {
				continue
			}
			dom := domainops.NormalizeDomainName(parts[0])
			if domainops.ValidateDomainName(dom) != nil {
				continue
			}
			parsed.DomainNames = append(parsed.DomainNames, dom)
			parsed.DocRoots[dom] = filepath.Join("/home", target, "domains", dom, "public_html")
		}
	}
	allowed := map[string]bool{"home_unexpected": true, "ssl_skipped": true, "alias_skipped": true, "postgres_skipped": true, "forwarder_target_skipped": true, "zone_missing": true, "mailbox_hash_skipped": true, "db_user_hash_unavailable": true}
	if raw, err := os.ReadFile(filepath.Join(base, "notes.txt")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			parts := strings.SplitN(line, "\t", 2)
			if len(parts) != 2 || !allowed[parts[0]] {
				continue
			}
			detail := virtualminNoteDetail(parts[1])
			parsed.Skipped = append(parsed.Skipped, "virtualmin_"+parts[0]+":"+detail)
		}
	}
	return parsed, nil
}

type virtualminAliasDeps struct {
	Domains repository.DomainRepository
	Aliases repository.WebDomainAliasRepository
	Check   func(ctx context.Context, dom *models.Domain, hostname string) (string, error)
	// RestoreAliasCheck checks reserved names and collisions, but not cross-tenant suffixes.
	Suffix func(ctx context.Context, name, ownerID string) (string, bool, error)
	Now    func() time.Time
}

func newVirtualminAliasDeps(db *gorm.DB) virtualminAliasDeps {
	domains := repository.NewDomainRepository(db)
	aliases := repository.NewWebDomainAliasRepository(db)
	return virtualminAliasDeps{
		Domains: domains,
		Aliases: aliases,
		Check:   api.RestoreAliasCheck(domains, aliases, repository.NewServerSettingsRepository(db), repository.NewSharedCertificateRepository(db)),
		Suffix: func(ctx context.Context, name, ownerID string) (string, bool, error) {
			return domainops.CrossTenantSuffixCollision(ctx, domains, name, ownerID)
		},
		Now: time.Now,
	}
}

func virtualminImportAliases(ctx context.Context, d virtualminAliasDeps, parsed *cpanel.ParsedTarball, targetUserID string) []string {
	if parsed == nil || !virtualminSourceUserName.MatchString(parsed.SourceUser) {
		return nil
	}
	f, err := os.Open(filepath.Join(parsed.ExtractDir, "cpmove-"+parsed.SourceUser, "aliases.txt"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return []string{"virtualmin_aliases: could not open aliases.txt"}
	}
	defer f.Close()

	var notes, created []string
	scanner := bufio.NewScanner(f)
	for line := 0; line < 500 && scanner.Scan(); line++ {
		alias, real, ok := strings.Cut(strings.ToLower(scanner.Text()), "\t")
		if !ok || alias == real || domainops.ValidateDomainName(alias) != nil || domainops.ValidateDomainName(real) != nil {
			continue
		}
		prefix := "virtualmin_alias_not_created:" + alias + ": "
		dom, err := d.Domains.FindByName(ctx, real)
		if err != nil || dom == nil || dom.UserID != targetUserID {
			notes = append(notes, prefix+"target domain not imported for this account")
			continue
		}
		host, err := d.Check(ctx, dom, alias)
		if err != nil {
			notes = append(notes, prefix+virtualminNoteDetail(err.Error()))
			continue
		}
		_, clash, err := d.Suffix(ctx, host, targetUserID)
		if err != nil {
			notes = append(notes, prefix+"ownership check failed")
			continue
		}
		if clash {
			notes = append(notes, prefix+"under another account's domain")
			continue
		}

		// The administrator vouches for each imported alias just as for its domain.
		row := &models.WebDomainAlias{ID: ids.NewULID(), DomainID: dom.ID, Hostname: host}
		if err := domainops.ApplyOwnershipDecision(&row.OwnershipState,
			domainops.OwnershipDecision{Verified: true, Method: models.OwnershipMethodMigration}, d.Now().UTC()); err != nil {
			notes = append(notes, prefix+"could not record ownership")
			continue
		}
		if err := d.Aliases.Create(ctx, row); err != nil {
			notes = append(notes, prefix+"create failed")
			continue
		}
		created = append(created, host+"→"+real)
	}
	notCreated := len(notes)
	if scanner.Err() != nil {
		notes = append(notes, "virtualmin_aliases: could not read aliases.txt")
	}
	if len(created)+notCreated == 0 {
		return notes
	}
	names := ""
	if len(created) > 0 {
		names = " (" + strings.Join(created, ", ") + ")"
	}
	return append(notes, fmt.Sprintf("virtualmin_aliases: created=%d%s not_created=%d", len(created), names, notCreated))
}

func virtualminReportNotes(p *cpanel.ParsedTarball) []string {
	if p == nil {
		return nil
	}
	notes := make([]string, 0, len(p.Skipped))
	for _, note := range p.Skipped {
		if strings.HasPrefix(note, "virtualmin_") {
			notes = append(notes, note)
		}
	}
	return notes
}

func virtualminNoteDetail(s string) string {
	detail := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if len(detail) > 200 {
		detail = strings.ToValidUTF8(detail[:200], "")
	}
	return detail
}

func virtualminMailStage(ctx context.Context, p *cpanelRunPayload, job *models.MigrationJob, mailOn, preserveCredentials bool, call agent.AgentInterface, warnings *[]string) bool {
	base := filepath.Join(p.parsed.ExtractDir, "cpmove-"+p.parsed.SourceUser)
	shadow := filepath.Join(base, "mail-shadow")
	shadowSet := false
	if mailOn && preserveCredentials {
		if st, err := os.Lstat(shadow); err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0 {
			p.parsed.MailShadowDir = shadow
			shadowSet = true
		} else {
			_ = os.RemoveAll(shadow)
		}
	} else {
		_ = os.RemoveAll(shadow)
	}
	if !mailOn {
		return shadowSet
	}
	raw, err := os.ReadFile(filepath.Join(base, "mail-paths.txt"))
	if err != nil {
		return shadowSet
	}
	domains := map[string]bool{}
	for _, d := range p.parsed.DomainNames {
		domains[d] = true
	}
	for _, z := range p.parsed.ZoneFiles {
		domains[strings.TrimSuffix(filepath.Base(z), ".db")] = true
	}
	destRoot := filepath.Join("/home", p.targetUsername, "mail")
	copied := 0
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), "\t", 2)
		if len(parts) != 2 {
			continue
		}
		addr, srcPath := parts[0], parts[1]
		refuse := func() {
			p.criticals = append(p.criticals, fmt.Sprintf("security: mail source %q for %q refused", srcPath, addr))
		}
		local, domain, err := mailaddr.Canonicalise(addr)
		if err != nil || strings.HasPrefix(local, ".") || !domains[domain] {
			refuse()
			continue
		}
		if filepath.Clean(srcPath) != srcPath {
			refuse()
			continue
		}
		srcRoot := ""
		owner := "/home/" + p.parsed.SourceUser + "/Maildir"
		if srcPath != owner {
			prefix := "/home/" + p.parsed.SourceUser + "/homes/"
			if !strings.HasPrefix(srcPath, prefix) || !strings.HasSuffix(srcPath, "/Maildir") {
				refuse()
				continue
			}
			seg := strings.TrimSuffix(strings.TrimPrefix(srcPath, prefix), "/Maildir")
			if !virtualminHomeSegment.MatchString(seg) || srcPath != prefix+seg+"/Maildir" {
				refuse()
				continue
			}
			srcRoot = "/home/" + p.parsed.SourceUser + "/homes"
		}
		dest := filepath.Join(destRoot, domain, local)
		if filepath.Clean(dest) != dest || !strings.HasPrefix(dest, destRoot+"/") || len(strings.Split(strings.TrimPrefix(dest, destRoot+"/"), "/")) != 2 {
			refuse()
			continue
		}
		params := map[string]any{"port": srcSSHPort(job), "job_id": job.ID, "src_account": p.parsed.SourceUser, "host": job.SourceHost, "ssh_user": migrationSSHUser(job), "secret_path": fmt.Sprintf("/etc/jabali-panel/migration-secrets/%s.env", job.ID), "expected_host_key": job.ExpectedHostKey, "src_path": srcPath, "dest_path": dest, "dest_user": p.targetUsername}
		if srcRoot != "" {
			params["src_root"] = srcRoot
		}
		resp, callErr := call.Call(ctx, "migration.rsync_remote_home", params)
		if callErr != nil {
			*warnings = append(*warnings, fmt.Sprintf("mail_rsync: %s: %v", addr, callErr))
			continue
		}
		if note := rsyncPartialNote("mail_rsync: "+addr, resp); note != "" {
			*warnings = append(*warnings, note)
		}
		copied++
	}
	if copied > 0 {
		p.parsed.MailRoot = destRoot
		*warnings = append(*warnings, fmt.Sprintf("mail: rsynced %d maildir(s) -> %s (Virtualmin)", copied, destRoot))
	}
	return shadowSet
}
