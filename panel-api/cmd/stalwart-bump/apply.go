package main

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	pinLineRe = regexp.MustCompile(`(?m)^STALWART_VERSION=.*$`)
	pinOKRe   = regexp.MustCompile(`^STALWART_VERSION="([0-9]+\.[0-9]+\.[0-9]+)"$`)
	hexRe     = regexp.MustCompile(`^[0-9a-f]{64}$`)

	hdrVersionRe  = regexp.MustCompile(`(?m)^# Stalwart Mail Server v\S+ SHA-256 checksum for `)
	hdrSourceRe   = regexp.MustCompile(`(?m)^# Source: \S*/releases/tag/v\S+$`)
	hdrCapturedRe = regexp.MustCompile(`(?m)^# Captured \d{4}-\d{2}-\d{2} `)
)

// readPin returns the single STALWART_VERSION="x.y.z" value of install.sh.
func readPin(src []byte) (string, error) {
	lines := pinLineRe.FindAll(src, -1)
	if len(lines) != 1 {
		return "", fmt.Errorf("install.sh: want exactly one STALWART_VERSION line, found %d", len(lines))
	}
	m := pinOKRe.FindSubmatch(lines[0])
	if m == nil {
		return "", fmt.Errorf("install.sh: STALWART_VERSION line %q is not STALWART_VERSION=\"x.y.z\"", lines[0])
	}
	return string(m[1]), nil
}

func rewritePin(src []byte, version string) ([]byte, error) {
	if _, ok := parseVersion(version); !ok {
		return nil, fmt.Errorf("version %q is not x.y.z", version)
	}
	if _, err := readPin(src); err != nil {
		return nil, err
	}
	return pinLineRe.ReplaceAll(src, []byte(`STALWART_VERSION="`+version+`"`)), nil
}

// parseShaFile reads the digest the way _fetch_stalwart_release does: the first
// field of the first line that is neither a comment nor blank.
func parseShaFile(b []byte) (string, error) {
	for _, l := range strings.Split(string(b), "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		return strings.Fields(t)[0], nil
	}
	return "", fmt.Errorf("no checksum line")
}

// rewriteShaFile updates the version, source URL, capture date and digest of
// install/stalwart.sha256 and keeps every other line as it is.
func rewriteShaFile(old []byte, version, digest string, captured time.Time) ([]byte, error) {
	if !hexRe.MatchString(digest) {
		return nil, fmt.Errorf("digest %q is not 64 lowercase hex digits", digest)
	}
	if _, ok := parseVersion(version); !ok {
		return nil, fmt.Errorf("version %q is not x.y.z", version)
	}
	s := string(old)
	for name, re := range map[string]*regexp.Regexp{"version header": hdrVersionRe, "source line": hdrSourceRe, "capture line": hdrCapturedRe} {
		if n := len(re.FindAllString(s, -1)); n != 1 {
			return nil, fmt.Errorf("stalwart.sha256: want one %s, found %d", name, n)
		}
	}
	var out []string
	digests := 0
	for _, l := range strings.Split(s, "\n") {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "#") {
			digests++
			l = digest + "  " + tarballName
		}
		out = append(out, l)
	}
	if digests != 1 {
		return nil, fmt.Errorf("stalwart.sha256: want one digest line, found %d", digests)
	}
	s = strings.Join(out, "\n")
	s = hdrVersionRe.ReplaceAllLiteralString(s, "# Stalwart Mail Server v"+version+" SHA-256 checksum for ")
	// The header keeps the asset name after "for "; only the version moved.
	s = hdrSourceRe.ReplaceAllLiteralString(s, "# Source: https://github.com/stalwartlabs/stalwart/releases/tag/v"+version)
	s = hdrCapturedRe.ReplaceAllLiteralString(s, "# Captured "+captured.UTC().Format("2006-01-02")+" ")
	return []byte(s), nil
}

var issuerOID = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 1}

// bundleSigner returns the signing certificate's SAN and OIDC issuer from a
// Sigstore bundle. It reads the identity only: the signature itself is
// checked by `cosign verify-blob` in the workflow.
func bundleSigner(bundle []byte) (san, issuer string, err error) {
	var b struct {
		VerificationMaterial struct {
			Certificate *struct {
				RawBytes string `json:"rawBytes"`
			} `json:"certificate"`
			Chain *struct {
				Certificates []struct {
					RawBytes string `json:"rawBytes"`
				} `json:"certificates"`
			} `json:"x509CertificateChain"`
		} `json:"verificationMaterial"`
	}
	if err := json.Unmarshal(bundle, &b); err != nil {
		return "", "", fmt.Errorf("decode sigstore bundle: %w", err)
	}
	raw := ""
	switch vm := b.VerificationMaterial; {
	case vm.Certificate != nil:
		raw = vm.Certificate.RawBytes
	case vm.Chain != nil && len(vm.Chain.Certificates) > 0:
		raw = vm.Chain.Certificates[0].RawBytes
	default:
		return "", "", fmt.Errorf("sigstore bundle has no signing certificate")
	}
	der, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return "", "", fmt.Errorf("sigstore certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return "", "", fmt.Errorf("sigstore certificate: %w", err)
	}
	if len(cert.URIs) != 1 {
		return "", "", fmt.Errorf("sigstore certificate has %d URI SANs, want 1", len(cert.URIs))
	}
	for _, e := range cert.Extensions {
		if e.Id.Equal(issuerOID) {
			issuer = string(e.Value)
		}
	}
	if issuer == "" {
		return "", "", fmt.Errorf("sigstore certificate has no OIDC issuer")
	}
	return cert.URIs[0].String(), issuer, nil
}

const githubIssuer = "https://token.actions.githubusercontent.com"

// applyBump checks the downloaded tarball against the release's .sha256 and
// the bundle's signer against signerRe and the version's tag (a second check:
// the signature itself is verified by cosign in the workflow before this
// runs, and this command must never run without that step), then rewrites install.sh and the
// checksum file. It returns a markdown report. Nothing is written on error.
func applyBump(dir, version, installPath, shaPath, signerRegexp string, now time.Time) (string, error) {
	re, err := regexp.Compile(signerRegexp)
	if err != nil {
		return "", fmt.Errorf("signer regexp: %w", err)
	}
	tarball, err := os.ReadFile(filepath.Join(dir, tarballName))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(tarball)
	digest := hex.EncodeToString(sum[:])
	shaFile, err := os.ReadFile(filepath.Join(dir, tarballName+".sha256"))
	if err != nil {
		return "", err
	}
	want, err := parseShaFile(shaFile)
	if err != nil || !hexRe.MatchString(strings.ToLower(want)) {
		return "", fmt.Errorf("release .sha256 is not a SHA-256 digest: %q", want)
	}
	if strings.ToLower(want) != digest {
		return "", fmt.Errorf("tarball SHA-256 %s differs from the release's .sha256 %s", digest, want)
	}
	bundle, err := os.ReadFile(filepath.Join(dir, tarballName+".sigstore.json"))
	if err != nil {
		return "", err
	}
	san, issuer, err := bundleSigner(bundle)
	if err != nil {
		return "", err
	}
	// The certificate must be for the tag being applied, not just any release.
	if issuer != githubIssuer || !re.MatchString(san) || !strings.HasSuffix(san, "@refs/tags/v"+version) {
		return "", fmt.Errorf("signer %q (issuer %q) does not match the pinned identity", san, issuer)
	}

	install, err := os.ReadFile(installPath)
	if err != nil {
		return "", err
	}
	old, err := readPin(install)
	if err != nil {
		return "", err
	}
	newInstall, err := rewritePin(install, version)
	if err != nil {
		return "", err
	}
	oldSha, err := os.ReadFile(shaPath)
	if err != nil {
		return "", err
	}
	newSha, err := rewriteShaFile(oldSha, version, digest, now)
	if err != nil {
		return "", err
	}
	if err := writeKeepMode(installPath, newInstall); err != nil {
		return "", err
	}
	if err := writeKeepMode(shaPath, newSha); err != nil {
		return "", err
	}
	return fmt.Sprintf("### Stalwart %s → %s\n\n"+
		"- Release: %s%s\n- SHA-256 of `%s`: `%s`\n- Sigstore signer (in the bundle; `cosign verify-blob` passed in the step before this one): `%s`\n- OIDC issuer: `%s`\n",
		old, version, releaseBase, version, tarballName, digest, san, issuer), nil
}

func writeKeepMode(path string, b []byte) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".stalwart-bump-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), st.Mode().Perm()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
