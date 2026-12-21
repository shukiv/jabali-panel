package wporg

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
)

const (
	maxReleaseZipBytes      = 64 << 20
	maxReleaseFileBytes     = 8 << 20
	maxReleaseInflatedBytes = 128 << 20
)

// CoreFiles returns only requested core files that match the official release checksums.
// Archive entries are read from memory and never extracted.
func (c *Client) CoreFiles(ctx context.Context, version, locale string, want map[string]string) (map[string][]byte, map[string]string, error) {
	got, skipped := map[string][]byte{}, map[string]string{}
	if !ValidVersion(version) {
		return nil, nil, fmt.Errorf("wporg: version %q is not valid", version)
	}
	if locale == "" {
		locale = "en_US"
	}
	if !ValidLocale(locale) {
		return nil, nil, fmt.Errorf("wporg: locale %q is not valid", locale)
	}
	for p := range want {
		if !validReleasePath(p) {
			skipped[p] = "not_in_release"
		}
	}
	base := strings.TrimRight(c.ReleaseBase, "/") + "/"
	var u string
	if locale == "en_US" {
		u = base + "wordpress-" + version + ".zip"
	} else {
		u = base + locale + "/wordpress-" + version + ".zip"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("wporg: create release request: %w", err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("wporg: download release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("wporg: release answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReleaseZipBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("wporg: read release: %w", err)
	}
	if len(body) > maxReleaseZipBytes {
		return nil, nil, fmt.Errorf("wporg: release exceeds %d bytes", maxReleaseZipBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return nil, nil, fmt.Errorf("wporg: open release zip: %w", err)
	}
	seen := map[string]bool{}
	var inflated int64
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, "wordpress/") {
			continue
		}
		p := strings.TrimPrefix(f.Name, "wordpress/")
		sum, ok := want[p]
		if !ok || !validReleasePath(p) || f.Name != "wordpress/"+p {
			continue
		}
		seen[p] = true
		if f.UncompressedSize64 > maxReleaseFileBytes {
			skipped[p] = "too_large"
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, nil, fmt.Errorf("wporg: open release entry %q: %w", p, err)
		}
		b, readErr := io.ReadAll(io.LimitReader(r, maxReleaseFileBytes+1))
		closeErr := r.Close()
		if readErr != nil {
			return nil, nil, fmt.Errorf("wporg: read release entry %q: %w", p, readErr)
		}
		if closeErr != nil {
			return nil, nil, fmt.Errorf("wporg: close release entry %q: %w", p, closeErr)
		}
		inflated += int64(len(b))
		if inflated > maxReleaseInflatedBytes {
			return nil, nil, fmt.Errorf("wporg: release expands beyond %d bytes", maxReleaseInflatedBytes)
		}
		if len(b) > maxReleaseFileBytes {
			skipped[p] = "too_large"
			continue
		}
		h := md5.Sum(b)
		if hex.EncodeToString(h[:]) != sum {
			skipped[p] = "release_checksum_mismatch"
			continue
		}
		got[p] = b
	}
	for p := range want {
		if validReleasePath(p) && !seen[p] {
			skipped[p] = "not_in_release"
		}
	}
	return got, skipped, nil
}

func validReleasePath(p string) bool {
	if p == "" || path.IsAbs(p) || path.Clean(p) != p {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." || part == "" {
			return false
		}
	}
	return true
}
