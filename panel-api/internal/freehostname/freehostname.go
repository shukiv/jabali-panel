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
	return &ServiceError{Path: path, Status: resp.StatusCode, Reason: reason}
}

// ServiceError is a non-200 answer from the service. It never holds the token.
type ServiceError struct {
	Path   string
	Status int
	Reason string
}

func (e *ServiceError) Error() string {
	return fmt.Sprintf("hostname service %s: HTTP %d: %s", e.Path, e.Status, e.Reason)
}

// ErrGone: the service no longer knows this credential's name (unknown token,
// or the name was revoked), so there is nothing left to release.
var ErrGone = errors.New("freehostname: the service no longer holds this name")

// Release gives the name back: the service deletes its DNS records and
// revokes the token. ErrGone when it was already gone.
func (c *Credential) Release(ctx context.Context, hc *http.Client) error {
	err := c.post(ctx, hc, "/v1/release", map[string]string{"token": c.Token})
	var se *ServiceError
	if errors.As(err, &se) && (se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden) {
		return ErrGone
	}
	return err
}

// Caller is the agent client's Call, so this package needs no agent import.
type Caller interface {
	Call(ctx context.Context, command string, params any) (json.RawMessage, error)
}

// Stored reads this server's credential through the agent: the file is
// root-only and panel-api is not root. ErrNoCredential when there is none.
func Stored(ctx context.Context, ag Caller) (*Credential, error) {
	raw, err := ag.Call(ctx, "hostname.free.read", nil)
	if err != nil {
		return nil, fmt.Errorf("freehostname: read the credential: %w", err)
	}
	var out struct {
		Present bool   `json:"present"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("freehostname: read the credential: %w", err)
	}
	if !out.Present {
		return nil, ErrNoCredential
	}
	return parseCredential(strings.NewReader(out.Content), EnvPath)
}

// Forget removes this server's credential and stops its heartbeat, but only
// while the stored name is still label, so it never removes a newer claim.
func Forget(ctx context.Context, ag Caller, label string) error {
	_, err := ag.Call(ctx, "hostname.free.clear", map[string]string{"label": label})
	return err
}

// ErrInUse: the panel still answers on the name, so releasing it would take
// the panel's own address away.
var ErrInUse = errors.New("freehostname: the panel still uses this hostname")

// ReleaseStored releases this server's free hostname and forgets its
// credential. panelHostname is the panel's current hostname: while it is the
// free name, nothing is released (ErrInUse). A name the service no longer
// holds is forgotten without an error. It returns the released name.
func ReleaseStored(ctx context.Context, ag Caller, hc *http.Client, panelHostname string) (string, error) {
	cred, err := Stored(ctx, ag)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(strings.TrimSuffix(panelHostname, "."), cred.FQDN) {
		return cred.FQDN, ErrInUse
	}
	if err := cred.Release(ctx, hc); err != nil && !errors.Is(err, ErrGone) {
		return cred.FQDN, err
	}
	if err := Forget(ctx, ag, cred.Label); err != nil {
		return cred.FQDN, fmt.Errorf("%w: %v", ErrForgetFailed, err)
	}
	return cred.FQDN, nil
}

// ErrForgetFailed: the service released the name, but the local credential
// could not be removed. Releasing again finishes it (the service then answers
// "gone").
var ErrForgetFailed = errors.New("freehostname: the name is released, but removing the local credential failed")

// Status is what Server Settings shows about the free hostname.
type Status struct {
	Registered bool   `json:"registered"`
	FQDN       string `json:"fqdn,omitempty"`
	Hostname   string `json:"hostname"`
	PublicIPv4 string `json:"public_ipv4,omitempty"`
	// LabelIPv4 is the address the name was claimed from.
	LabelIPv4 string `json:"label_ipv4,omitempty"`
	// InUse: the panel's hostname is the free name.
	InUse bool `json:"in_use"`
	// IPMoved: the name was claimed from another address than the server's
	// public IPv4. The service then removes it 7 days after the move.
	IPMoved bool `json:"ip_moved"`
}

var labelIPRe = regexp.MustCompile(`^(\d{1,3}-\d{1,3}-\d{1,3}-\d{1,3})(-[a-z])?$`)

// StatusOf describes cred (nil = none) against the server's settings.
func StatusOf(cred *Credential, s *models.ServerSettings) Status {
	st := Status{}
	if s != nil {
		st.Hostname, st.PublicIPv4 = s.Hostname, s.PublicIPv4
	}
	if cred == nil {
		return st
	}
	st.Registered, st.FQDN = true, cred.FQDN
	st.InUse = strings.EqualFold(strings.TrimSuffix(st.Hostname, "."), cred.FQDN)
	if m := labelIPRe.FindStringSubmatch(cred.Label); m != nil {
		st.LabelIPv4 = strings.ReplaceAll(m[1], "-", ".")
		pub := net.ParseIP(st.PublicIPv4)
		st.IPMoved = pub != nil && pub.To4() != nil && pub.String() != st.LabelIPv4
	}
	return st
}
