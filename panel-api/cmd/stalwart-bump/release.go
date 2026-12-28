package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

const (
	tarballName = "stalwart-x86_64-unknown-linux-gnu.tar.gz"
	// Newest first; pickRelease only needs releases newer than the pin. Measured 2026-12-27: 100 releases
	// = 4,810,285 bytes (over the 4 MiB listing cap), 30 = 1,320,668 bytes. The cap stays at 4 MiB.
	releasesURL = "https://api.github.com/repos/stalwartlabs/stalwart/releases?per_page=30"
	releaseBase = "https://github.com/stalwartlabs/stalwart/releases/tag/v"

	maxTarball = 512 << 20 // the tarball is ~100 MB today
	maxSmall   = 1 << 20   // .sha256, .sigstore.json, the API listing
)

// asset and release are the parts of GitHub's release JSON this command reads.
// Release notes are deliberately not decoded: they are untrusted text.
type asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type release struct {
	Tag        string  `json:"tag_name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []asset `json:"assets"`
}

// candidate is a release that carries everything the job needs.
type candidate struct {
	Version              string
	Tarball, Sha, Bundle asset
}

type semver [3]int

func (v semver) String() string { return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]) }

func (v semver) newer(o semver) bool {
	for i := range v {
		if v[i] != o[i] {
			return v[i] > o[i]
		}
	}
	return false
}

var semverRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)

func parseVersion(s string) (semver, bool) {
	m := semverRe.FindStringSubmatch(s)
	if m == nil {
		return semver{}, false
	}
	var v semver
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

// pickRelease returns the newest valid same-major release above pin (bump)
// and the newest valid release of a newer major (major, report only).
// A valid release is not a draft or prerelease, has a v<x.y.z> tag, and has
// the tarball with its .sha256 and .sigstore.json; releases without assets
// (withdrawn ones) are skipped, not errors.
func pickRelease(pin string, rels []release) (bump, major *candidate, err error) {
	pv, ok := parseVersion(pin)
	if !ok {
		return nil, nil, fmt.Errorf("pin %q is not x.y.z", pin)
	}
	var bv, mv semver
	for _, r := range rels {
		if r.Draft || r.Prerelease || len(r.Tag) < 2 || r.Tag[0] != 'v' {
			continue
		}
		v, ok := parseVersion(r.Tag[1:])
		if !ok || !v.newer(pv) {
			continue
		}
		c := &candidate{Version: v.String()}
		for _, a := range r.Assets {
			switch a.Name {
			case tarballName:
				c.Tarball = a
			case tarballName + ".sha256":
				c.Sha = a
			case tarballName + ".sigstore.json":
				c.Bundle = a
			}
		}
		if c.Tarball.Name == "" || c.Sha.Name == "" || c.Bundle.Name == "" {
			continue
		}
		if v[0] == pv[0] {
			if bump == nil || v.newer(bv) {
				bump, bv = c, v
			}
		} else if mv == (semver{}) || v.newer(mv) {
			major, mv = c, v
		}
	}
	return bump, major, nil
}

// allowedHosts are the only hosts a download may touch, directly or by redirect.
var allowedHosts = map[string]bool{
	"github.com":                           true,
	"objects.githubusercontent.com":        true,
	"release-assets.githubusercontent.com": true,
}

func checkAssetURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("asset URL: %w", err)
	}
	if u.Scheme != "https" || u.User != nil || u.Port() != "" || !allowedHosts[u.Hostname()] {
		return fmt.Errorf("asset URL %q is not an https URL on github.com or its asset hosts", raw)
	}
	return nil
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return checkAssetURL(req.URL.String())
		},
	}
}

func get(ctx context.Context, c *http.Client, rawURL, token string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if token != "" && req.URL.Hostname() == "api.github.com" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", rawURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", rawURL, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("GET %s: larger than %d bytes", rawURL, limit)
	}
	return b, nil
}

func listReleases(ctx context.Context, c *http.Client, token string) ([]release, error) {
	b, err := get(ctx, c, releasesURL, token, maxSmall*4)
	if err != nil {
		return nil, err
	}
	var rels []release
	if err := json.Unmarshal(b, &rels); err != nil {
		return nil, fmt.Errorf("decode releases: %w", err)
	}
	return rels, nil
}

// download fetches the three assets of c into dir and records the version.
func download(ctx context.Context, c *http.Client, cand *candidate, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, a := range []struct {
		asset
		limit int64
	}{{cand.Tarball, maxTarball}, {cand.Sha, maxSmall}, {cand.Bundle, maxSmall}} {
		if err := checkAssetURL(a.URL); err != nil {
			return err
		}
		b, err := get(ctx, c, a.URL, "", a.limit)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, a.Name), b, 0o600); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, "version"), []byte(cand.Version+"\n"), 0o600)
}
