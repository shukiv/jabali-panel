package virtualmin

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
)

var (
	backupIDRe      = regexp.MustCompile(`^[0-9]{1,20}$`)
	backupDBUserRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	backupUnixRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]{0,127}$`)
	backupArchiveRe = regexp.MustCompile(`^/tmp/cpmove-[A-Za-z0-9]{10}$`)
)

type backupPlan struct {
	user, primary, contact string
	homeOK                 bool
	domains                []backupDomain
	aliases                []backupAlias
	dbs                    []string
	dbUser                 string
	mail                   []backupMail
	shadows                []backupShadow
	owners                 map[string]bool
	forwarders             []backupForwarder
	notes                  []backupNote
}
type backupDomain struct{ name, id, docroot, cert, key, ca string }
type backupAlias struct{ name, real string }
type backupMail struct{ address, path string }
type backupShadow struct{ domain, local, unix, address string }
type backupForwarder struct {
	domain, address string
	targets         []string
}
type backupNote struct{ code, detail string }

func collectBackupPlan(ctx context.Context, s *session, user string) (*backupPlan, error) {
	out, err := s.command(ctx, "list-domains", "--user", shellSingleQuote(user), "--multiline")
	if err != nil {
		return nil, err
	}
	blocks, err := parseText(string(out))
	if err != nil {
		return nil, errors.New("could not parse source domains")
	}
	p := &backupPlan{user: user, owners: map[string]bool{}}
	var top []block
	var subs []block
	var aliasBlocks []block
	for _, b := range blocks {
		if b.Fields["Username"] != user || !validDomain(b.Name) {
			continue
		}
		switch b.Fields["Type"] {
		case "Top-level server":
			top = append(top, b)
		case "Sub-server":
			subs = append(subs, b)
		case "Alias":
			aliasBlocks = append(aliasBlocks, b)
		}
	}
	if len(top) != 1 {
		return nil, errors.New("the account has no single top-level server")
	}
	p.primary = top[0].Name
	p.homeOK = top[0].Fields["Home directory"] == "/home/"+user
	if !p.homeOK {
		p.notes = append(p.notes, backupNote{"home_unexpected", ""})
	}
	all := append([]block{top[0]}, subs...)
	for _, b := range all {
		d := backupDomain{name: b.Name, id: b.Fields["ID"]}
		if p.homeOK && safeHomePath(b.Fields["HTML directory"], user) {
			d.docroot = b.Fields["HTML directory"]
		}
		if !backupIDRe.MatchString(d.id) {
			p.notes = append(p.notes, backupNote{"ssl_skipped", b.Name})
		} else {
			cert, key, ca := b.Fields["SSL cert file"], b.Fields["SSL key file"], b.Fields["SSL CA file"]
			validSSL := func(path, leaf string) bool {
				return path == "/etc/ssl/virtualmin/"+d.id+"/"+leaf || (p.homeOK && safeHomePath(path, user))
			}
			if cert != "" || key != "" || ca != "" {
				if cert != "" && key != "" && validSSL(cert, "ssl.cert") && validSSL(key, "ssl.key") && (ca == "" || validSSL(ca, "ssl.ca")) {
					d.cert, d.key, d.ca = cert, key, ca
				} else {
					p.notes = append(p.notes, backupNote{"ssl_skipped", b.Name})
				}
			}
		}
		p.domains = append(p.domains, d)
		if b.Name == top[0].Name {
			p.contact = b.Fields["Contact email"]
			if !validEmail(p.contact) {
				p.contact = ""
			}
			p.dbUser = b.Fields["Username for mysql"]
		}
	}
	known := map[string]bool{}
	for _, d := range p.domains {
		known[d.name] = true
	}
	for _, b := range aliasBlocks {
		real := b.Fields["Real domain"]
		if known[real] {
			p.aliases = append(p.aliases, backupAlias{b.Name, real})
		} else {
			p.notes = append(p.notes, backupNote{"alias_skipped", b.Name})
		}
	}
	if !backupDBUserRe.MatchString(p.dbUser) || strings.EqualFold(p.dbUser, "root") || strings.EqualFold(p.dbUser, "mysql") || strings.EqualFold(p.dbUser, "mariadb.sys") || strings.EqualFold(p.dbUser, "debian-sys-maint") {
		p.dbUser = ""
	}
	seenMail, seenDB := map[string]bool{}, map[string]bool{}
	for _, d := range p.domains {
		usersOut, e := s.command(ctx, "list-users", "--domain", shellSingleQuote(d.name), "--multiline", "--include-owner")
		if e != nil {
			return nil, e
		}
		users, e := parseText(string(usersOut))
		if e != nil {
			return nil, errors.New("could not parse source mailboxes")
		}
		for _, u := range users {
			addr := u.Fields["Email address"]
			local, dom, ok := strings.Cut(addr, "@")
			if !ok || !validEmail(addr) || !strings.EqualFold(dom, d.name) || seenMail[strings.ToLower(addr)] {
				continue
			}
			seenMail[strings.ToLower(addr)] = true
			if u.Fields["Mail storage type"] == "Maildir" && p.homeOK && safeHomePath(u.Fields["Mail location"], user) {
				p.mail = append(p.mail, backupMail{addr, u.Fields["Mail location"]})
			}
			if u.Fields["User type"] == "Server owner" {
				p.owners[strings.ToLower(addr)] = true
				continue
			}
			unix := u.Fields["Unix username"]
			if backupUnixRe.MatchString(unix) && unix != user && !migrate.IsReservedAccount(unix) {
				p.shadows = append(p.shadows, backupShadow{d.name, local, unix, addr})
			}
		}
		dbOut, e := s.command(ctx, "list-databases", "--domain", shellSingleQuote(d.name), "--multiline")
		if e != nil {
			return nil, e
		}
		dbs, e := parseText(string(dbOut))
		if e != nil {
			return nil, errors.New("could not parse source databases")
		}
		for _, db := range dbs {
			typ := strings.ToLower(db.Fields["Type"])
			if typ == "postgres" {
				p.notes = append(p.notes, backupNote{"postgres_skipped", postgresSkippedDetail(db.Name)})
				continue
			}
			if typ == "mysql" && dbNameRe.MatchString(db.Name) && !seenDB[db.Name] {
				seenDB[db.Name] = true
				p.dbs = append(p.dbs, db.Name)
			}
		}
		aliasOut, e := s.command(ctx, "list-aliases", "--domain", shellSingleQuote(d.name), "--multiline")
		if e != nil {
			return nil, e
		}
		for _, f := range parseForwarderBlocks(string(aliasOut)) {
			local, dom, ok := strings.Cut(f.name, "@")
			if !ok || !validEmail(f.name) || !strings.EqualFold(dom, d.name) {
				continue
			}
			var targets []string
			for _, target := range f.targets {
				if validEmail(target) {
					targets = append(targets, target)
				} else {
					p.notes = append(p.notes, backupNote{"forwarder_target_skipped", f.name})
				}
			}
			if len(targets) == 0 {
				continue
			}
			role := strings.ToLower(local)
			if roleAlias(role) && allOwners(targets, p.owners) {
				continue
			}
			p.forwarders = append(p.forwarders, backupForwarder{d.name, f.name, targets})
		}
	}
	return p, nil
}

func postgresSkippedDetail(name string) string {
	if dbNameRe.MatchString(name) {
		return name
	}
	return ""
}

type forwarderBlock struct {
	name    string
	targets []string
}

func parseForwarderBlocks(raw string) []forwarderBlock {
	var out []forwarderBlock
	var cur *forwarderBlock
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "    ") {
			k, v, ok := strings.Cut(strings.TrimLeft(line, " "), ": ")
			if ok && k == "To" && cur != nil {
				cur.targets = append(cur.targets, strings.TrimSpace(v))
			}
			continue
		}
		out = append(out, forwarderBlock{name: strings.TrimSpace(line)})
		cur = &out[len(out)-1]
	}
	return out
}
func roleAlias(s string) bool {
	return s == "postmaster" || s == "webmaster" || s == "abuse" || s == "hostmaster"
}
func allOwners(xs []string, owners map[string]bool) bool {
	for _, x := range xs {
		if !owners[strings.ToLower(x)] {
			return false
		}
	}
	return true
}

func (p *backupPlan) validate() error {
	if p == nil || !validUsername(p.user) || !validDomain(p.primary) {
		return fmt.Errorf("invalid backup plan")
	}
	return nil
}
