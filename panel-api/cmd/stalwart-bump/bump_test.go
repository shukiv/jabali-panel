package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const signerRe = `^https://github\.com/stalwartlabs/stalwart/\.github/workflows/ci\.yml@refs/tags/v[0-9]+\.[0-9]+\.[0-9]+$`

// fullRelease is a release carrying the three assets the job needs.
func fullRelease(tag string) release {
	n := tarballName
	return release{Tag: tag, Assets: []asset{
		{Name: n, URL: "https://github.com/stalwartlabs/stalwart/releases/download/" + tag + "/" + n},
		{Name: n + ".sha256", URL: "https://github.com/stalwartlabs/stalwart/releases/download/" + tag + "/" + n + ".sha256"},
		{Name: n + ".sigstore.json", URL: "https://github.com/stalwartlabs/stalwart/releases/download/" + tag + "/" + n + ".sigstore.json"},
	}}
}

func TestPickReleaseNewestSameMajor(t *testing.T) {
	rels := []release{fullRelease("v1.3.2"), fullRelease("v1.3.4"), fullRelease("v1.4.0"), fullRelease("v1.3.9"), fullRelease("v1.2.0")}
	bump, major, err := pickRelease("1.3.2", rels)
	if err != nil {
		t.Fatal(err)
	}
	if bump == nil || bump.Version != "1.4.0" || major != nil {
		t.Fatalf("bump=%+v major=%+v, want 1.4.0 and no major", bump, major)
	}
}

func TestPickReleaseSkipsInvalid(t *testing.T) {
	draft := fullRelease("v1.9.0")
	draft.Draft = true
	pre := fullRelease("v1.9.1")
	pre.Prerelease = true
	noAssets := release{Tag: "v1.9.2"}
	noBundle := fullRelease("v1.9.3")
	noBundle.Assets = noBundle.Assets[:2]
	noSha := fullRelease("v1.9.4")
	noSha.Assets = []asset{noSha.Assets[0], noSha.Assets[2]}
	wrongArch := release{Tag: "v1.9.5", Assets: []asset{{Name: "stalwart-aarch64-unknown-linux-gnu.tar.gz"}}}
	good := fullRelease("v1.3.3")
	rels := []release{draft, pre, noAssets, noBundle, noSha, wrongArch,
		fullRelease("1.9.6"), fullRelease("v1.9"), fullRelease("v1.9.7-rc1"), fullRelease("v1.9.8+x"), fullRelease("v01.9.9"), fullRelease("latest"),
		good}
	bump, major, err := pickRelease("1.3.2", rels)
	if err != nil {
		t.Fatal(err)
	}
	if bump == nil || bump.Version != "1.3.3" || major != nil {
		t.Fatalf("bump=%+v major=%+v, want only 1.3.3", bump, major)
	}
}

func TestPickReleaseNothingNew(t *testing.T) {
	for _, rels := range [][]release{nil, {fullRelease("v1.3.2")}, {fullRelease("v1.3.1"), fullRelease("v1.2.9"), fullRelease("v0.16.4")}} {
		bump, major, err := pickRelease("1.3.2", rels)
		if err != nil || bump != nil || major != nil {
			t.Fatalf("rels=%v: bump=%+v major=%+v err=%v, want nothing", rels, bump, major, err)
		}
	}
}

func TestPickReleaseNewMajorIsReportedNotPicked(t *testing.T) {
	bump, major, err := pickRelease("1.3.2", []release{fullRelease("v2.0.0"), fullRelease("v2.1.0"), fullRelease("v1.3.2")})
	if err != nil {
		t.Fatal(err)
	}
	if bump != nil {
		t.Fatalf("a new major must not be picked for a bump: %+v", bump)
	}
	if major == nil || major.Version != "2.1.0" {
		t.Fatalf("major=%+v, want 2.1.0", major)
	}
	// A same-major bump still goes ahead while a major exists.
	bump, major, err = pickRelease("1.3.2", []release{fullRelease("v2.0.0"), fullRelease("v1.3.5")})
	if err != nil || bump == nil || bump.Version != "1.3.5" || major == nil || major.Version != "2.0.0" {
		t.Fatalf("bump=%+v major=%+v err=%v", bump, major, err)
	}
}

func TestPickReleaseBadPin(t *testing.T) {
	if _, _, err := pickRelease("1.3", nil); err == nil {
		t.Fatal("a pin that is not x.y.z must be an error")
	}
}

const fixtureInstall = `#!/usr/bin/env bash
# STALWART_VERSION is the single pin for the Stalwart Mail server binary.
STALWART_VERSION="1.3.2"
STALWART_SOURCE_VERSION="0.16.4"
echo "using $STALWART_VERSION"
`

func TestReadAndRewritePin(t *testing.T) {
	v, err := readPin([]byte(fixtureInstall))
	if err != nil || v != "1.3.2" {
		t.Fatalf("readPin = %q, %v", v, err)
	}
	out, err := rewritePin([]byte(fixtureInstall), "1.3.3")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(fixtureInstall, `STALWART_VERSION="1.3.2"`, `STALWART_VERSION="1.3.3"`, 1)
	if string(out) != want {
		t.Fatalf("rewrite changed more than the pin:\n%s", out)
	}
}

func TestPinMustBeExactlyOne(t *testing.T) {
	for name, src := range map[string]string{
		"zero":      "echo hi\nSTALWART_SOURCE_VERSION=\"0.16.4\"\n",
		"two":       fixtureInstall + "STALWART_VERSION=\"1.0.0\"\n",
		"malformed": "STALWART_VERSION=\"1.3\"\n",
		"unquoted":  "STALWART_VERSION=1.3.2\n",
	} {
		if _, err := readPin([]byte(src)); err == nil {
			t.Errorf("%s: readPin must fail", name)
		}
		if _, err := rewritePin([]byte(src), "1.3.3"); err == nil {
			t.Errorf("%s: rewritePin must fail", name)
		}
	}
	if _, err := rewritePin([]byte(fixtureInstall), "1.3"); err == nil {
		t.Error("rewritePin must refuse a new version that is not x.y.z")
	}
}

const fixtureSha = `# Stalwart Mail Server v1.3.2 SHA-256 checksum for stalwart-x86_64-unknown-linux-gnu.tar.gz
# Source: https://github.com/stalwartlabs/stalwart/releases/tag/v1.3.2
# Captured 2026-12-22 from the GitHub release artifact; matches the digest
# GitHub publishes for the asset.
#
# To capture on a version bump:
#   curl -sSL https://github.com/stalwartlabs/stalwart/releases/download/v<x.y.z>/stalwart-x86_64-unknown-linux-gnu.tar.gz | sha256sum
93f67daa04f446db3ed077549e116f0aa8cd25e23fc8d26616fcfcdc5c56aa45  stalwart-x86_64-unknown-linux-gnu.tar.gz
`

const newDigest = "1111111111111111111111111111111111111111111111111111111111111111"

func TestRewriteShaFileMatchesInstallShParse(t *testing.T) {
	out, err := rewriteShaFile([]byte(fixtureSha), "1.3.3", newDigest, time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{
		"# Stalwart Mail Server v1.3.3 SHA-256 checksum for stalwart-x86_64-unknown-linux-gnu.tar.gz\n",
		"# Source: https://github.com/stalwartlabs/stalwart/releases/tag/v1.3.3\n",
		"# Captured 2026-12-27 from the GitHub release artifact;",
		newDigest + "  stalwart-x86_64-unknown-linux-gnu.tar.gz\n",
		"# To capture on a version bump:\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "1.3.2 SHA") || strings.Contains(s, "93f67daa") {
		t.Errorf("old values survived:\n%s", s)
	}

	// The exact awk program _fetch_stalwart_release uses to read the file.
	f := filepath.Join(t.TempDir(), "stalwart.sha256")
	if err := os.WriteFile(f, out, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := exec.Command("awk", `/^[[:space:]]*#/ || NF==0 { next } { print $1; exit }`, f).Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != newDigest {
		t.Fatalf("install.sh's awk reads %q, want %q", got, newDigest)
	}
	if d, err := parseShaFile(out); err != nil || d != newDigest {
		t.Fatalf("parseShaFile = %q, %v", d, err)
	}
}

func TestRewriteShaFileRefusesUnknownShape(t *testing.T) {
	for name, src := range map[string]string{
		"no digest":  "# Stalwart Mail Server v1.3.2 SHA-256 checksum for x\n# Source: https://github.com/stalwartlabs/stalwart/releases/tag/v1.3.2\n# Captured 2026-12-22 from\n",
		"two digest": fixtureSha + newDigest + "  x\n",
		"no header":  newDigest + "  x\n",
	} {
		if _, err := rewriteShaFile([]byte(src), "1.3.3", newDigest, time.Now()); err == nil {
			t.Errorf("%s: must fail", name)
		}
	}
	if _, err := rewriteShaFile([]byte(fixtureSha), "1.3.3", "nothex", time.Now()); err == nil {
		t.Error("a digest that is not 64 hex digits must fail")
	}
}

func TestCheckAssetURL(t *testing.T) {
	ok := []string{
		"https://github.com/stalwartlabs/stalwart/releases/download/v1.3.3/x.tar.gz",
		"https://objects.githubusercontent.com/a/b",
		"https://release-assets.githubusercontent.com/a/b",
	}
	bad := []string{
		"http://github.com/stalwartlabs/stalwart/releases/download/v1.3.3/x",
		"https://example.com/x",
		"https://github.com.evil.example/x",
		"https://evilgithub.com/x",
		"https://user@github.com/x",
		"https://github.com:8443/x",
		"ftp://github.com/x",
		"//github.com/x",
		"",
		"not a url",
	}
	for _, u := range ok {
		if err := checkAssetURL(u); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}
	for _, u := range bad {
		if err := checkAssetURL(u); err == nil {
			t.Errorf("%q must be refused", u)
		}
	}
}

// applyInstall is pinned one patch below the v1.3.2 bundle in testdata.
var applyInstall = strings.Replace(fixtureInstall, `"1.3.2"`, `"1.3.1"`, 1)

// applyFixture lays out a download dir, install.sh and stalwart.sha256.
func applyFixture(t *testing.T, tarball []byte, shaLine string) (dir, install, shaPath string) {
	t.Helper()
	root := t.TempDir()
	dir = filepath.Join(root, "dl")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bundle, err := os.ReadFile("testdata/v1.3.2.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{
		tarballName:                    tarball,
		tarballName + ".sha256":        []byte(shaLine),
		tarballName + ".sigstore.json": bundle,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	install = filepath.Join(root, "install.sh")
	shaPath = filepath.Join(root, "stalwart.sha256")
	if err := os.WriteFile(install, []byte(applyInstall), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shaPath, []byte(fixtureSha), 0o644); err != nil {
		t.Fatal(err)
	}
	return
}

func TestApplyRefusesDigestMismatch(t *testing.T) {
	tarball := []byte("pretend tarball")
	dir, install, shaPath := applyFixture(t, tarball, newDigest+"  "+tarballName+"\n")
	_, err := applyBump(dir, "1.3.2", install, shaPath, signerRe, time.Now())
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("err = %v, want a SHA-256 mismatch", err)
	}
	if b, _ := os.ReadFile(install); string(b) != applyInstall {
		t.Error("install.sh changed on a refused apply")
	}
	if b, _ := os.ReadFile(shaPath); string(b) != fixtureSha {
		t.Error("stalwart.sha256 changed on a refused apply")
	}
}

func TestApplyRewritesBothFilesAndReports(t *testing.T) {
	tarball := []byte("pretend tarball")
	sum := sha256.Sum256(tarball)
	digest := hex.EncodeToString(sum[:])
	dir, install, shaPath := applyFixture(t, tarball, digest+"  "+tarballName+"\n")
	report, err := applyBump(dir, "1.3.2", install, shaPath, signerRe, time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(install); !strings.Contains(string(b), `STALWART_VERSION="1.3.2"`) {
		t.Errorf("install.sh not bumped:\n%s", b)
	}
	b, _ := os.ReadFile(shaPath)
	if d, err := parseShaFile(b); err != nil || d != digest {
		t.Errorf("stalwart.sha256 digest = %q, %v", d, err)
	}
	for _, want := range []string{
		"1.3.2", "1.3.2", digest,
		"https://github.com/stalwartlabs/stalwart/releases/tag/v1.3.2",
		"https://github.com/stalwartlabs/stalwart/.github/workflows/ci.yml@refs/tags/v1.3.2",
		"https://token.actions.githubusercontent.com",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
}

func TestApplyRefusesSignerOfAnotherVersion(t *testing.T) {
	tarball := []byte("pretend tarball")
	sum := sha256.Sum256(tarball)
	dir, install, shaPath := applyFixture(t, tarball, hex.EncodeToString(sum[:])+"  "+tarballName+"\n")
	// The v1.3.2 certificate must not vouch for a v1.3.3 pin.
	if _, err := applyBump(dir, "1.3.3", install, shaPath, signerRe, time.Now()); err == nil {
		t.Fatal("a certificate for another tag must be refused")
	}
	if b, _ := os.ReadFile(install); string(b) != applyInstall {
		t.Error("install.sh changed on a refused apply")
	}
}

func TestApplyRefusesForeignSigner(t *testing.T) {
	tarball := []byte("pretend tarball")
	sum := sha256.Sum256(tarball)
	dir, install, shaPath := applyFixture(t, tarball, hex.EncodeToString(sum[:])+"  "+tarballName+"\n")
	other := `^https://github\.com/someone/else/\.github/workflows/ci\.yml@refs/tags/v.*$`
	if _, err := applyBump(dir, "1.3.2", install, shaPath, other, time.Now()); err == nil {
		t.Fatal("a bundle signed by another identity must be refused")
	}
	if b, _ := os.ReadFile(install); string(b) != applyInstall {
		t.Error("install.sh changed on a refused apply")
	}
}

func TestBundleSigner(t *testing.T) {
	b, err := os.ReadFile("testdata/v1.3.2.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	san, issuer, err := bundleSigner(b)
	if err != nil {
		t.Fatal(err)
	}
	if san != "https://github.com/stalwartlabs/stalwart/.github/workflows/ci.yml@refs/tags/v1.3.2" || issuer != "https://token.actions.githubusercontent.com" {
		t.Fatalf("san=%q issuer=%q", san, issuer)
	}
	if _, _, err := bundleSigner([]byte(`{"verificationMaterial":{}}`)); err == nil {
		t.Fatal("a bundle without a certificate must be refused")
	}
}
