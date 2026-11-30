// Package freehostname is the panel side of the free jabalihosted.com
// hostname service (JAB-213): the credential a box stores when it claims a
// name, and the calls the panel makes to the service with it.
package freehostname

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// EnvPath is the box credential written at claim time (TUI installer,
// install.sh, or the agent's hostname.free.apply): LABEL, FQDN, EMAIL, TOKEN
// and API lines, 0600 root. A var so tests can redirect it.
var EnvPath = "/etc/jabali-panel/hostname.env"

// ErrNoCredential: this server has not claimed a free hostname.
var ErrNoCredential = errors.New("freehostname: this server has no free hostname")

// Credential is the parsed, validated credential. The token is a bearer
// secret: never log it or put it in an error.
type Credential struct {
	Label string
	FQDN  string
	Token string
	API   string
}

var (
	fqdnRe  = regexp.MustCompile(`^([a-z0-9-]{1,63})\.` + regexp.QuoteMeta(models.FreeHostnameBase) + `$`)
	tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
)

// ReadCredential reads the credential at path WITHOUT executing it — the
// file holds values the hosted service returned, and its readers run as
// root — taking the first line for each key, as the shell readers do.
// Every value is checked before use; ErrNoCredential when the file is absent.
func ReadCredential(path string) (*Credential, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoCredential
	}
	if err != nil {
		return nil, fmt.Errorf("freehostname: read %s: %w", path, err)
	}
	defer f.Close()
	return parseCredential(f, path)
}

// parseCredential is ReadCredential's parser; path only names the source in
// errors.
func parseCredential(r io.Reader, path string) (*Credential, error) {
	vals := map[string]string{}
	sc := bufio.NewScanner(io.LimitReader(r, 64<<10))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		if _, seen := vals[k]; !seen {
			vals[k] = v
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("freehostname: read %s: %w", path, err)
	}

	m := fqdnRe.FindStringSubmatch(vals["FQDN"])
	if m == nil {
		return nil, fmt.Errorf("freehostname: %s: FQDN is not a <label>.%s name", path, models.FreeHostnameBase)
	}
	if !tokenRe.MatchString(vals["TOKEN"]) {
		return nil, fmt.Errorf("freehostname: %s: TOKEN missing or malformed", path)
	}
	api := vals["API"]
	u, err := url.Parse(api)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.ContainsAny(api, " \t\r\n") {
		return nil, fmt.Errorf("freehostname: %s: API must be an https URL", path)
	}
	return &Credential{Label: m[1], FQDN: vals["FQDN"], Token: vals["TOKEN"], API: strings.TrimRight(api, "/")}, nil
}

// HTTPClient returns the client for every call to the service. It dials
// IPv4 only: the service derives a label from the caller's IPv4 address and
// refuses an IPv6 caller, and its API name also answers AAAA, so a
// dual-stack box would otherwise reach it over IPv6. Proxy, TLS and pool
// settings are http.DefaultTransport's; TLS verification stays on.
func HTTPClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	t.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
		return d.DialContext(ctx, "tcp4", addr)
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: t}
}

// PresentChallenge adds an ACME DNS-01 value at _acme-challenge.<label>.
// The service resolves the label from the token alone, so a box can only
// ever write under its own name. Values are added, not replaced: an apex +
// wildcard pair needs two at once.
func (c *Credential) PresentChallenge(ctx context.Context, hc *http.Client, txt string) error {
	return c.post(ctx, hc, "/v1/acme/present", map[string]string{"token": c.Token, "txt": txt})
}

// ClearChallenge removes every challenge value under the box's label.
func (c *Credential) ClearChallenge(ctx context.Context, hc *http.Client) error {
	return c.post(ctx, hc, "/v1/acme/cleanup", map[string]string{"token": c.Token})
}

func (c *Credential) post(ctx context.Context, hc *http.Client, path string, in any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.API+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("hostname service %s: %w", path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(out, &e)
	reason := e.Message
	if reason == "" {
		reason = e.Error
	}
	if reason == "" {
		reason = http.StatusText(resp.StatusCode)
	}
	return &ServiceError{Path: path, Status: resp.StatusCode, Code: e.Error, Reason: reason}
}

// ServiceError is a non-200 answer from the service. It never holds the token.
type ServiceError struct {
	Path   string
	Status int
	Code   string // the service's error code ("" when the body had none)
	Reason string
}

func (e *ServiceError) Error() string {
	return fmt.Sprintf("hostname service %s: HTTP %d: %s", e.Path, e.Status, e.Reason)
}

// ErrGone: the service no longer knows this credential's name (unknown token,
// or the name was revoked), so there is nothing left to release.
var ErrGone = errors.New("freehostname: the service no longer holds this name")

// Release gives the name back: the service deletes its DNS records and
// revokes the token. ErrGone when it was already gone: only the service's own
// bad_token / revoked answers count, never a bare 401/403 from something in
// front of it (a WAF block), or the last copy of a live token would go.
func (c *Credential) Release(ctx context.Context, hc *http.Client) error {
	err := c.post(ctx, hc, "/v1/release", map[string]string{"token": c.Token})
	var se *ServiceError
	if errors.As(err, &se) && ((se.Status == http.StatusUnauthorized && se.Code == "bad_token") ||
		(se.Status == http.StatusForbidden && se.Code == "revoked")) {
		return ErrGone
	}
	return err
}

// Caller is the agent client's Call, so this package needs no agent import.
type Caller interface {
	Call(ctx context.Context, command string, params any) (json.RawMessage, error)
}

// PrevPath holds a credential a claim replaced, until its name is released.
// The claim keeps it rather than overwriting it, so the old name's token is
// never lost before it is given back.
func PrevPath() string { return EnvPath + ".prev" }

// Held names a stored credential. It never carries the token: the token stays
// in root-owned files and root processes.
type Held struct {
	Label string `json:"label"`
	FQDN  string `json:"fqdn"`
}

// HeldState is what the server holds: its name, and a previous name a claim
// replaced that is not released yet.
type HeldState struct {
	Current  *Held `json:"current,omitempty"`
	Previous *Held `json:"previous,omitempty"`
}

// ReadHeld asks the agent what the server holds (hostname.free.read).
func ReadHeld(ctx context.Context, ag Caller) (HeldState, error) {
	var st HeldState
	raw, err := ag.Call(ctx, "hostname.free.read", nil)
	if err != nil {
		return st, fmt.Errorf("freehostname: read the stored name: %w", err)
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("freehostname: read the stored name: %w", err)
	}
	return st, nil
}

// ReleaseOutcome is the result of a release, as `jabali free-hostname release
// --json` prints it. Error is empty on success; it is then one of the codes
// below, with Message for the reader and UsedBy for hostname_in_use.
type ReleaseOutcome struct {
	Released string   `json:"released,omitempty"`
	Error    string   `json:"error,omitempty"`
	Message  string   `json:"message,omitempty"`
	UsedBy   []string `json:"used_by,omitempty"`
}

// Release outcome codes.
const (
	OutcomeNone         = "no_free_hostname"
	OutcomeChanged      = "changed"
	OutcomeInUse        = "hostname_in_use"
	OutcomeRefused      = "release_failed"
	OutcomeUnreachable  = "service_unreachable"
	OutcomeRemoveFailed = "credential_remove_failed"
	OutcomeUnreadable   = "credential_unreadable"
)

// ReleaseVia releases a name through the agent (hostname.free.release), which
// runs the root CLI: panel-api never sees the token. label is the name the
// caller read, so a credential that changed since is left alone. err is an
// agent failure; a refusal is in the outcome.
func ReleaseVia(ctx context.Context, ag Caller, previous bool, label string) (ReleaseOutcome, error) {
	var out ReleaseOutcome
	raw, err := ag.Call(ctx, "hostname.free.release", map[string]any{"previous": previous, "label": label})
	if err != nil {
		return out, fmt.Errorf("freehostname: release: %w", err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("freehostname: release: %w", err)
	}
	return out, nil
}

// ReleaseLocal is the release itself, run as root by `jabali free-hostname
// release`: read the credential (the previous one when previous), refuse while
// anything still uses the name, give it back to the service, then remove the
// file. disableTimer stops the heartbeat after the current name is released.
func ReleaseLocal(ctx context.Context, hc *http.Client, s *models.ServerSettings, previous bool, label string, disableTimer func()) ReleaseOutcome {
	path := EnvPath
	if previous {
		path = PrevPath()
	}
	cred, err := ReadCredential(path)
	switch {
	case errors.Is(err, ErrNoCredential):
		return ReleaseOutcome{Error: OutcomeNone, Message: "this server has no such free hostname"}
	case err != nil:
		return ReleaseOutcome{Error: OutcomeUnreadable, Message: err.Error()}
	}
	if label != "" && cred.Label != label {
		return ReleaseOutcome{Error: OutcomeChanged, Message: "the stored free hostname changed since it was read; nothing was released"}
	}
	if used := InUse(s, cred.FQDN); len(used) > 0 {
		return ReleaseOutcome{Error: OutcomeInUse, UsedBy: used,
			Message: cred.FQDN + " is still in use (" + strings.Join(used, ", ") + "); move those to another name first"}
	}
	if err := cred.Release(ctx, hc); err != nil && !errors.Is(err, ErrGone) {
		var se *ServiceError
		if errors.As(err, &se) {
			return ReleaseOutcome{Error: OutcomeRefused, Message: se.Reason}
		}
		return ReleaseOutcome{Error: OutcomeUnreachable, Message: "the hostname service could not be reached; nothing changed"}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ReleaseOutcome{Released: cred.FQDN, Error: OutcomeRemoveFailed,
			Message: cred.FQDN + " was released, but removing the local credential failed; release it again"}
	}
	if !previous && disableTimer != nil {
		disableTimer()
	}
	return ReleaseOutcome{Released: cred.FQDN}
}

// InUse names what still answers under fqdn: the panel hostname, the mail
// hostname in effect (during a mail switchover the old one stays in use), the
// preview URL base, and the nameserver names. Releasing fqdn deletes the DNS of everything under it.
func InUse(s *models.ServerSettings, fqdn string) []string {
	if s == nil || fqdn == "" {
		return nil
	}
	under := func(name string) bool {
		n := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
		return n != "" && (n == fqdn || strings.HasSuffix(n, "."+fqdn))
	}
	var used []string
	if under(s.Hostname) {
		used = append(used, "panel hostname")
	}
	if under(models.EffectiveMailHostname(s.MailHostname, s.Hostname)) {
		used = append(used, "mail hostname")
	}
	if under(models.EffectivePreviewBase(s)) {
		used = append(used, "preview URLs")
	}
	// The service's wildcard A makes ns1.<name> resolve too.
	if under(s.NS1Name) || under(s.NS2Name) {
		used = append(used, "nameservers")
	}
	return used
}

// Status is what Server Settings shows about the free hostname.
type Status struct {
	Registered bool   `json:"registered"`
	FQDN       string `json:"fqdn,omitempty"`
	Hostname   string `json:"hostname"`
	PublicIPv4 string `json:"public_ipv4,omitempty"`
	// LabelIPv4 is the address the name was claimed from.
	LabelIPv4 string `json:"label_ipv4,omitempty"`
	// InUse: the panel hostname is the free name.
	InUse bool `json:"in_use"`
	// UsedBy names everything under the free name.
	UsedBy []string `json:"used_by,omitempty"`
	// IPMoved: the name was claimed from another address than the server's
	// public IPv4. Once the server checks in from the new address, the
	// service removes the name 7 days later.
	IPMoved bool `json:"ip_moved"`
	// Previous is a name a claim replaced that is not released yet.
	Previous *PreviousStatus `json:"previous,omitempty"`
}

// PreviousStatus is the replaced name and what still uses it.
type PreviousStatus struct {
	FQDN   string   `json:"fqdn"`
	UsedBy []string `json:"used_by,omitempty"`
}

var labelIPRe = regexp.MustCompile(`^(\d{1,3}-\d{1,3}-\d{1,3}-\d{1,3})(-[a-z])?$`)

// LabelIPv4 is the address a label was built from ("" when it is not a label).
func LabelIPv4(label string) string {
	if m := labelIPRe.FindStringSubmatch(label); m != nil {
		return strings.ReplaceAll(m[1], "-", ".")
	}
	return ""
}

// StatusOf describes what the server holds against its settings.
func StatusOf(held HeldState, s *models.ServerSettings) Status {
	st := Status{}
	if s != nil {
		st.Hostname, st.PublicIPv4 = s.Hostname, s.PublicIPv4
	}
	if p := held.Previous; p != nil {
		st.Previous = &PreviousStatus{FQDN: p.FQDN, UsedBy: InUse(s, p.FQDN)}
	}
	cur := held.Current
	if cur == nil {
		return st
	}
	st.Registered, st.FQDN = true, cur.FQDN
	st.UsedBy = InUse(s, cur.FQDN)
	st.InUse = strings.EqualFold(strings.TrimSuffix(st.Hostname, "."), cur.FQDN)
	st.LabelIPv4 = LabelIPv4(cur.Label)
	if pub := net.ParseIP(st.PublicIPv4); st.LabelIPv4 != "" && pub != nil && pub.To4() != nil {
		st.IPMoved = pub.String() != st.LabelIPv4
	}
	return st
}
