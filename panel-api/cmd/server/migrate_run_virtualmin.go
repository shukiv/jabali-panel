package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/mailaddr"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/domainops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate/cpanel"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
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
			detail := stripVirtualminControls(parts[1])
			if len(detail) > 200 {
				detail = strings.ToValidUTF8(detail[:200], "")
			}
			parsed.Skipped = append(parsed.Skipped, "virtualmin_"+parts[0]+":"+detail)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(base, "aliases.txt")); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			parts := strings.SplitN(line, "\t", 2)
			if len(parts) != 2 {
				continue
			}
			alias, real := parts[0], parts[1]
			if domainops.ValidateDomainName(alias) == nil && domainops.ValidateDomainName(real) == nil {
				parsed.Skipped = append(parsed.Skipped, "virtualmin_alias_not_imported:"+alias+"->"+real)
			}
		}
	}
	return parsed, nil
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

func stripVirtualminControls(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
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
