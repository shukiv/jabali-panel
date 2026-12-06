package commands

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Node.js releases come from one place: https://nodejs.org/dist/. Every URL
// is built from an allowlisted major and a version read from a verified
// SHASUMS256.txt, never from a caller's string.
const nodeDistHost = "nodejs.org"

const (
	// nodeDistSmallMax caps SHASUMS256.txt and its signature (a few KB).
	nodeDistSmallMax = 1 << 20
	// nodeDistTarballMax caps a release tarball (about 50 MB today).
	nodeDistTarballMax     = 200 << 20
	nodeDistSmallTimeout   = time.Minute
	nodeDistTarballTimeout = 15 * time.Minute
)

// nodeDistTransport is the transport every Node.js download uses. A var so
// tests can stub it: they then exercise the host, redirect and size checks
// below unchanged.
var nodeDistTransport http.RoundTripper = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	ForceAttemptHTTP2:     true,
}

// nodeDistClient refuses any redirect that leaves https://nodejs.org.
func nodeDistClient(total time.Duration) *http.Client {
	return &http.Client{
		Transport: nodeDistTransport,
		Timeout:   total,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if !nodeDistURLOK(req.URL.Scheme, req.URL.Host) {
				return fmt.Errorf("refusing a redirect to %s", req.URL.Redacted())
			}
			return nil
		},
	}
}

func nodeDistURLOK(scheme, host string) bool {
	return scheme == "https" && host == nodeDistHost
}

// nodeDistGet fetches https://nodejs.org/dist/<path> and checks the answer.
func nodeDistGet(ctx context.Context, client *http.Client, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+nodeDistHost+"/dist/"+path, nil)
	if err != nil {
		return nil, err
	}
	if !nodeDistURLOK(req.URL.Scheme, req.URL.Host) {
		return nil, fmt.Errorf("refusing %s", req.URL.Redacted())
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d", req.URL.Redacted(), resp.StatusCode)
	}
	return resp, nil
}

// fetchNodeDistSmall downloads a SHASUMS256.txt or its signature.
func fetchNodeDistSmall(ctx context.Context, path string) ([]byte, error) {
	resp, err := nodeDistGet(ctx, nodeDistClient(nodeDistSmallTimeout), path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, nodeDistSmallMax+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(b) > nodeDistSmallMax {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, nodeDistSmallMax)
	}
	return b, nil
}

// fetchNodeTarball streams a release tarball into dest (created new, 0600),
// counting and hashing as it goes, and keeps it only if it is within the cap
// and its sha256 is wantSHA.
func fetchNodeTarball(ctx context.Context, path, dest, wantSHA string) (err error) {
	resp, err := nodeDistGet(ctx, nodeDistClient(nodeDistTarballTimeout), path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(dest)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, nodeDistTarballMax+1))
	if err != nil {
		return fmt.Errorf("download %s: %w", path, err)
	}
	if n > nodeDistTarballMax {
		return fmt.Errorf("%s is larger than %d MiB", path, nodeDistTarballMax>>20)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		return fmt.Errorf("%s: sha256 %s does not match SHASUMS256.txt (%s)", path, got, wantSHA)
	}
	return nil
}

// nodeGpgvBin checks the SHASUMS256.txt signature. A var so tests can
// point it elsewhere.
var nodeGpgvBin = "/usr/bin/gpgv"

// verifyNodeShasums checks that sig is a good detached signature over
// shasums, made by a key in ring whose primary fingerprint is pinned. gpgv
// runs with a private, empty home directory, so no other keyring counts.
func verifyNodeShasums(ctx context.Context, shasums, sig, ring []byte, pins []string) error {
	dir, err := os.MkdirTemp("", "jabali-node-gpgv-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		return err
	}
	ringPath, sigPath, dataPath := filepath.Join(dir, "ring.gpg"), filepath.Join(dir, "SHASUMS256.txt.sig"), filepath.Join(dir, "SHASUMS256.txt")
	for path, b := range map[string][]byte{ringPath: ring, sigPath: sig, dataPath: shasums} {
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return err
		}
	}
	var stdout, stderr bytes.Buffer
	cmd := execCommandContext(ctx, nodeGpgvBin, "--homedir", home, "--status-fd", "1", "--keyring", ringPath, sigPath, dataPath)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()

	good := false
	var signers []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "[GNUPG:]" {
			continue
		}
		switch f[1] {
		case "BADSIG", "ERRSIG", "EXPSIG", "EXPKEYSIG", "REVKEYSIG", "NO_PUBKEY":
			return fmt.Errorf("the Node.js release signature is not valid (%s)", strings.Join(f[1:min(len(f), 3)], " "))
		case "GOODSIG":
			good = true
		case "VALIDSIG":
			// VALIDSIG <fpr> <date> <ts> <expire> <ver> <reserved> <pkalgo>
			// <hashalgo> <class> <primary-key-fpr>: a releaser may sign with
			// a subkey, so the pin is on the primary key.
			if len(f) < 12 {
				return fmt.Errorf("unexpected gpgv status: %s", line)
			}
			signers = append(signers, strings.ToUpper(f[11]))
		}
	}
	if runErr != nil || !good || len(signers) == 0 {
		msg := strings.TrimSpace(lastLines(stderr.String(), 3))
		if runErr != nil {
			msg = runErr.Error() + ": " + msg
		}
		return fmt.Errorf("the Node.js release signature could not be checked: %s", msg)
	}
	for _, fpr := range signers {
		pinned := false
		for _, p := range pins {
			if fpr == p {
				pinned = true
				break
			}
		}
		if !pinned {
			return fmt.Errorf("the Node.js release is signed by a key that is not pinned (%s); a Jabali update adds it", fpr)
		}
	}
	return nil
}

// nodeTarballRe is a release tarball's name in SHASUMS256.txt.
var nodeTarballRe = regexp.MustCompile(`^node-v(\d+)\.(\d+)\.(\d+)-linux-(x64|arm64)\.tar\.gz$`)

// nodeVersionRe is a full release version, e.g. 24.23.0.
var nodeVersionRe = regexp.MustCompile(`^(\d{1,4})\.(\d{1,4})\.(\d{1,4})$`)

type nodeRelease struct {
	Version string // 24.23.0
	File    string // node-v24.23.0-linux-x64.tar.gz
	SHA256  string
}

// pickNodeRelease finds the Linux tarball for major and arch in a verified
// SHASUMS256.txt. With version set it must be exactly that release's file.
func pickNodeRelease(shasums []byte, major, arch, version string) (nodeRelease, error) {
	var found []nodeRelease
	for _, line := range strings.Split(string(shasums), "\n") {
		sum, name, ok := strings.Cut(strings.TrimSpace(line), "  ")
		if !ok || len(sum) != 64 {
			continue
		}
		if _, err := hex.DecodeString(sum); err != nil {
			continue
		}
		m := nodeTarballRe.FindStringSubmatch(name)
		if m == nil || m[1] != major || m[4] != arch {
			continue
		}
		v := m[1] + "." + m[2] + "." + m[3]
		if version != "" && v != version {
			continue
		}
		found = append(found, nodeRelease{Version: v, File: name, SHA256: strings.ToLower(sum)})
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) == 0 && version != "":
		return nodeRelease{}, fmt.Errorf("Node.js %s has no linux-%s tarball in its SHASUMS256.txt", version, arch)
	case len(found) == 0:
		return nodeRelease{}, fmt.Errorf("the latest Node.js %s has no linux-%s tarball in its SHASUMS256.txt", major, arch)
	default:
		return nodeRelease{}, fmt.Errorf("SHASUMS256.txt lists %d linux-%s tarballs for Node.js %s", len(found), arch, major)
	}
}

// compareNodeVersions orders two versions nodeVersionRe accepts.
func compareNodeVersions(a, b string) int {
	ma, mb := nodeVersionRe.FindStringSubmatch(a), nodeVersionRe.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(ma[i])
		y, _ := strconv.Atoi(mb[i])
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
