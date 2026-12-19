// Package virtualmin discovers hosted accounts over Virtualmin's read-only CLI.
package virtualmin

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/migrate"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

var (
	usernameRe = regexp.MustCompile(`^[a-z_][a-z0-9._-]{0,31}$`)
	domainRe   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)
	phpVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)
	dbNameRe   = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
	mailLocal  = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}$`)
)

const filteredOutputSed = `/^[[:space:]]+[^:]*([Pp][Aa][Ss][Ss]|[Ss][Ee][Cc][Rr][Ee][Tt]|[Tt][Oo][Kk][Ee][Nn]|[Hh][Aa][Ss][Hh]|[Cc][Rr][Yy][Pp][Tt])[^:]*:/d`

type Discoverer struct {
	AllowPrivate   bool
	Port           int
	CommandTimeout time.Duration
}

func New() *Discoverer { return &Discoverer{Port: 22, CommandTimeout: 30 * time.Second} }

var _ migrate.Discoverer = (*Discoverer)(nil)
var _ migrate.AllowPrivateSetter = (*Discoverer)(nil)
var _ migrate.PortSetter = (*Discoverer)(nil)

func (d *Discoverer) SetAllowPrivate(b bool) { d.AllowPrivate = b }
func (d *Discoverer) SetPort(p int) {
	if p >= 1 && p <= 65535 {
		d.Port = p
	}
}

type runnerFunc func(context.Context, time.Duration, string) ([]byte, error)
type stdinRunnerFunc func(context.Context, time.Duration, string, string) ([]byte, error)

type session struct {
	client         *ssh.Client
	connectedUser  string
	host           string
	commandTimeout time.Duration
	run            runnerFunc
	runStdin       stdinRunnerFunc
}

func (s *session) Kind() string { return models.MigrationSourceVirtualmin }

func (d *Discoverer) Connect(ctx context.Context, host, user string, secret migrate.SecretRef) (migrate.Session, error) {
	port := d.Port
	if port == 0 {
		port = 22
	}
	auth, err := loadSecret(secret.Path)
	if err != nil {
		return nil, fmt.Errorf("virtualmin.Connect: load secret: %w", err)
	}
	cfg := &ssh.ClientConfig{User: user, Auth: auth, HostKeyCallback: migrate.PinningHostKeyCallback(secret.ExpectedHostKey), HostKeyAlgorithms: migrate.HostKeyAlgorithms(), Timeout: 15 * time.Second}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	c, ch, reqs, err := migrate.SSHHandshake(func() (net.Conn, error) {
		return migrate.DialTCP(ctx, host, port, d.AllowPrivate, 15*time.Second)
	}, addr, cfg, secret.ExpectedHostKey)
	var dialErr *migrate.DialError
	if errors.As(err, &dialErr) {
		return nil, fmt.Errorf("virtualmin.Connect: tcp dial %s: %w", addr, dialErr.Err)
	}
	if err != nil {
		if strings.Contains(err.Error(), "unable to authenticate") || strings.Contains(err.Error(), "no supported methods remain") {
			return nil, fmt.Errorf("virtualmin.Connect: source SSH server rejected the credentials for user %q — check the password or key is correct for that user, that the user exists on the source, and note the server may have PasswordAuthentication=no (upload an SSH PRIVATE KEY in the wizard's Connection step instead): %w", user, err)
		}
		return nil, fmt.Errorf("virtualmin.Connect: ssh handshake: %w", err)
	}
	client := ssh.NewClient(c, ch, reqs)
	s := &session{client: client, connectedUser: user, host: host, commandTimeout: d.CommandTimeout}
	s.run = s.sshRun
	s.runStdin = s.sshRunStdin
	if _, err := s.command(ctx, "list-domains", "--toplevel", "--name-only"); err != nil {
		_ = client.Close()
		return nil, errors.New("Virtualmin probe failed: connect as root on a server with Virtualmin installed")
	}
	return s, nil
}

// command is the only path to remote execution. Arguments are package-fixed
// words or already validated values quoted as individual shell arguments.
func (s *session) command(ctx context.Context, subcommand string, args ...string) ([]byte, error) {
	remote := fmt.Sprintf("export LC_ALL=C; out=$(virtualmin %s 2>&1); rc=$?; printf '%%s\\n' \"$out\" | sed -E '%s'; exit $rc", strings.Join(append([]string{subcommand}, args...), " "), filteredOutputSed)
	out, err := s.run(ctx, s.commandTimeout, remote)
	if err == nil {
		return out, nil
	}
	status := 1
	var statusErr *commandStatusError
	if errors.As(err, &statusErr) {
		status = statusErr.status
	}
	return nil, fmt.Errorf("virtualmin %s: exit %d", subcommand, status)
}

type commandStatusError struct{ status int }

func (e *commandStatusError) Error() string { return "remote command failed" }

func (d *Discoverer) ListAccounts(ctx context.Context, raw migrate.Session) ([]migrate.AccountSummary, error) {
	s, ok := raw.(*session)
	if !ok {
		return nil, errors.New("virtualmin.ListAccounts: wrong session type")
	}
	out, err := s.command(ctx, "list-domains", "--toplevel", "--simple-multiline")
	if err != nil {
		return nil, err
	}
	blocks, err := parseText(string(out))
	if err != nil {
		return nil, fmt.Errorf("virtualmin ListAccounts: parse domain blocks: %w", err)
	}
	disabledOut, err := s.command(ctx, "list-domains", "--toplevel", "--disabled", "--name-only")
	if err != nil {
		return nil, err
	}
	disabled := make(map[string]bool)
	for _, line := range strings.Split(string(disabledOut), "\n") {
		name := strings.TrimSpace(line)
		if validDomain(name) {
			disabled[name] = true
		}
	}
	seen := make(map[string]bool)
	accounts := make([]migrate.AccountSummary, 0, len(blocks))
	for _, b := range blocks {
		owner := b.Fields["Username"]
		if !validUsername(owner) || migrate.IsReservedAccount(owner) || seen[owner] || !validDomain(b.Name) {
			continue
		}
		seen[owner] = true
		var used int64
		if n, e := strconv.ParseInt(strings.TrimSpace(b.Fields["Server byte quota used"]), 10, 64); e == nil && n >= 0 {
			used = n
		}
		email := b.Fields["Contact email"]
		if !validEmail(email) {
			email = ""
		}
		accounts = append(accounts, migrate.AccountSummary{ID: owner, Login: owner, Domain: b.Name, Email: email, Suspended: disabled[b.Name], BytesTotal: used})
	}
	return accounts, nil
}

func (d *Discoverer) DescribeAccount(ctx context.Context, raw migrate.Session, accountID string) (*migrate.AccountManifest, error) {
	if !validUsername(accountID) || migrate.IsReservedAccount(accountID) {
		return nil, errors.New("virtualmin.DescribeAccount: invalid account id")
	}
	s, ok := raw.(*session)
	if !ok {
		return nil, errors.New("virtualmin.DescribeAccount: wrong session type")
	}
	out, err := s.command(ctx, "list-domains", "--user", shellSingleQuote(accountID), "--multiline")
	if err != nil {
		return nil, err
	}
	domainBlocks, err := parseText(string(out))
	if err != nil {
		return nil, fmt.Errorf("virtualmin DescribeAccount: parse domain blocks: %w", err)
	}
	m := &migrate.AccountManifest{SchemaVersion: migrate.ManifestSchemaVersion, Source: migrate.SourceRef{Kind: models.MigrationSourceVirtualmin, Host: s.host, User: accountID}, Domains: []migrate.DomainSpec{}, Mailboxes: []migrate.MailboxSpec{}, Databases: []migrate.DatabaseSpec{}, DNSZones: []migrate.DNSZoneSpec{}, Cron: []migrate.CronSpec{}, SSH: []migrate.SSHKeySpec{}, Apps: []migrate.AppSpec{}}
	var owned []block
	for _, b := range domainBlocks {
		if b.Fields["Username"] != accountID {
			m.Warnings = append(m.Warnings, migrate.Warning{Code: "foreign_owner", Detail: "domain owner"})
			continue
		}
		if !validDomain(b.Name) {
			m.Warnings = append(m.Warnings, migrate.Warning{Code: "invalid_domain", Detail: "domain name"})
			continue
		}
		owned = append(owned, b)
	}
	if len(owned) == 0 {
		return m, nil
	}
	homeUnexpected := false
	for _, b := range owned {
		home := b.Fields["Home directory"]
		switch b.Fields["Type"] {
		case "Top-level server":
			if home != filepath.Join("/home", accountID) {
				homeUnexpected = true
			}
		case "Sub-server", "Alias":
			want := filepath.Join("/home", accountID, "domains", b.Name)
			if home != want && !(filepath.IsAbs(home) && filepath.Clean(home) == home && strings.HasPrefix(home, filepath.Join("/home", accountID)+string(filepath.Separator))) {
				m.Warnings = append(m.Warnings, migrate.Warning{Code: "unexpected_home", Detail: "Home directory"})
			}
		}
	}
	if homeUnexpected {
		m.Warnings = append(m.Warnings, migrate.Warning{Code: "unexpected_home", Detail: "Home directory"})
	}
	for _, b := range owned {
		typ := b.Fields["Type"]
		if typ != "Top-level server" && typ != "Sub-server" && typ != "Alias" {
			continue
		}
		dom := migrate.DomainSpec{Name: b.Name, IsPrimary: typ == "Top-level server"}
		php := b.Fields["PHP version"]
		if phpVersion.MatchString(php) {
			dom.PHPVer, dom.HasPHP = php, true
		}
		if !homeUnexpected {
			path := b.Fields["HTML directory"]
			if path != "" {
				if safeHomePath(path, accountID) {
					dom.DocRoot = path
				} else {
					m.Warnings = append(m.Warnings, migrate.Warning{Code: "path_outside_home", Detail: "HTML directory"})
				}
			}
		}
		m.Domains = append(m.Domains, dom)
	}
	for _, b := range owned {
		if b.Fields["Type"] == "Alias" {
			continue
		}
		usersOut, err := s.command(ctx, "list-users", "--domain", shellSingleQuote(b.Name), "--multiline", "--include-owner")
		if err != nil {
			return nil, err
		}
		users, err := parseText(string(usersOut))
		if err != nil {
			return nil, fmt.Errorf("virtualmin DescribeAccount: parse user blocks: %w", err)
		}
		for _, u := range users {
			address := u.Fields["Email address"]
			if address == "" {
				continue
			}
			if !validEmail(address) {
				m.Warnings = append(m.Warnings, migrate.Warning{Code: "invalid_email", Detail: "Email address"})
				continue
			}
			if u.Fields["Databases"] != "" {
				m.Warnings = append(m.Warnings, migrate.Warning{Code: "db_user_skipped", Detail: address})
			}
			if u.Fields["Mail storage type"] != "Maildir" {
				continue
			}
			if mailboxSeen(m.Mailboxes, address) {
				continue
			}
			mailPath := u.Fields["Mail location"]
			if homeUnexpected {
				continue
			}
			if !safeHomePath(mailPath, accountID) {
				m.Warnings = append(m.Warnings, migrate.Warning{Code: "path_outside_home", Detail: "Mail location"})
				continue
			}
			m.Mailboxes = append(m.Mailboxes, migrate.MailboxSpec{Address: address, MaildirPath: mailPath})
		}
		dbOut, err := s.command(ctx, "list-databases", "--domain", shellSingleQuote(b.Name), "--multiline")
		if err != nil {
			return nil, err
		}
		dbs, err := parseText(string(dbOut))
		if err != nil {
			return nil, fmt.Errorf("virtualmin DescribeAccount: parse database blocks: %w", err)
		}
		for _, db := range dbs {
			if strings.EqualFold(db.Fields["Type"], "postgres") {
				m.Warnings = append(m.Warnings, migrate.Warning{Code: "postgres_unsupported", Detail: "database type"})
				continue
			}
			if !strings.EqualFold(db.Fields["Type"], "mysql") {
				continue
			}
			if !dbNameRe.MatchString(db.Name) {
				m.Warnings = append(m.Warnings, migrate.Warning{Code: "invalid_database", Detail: "database name"})
				continue
			}
			if databaseSeen(m.Databases, db.Name) {
				continue
			}
			var size int64
			if n, e := strconv.ParseInt(strings.TrimSpace(db.Fields["Byte size"]), 10, 64); e == nil && n >= 0 {
				size = n
			}
			m.Databases = append(m.Databases, migrate.DatabaseSpec{Engine: "mysql", Name: db.Name, GrantUser: accountID, Bytes: size})
			m.Sizes.DBsBytes += size
		}
	}
	if len(m.Mailboxes) > 0 {
		m.Warnings = append(m.Warnings, migrate.Warning{Code: "mail_password_reset", Detail: "Virtualmin on Debian 12+ stores mail passwords as yescrypt, which the Jabali mail server cannot verify: mailboxes imported from such a server need a new password."})
	}
	return m, nil
}

func validUsername(s string) bool { return usernameRe.MatchString(s) }
func validDomain(s string) bool   { return len(s) <= 253 && domainRe.MatchString(s) }
func validEmail(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && !strings.Contains(domain, "@") && mailLocal.MatchString(local) && validDomain(domain)
}
func safeHomePath(p, user string) bool {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.Contains(p, "..") {
		return false
	}
	home := filepath.Join("/home", user)
	return p == home || strings.HasPrefix(p, home+string(filepath.Separator))
}
func mailboxSeen(xs []migrate.MailboxSpec, address string) bool {
	for _, x := range xs {
		if x.Address == address {
			return true
		}
	}
	return false
}
func databaseSeen(xs []migrate.DatabaseSpec, name string) bool {
	for _, x := range xs {
		if x.Name == name {
			return true
		}
	}
	return false
}

func (d *Discoverer) Close(_ context.Context, raw migrate.Session) error {
	s, ok := raw.(*session)
	if !ok || s.client == nil {
		return nil
	}
	return s.client.Close()
}

func (s *session) sshRun(ctx context.Context, timeout time.Duration, cmd string) ([]byte, error) {
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	subctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ss, err := s.client.NewSession()
	if err != nil {
		return nil, errors.New("ssh session unavailable")
	}
	defer ss.Close()
	var stdout, stderr bytes.Buffer
	ss.Stdout, ss.Stderr = &stdout, &stderr
	done := make(chan error, 1)
	go func() { done <- ss.Run(cmd) }()
	select {
	case err := <-done:
		if err == nil {
			return stdout.Bytes(), nil
		}
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			return nil, &commandStatusError{status: exitErr.ExitStatus()}
		}
		return nil, &commandStatusError{status: 1}
	case <-subctx.Done():
		_ = ss.Signal(ssh.SIGKILL)
		return nil, &commandStatusError{status: 124}
	}
}

func (s *session) sshRunStdin(ctx context.Context, timeout time.Duration, cmd, input string) ([]byte, error) {
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	subctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ss, err := s.client.NewSession()
	if err != nil {
		return nil, errors.New("ssh session unavailable")
	}
	defer ss.Close()
	var stdout, stderr bytes.Buffer
	ss.Stdout, ss.Stderr = &stdout, &stderr
	w, err := ss.StdinPipe()
	if err != nil {
		return nil, &commandStatusError{status: 1}
	}
	done := make(chan error, 1)
	go func() { done <- ss.Run(cmd) }()
	written := make(chan error, 1)
	go func() {
		_, writeErr := io.WriteString(w, input)
		closeErr := w.Close()
		if writeErr == nil {
			writeErr = closeErr
		}
		written <- writeErr
	}()
	var runErr, writeErr error
	runDone, writeDone := false, false
	for !runDone || !writeDone {
		select {
		case runErr = <-done:
			runDone = true
			done = nil
			if runErr != nil {
				var exitErr *ssh.ExitError
				if errors.As(runErr, &exitErr) {
					return nil, &commandStatusError{status: exitErr.ExitStatus()}
				}
				return nil, &commandStatusError{status: 1}
			}
		case writeErr = <-written:
			writeDone = true
			written = nil
			if writeErr != nil {
				_ = ss.Signal(ssh.SIGKILL)
				return nil, &commandStatusError{status: 1}
			}
		case <-subctx.Done():
			_ = ss.Signal(ssh.SIGKILL)
			return nil, &commandStatusError{status: 124}
		}
	}
	if runErr == nil {
		return stdout.Bytes(), nil
	}
	var exitErr *ssh.ExitError
	if errors.As(runErr, &exitErr) {
		return nil, &commandStatusError{status: exitErr.ExitStatus()}
	}
	return nil, &commandStatusError{status: 1}
}

func shellSingleQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func loadSecret(path string) ([]ssh.AuthMethod, error) {
	if path == "" {
		return nil, errors.New("secret path empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	defer zero(raw)
	var auths []ssh.AuthMethod
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "SSH_PASSWORD":
			auths = append(auths, migrate.SSHPasswordAuthMethods(v)...)
		case "SSH_PRIVATE_KEY":
			signer, e := ssh.ParsePrivateKey([]byte(v))
			if e != nil {
				return nil, fmt.Errorf("parse SSH_PRIVATE_KEY: %w", e)
			}
			auths = append(auths, ssh.PublicKeys(signer))
		case "SSH_PRIVATE_KEY_B64":
			pem, e := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
			if e != nil {
				return nil, fmt.Errorf("base64-decode SSH_PRIVATE_KEY_B64: %w", e)
			}
			signer, e := ssh.ParsePrivateKey(pem)
			zero(pem)
			if e != nil {
				return nil, fmt.Errorf("parse SSH_PRIVATE_KEY_B64: %w", e)
			}
			auths = append(auths, ssh.PublicKeys(signer))
		}
	}
	if len(auths) == 0 {
		return nil, errors.New("no SSH credentials in secret file")
	}
	return auths, nil
}
func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
