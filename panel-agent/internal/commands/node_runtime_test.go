package commands

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// The fixtures in testdata/noderuntime were made once and committed:
//   - testkey.asc: the PUBLIC half of a throwaway signing key (not pinned
//     anywhere; its private half was never kept);
//   - latest/ and v24.29.0/: tiny fake releases, with a SHASUMS256.txt that
//     key signed;
//   - real/: the real SHASUMS256.txt and .sig of Node.js 24.23.0, signed by
//     a pinned releaser, to check the embedded keyring end to end.
const nodeFixtures = "testdata/noderuntime"

// needGpgv skips without gpgv and lets gpgv, alone, run for real: TestMain
// stubs every other command.
func needGpgv(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(nodeGpgvBin); err != nil {
		t.Skip("gpgv is not installed")
	}
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == nodeGpgvBin {
			return exec.CommandContext(ctx, name, args...)
		}
		return prev(ctx, name, args...)
	}
	t.Cleanup(func() { execCommandContext = prev })
}

func readFixture(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(nodeFixtures, rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func testKeyTrust(t *testing.T) ([]byte, string) {
	t.Helper()
	ring, err := dearmorPGPPublicKey(readFixture(t, "testkey.asc"))
	if err != nil {
		t.Fatal(err)
	}
	return ring, strings.TrimSpace(string(readFixture(t, "testkey.fpr")))
}

// distStub answers https://nodejs.org/dist/<path> from files, and records
// every request. offline fails the test on any request.
type distStub struct {
	t        *testing.T
	files    map[string][]byte
	redirect map[string]string
	offline  bool
	calls    []string
}

func (d *distStub) RoundTrip(req *http.Request) (*http.Response, error) {
	d.calls = append(d.calls, req.URL.String())
	if d.offline {
		d.t.Errorf("made a network call: %s", req.URL)
		return nil, errors.New("offline")
	}
	path := strings.TrimPrefix(req.URL.Path, "/dist/")
	resp := &http.Response{Request: req, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(nil))}
	if loc, ok := d.redirect[path]; ok {
		resp.StatusCode = http.StatusFound
		resp.Header.Set("Location", loc)
		return resp, nil
	}
	b, ok := d.files[path]
	if !ok || req.URL.Host != nodeDistHost {
		resp.StatusCode = http.StatusNotFound
		return resp, nil
	}
	resp.StatusCode = http.StatusOK
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return resp, nil
}

type nodeRuntimeEnv struct {
	dist    *distStub
	units   string
	systemd [][]string
}

// setupNodeRuntime points the runtime at temp dirs, the stub transport and
// the test key, and records systemctl calls without running them (other commands,
// gpgv among them, run for real).
func setupNodeRuntime(t *testing.T) *nodeRuntimeEnv {
	t.Helper()
	needGpgv(t)
	env := &nodeRuntimeEnv{units: t.TempDir()}
	env.dist = &distStub{t: t, files: map[string][]byte{}}
	for _, f := range []string{"SHASUMS256.txt", "SHASUMS256.txt.sig", "node-v24.30.0-linux-x64.tar.gz"} {
		env.dist.files["latest-v24.x/"+f] = readFixture(t, "latest/"+f)
	}
	for _, f := range []string{"SHASUMS256.txt", "SHASUMS256.txt.sig", "node-v24.29.0-linux-x64.tar.gz"} {
		env.dist.files["v24.29.0/"+f] = readFixture(t, "v24.29.0/"+f)
	}
	ring, fpr := testKeyTrust(t)

	prevRoot, prevUnits, prevArch, prevTrust, prevTransport, prevExec := nodeRuntimeRoot, nodeRuntimeUnitDir, nodeRuntimeGOARCH, nodeReleaseTrust, nodeDistTransport, execCommandContext
	nodeRuntimeRoot = filepath.Join(t.TempDir(), "node")
	nodeRuntimeUnitDir = env.units
	nodeRuntimeGOARCH = "amd64"
	nodeReleaseTrust = func() ([]byte, []string, error) { return ring, []string{fpr}, nil }
	nodeDistTransport = env.dist
	gpgvOnly := execCommandContext // set by needGpgv above
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "systemctl" || name == "systemd-run" {
			env.systemd = append(env.systemd, append([]string{name}, args...))
			// Record only: never reach the host's systemd.
			return gpgvOnly(ctx, "true")
		}
		return gpgvOnly(ctx, name, args...)
	}
	t.Cleanup(func() {
		nodeRuntimeRoot, nodeRuntimeUnitDir, nodeRuntimeGOARCH, nodeReleaseTrust, nodeDistTransport, execCommandContext = prevRoot, prevUnits, prevArch, prevTrust, prevTransport, prevExec
	})
	return env
}

func (e *nodeRuntimeEnv) writeUnit(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.units, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The real Node.js 24.23.0 SHASUMS256.txt verifies against the embedded,
// pinned keyring, and a changed byte does not.
func TestVerifyNodeShasums_RealReleaseAndTampered(t *testing.T) {
	needGpgv(t)
	ring, err := nodeReleaseKeyring()
	if err != nil {
		t.Fatal(err)
	}
	shasums, sig := readFixture(t, "real/SHASUMS256.txt"), readFixture(t, "real/SHASUMS256.txt.sig")
	if err := verifyNodeShasums(context.Background(), shasums, sig, ring, nodeReleaseFingerprints); err != nil {
		t.Fatalf("the real release must verify: %v", err)
	}
	rel, err := pickNodeRelease(shasums, "24", "x64", "")
	if err != nil || rel.Version != "24.23.0" || rel.File != "node-v24.23.0-linux-x64.tar.gz" {
		t.Fatalf("pick = %+v, %v", rel, err)
	}
	tampered := bytes.Replace(shasums, []byte("linux-x64.tar.gz"), []byte("linux-x64.tar.gZ"), 1)
	if err := verifyNodeShasums(context.Background(), tampered, sig, ring, nodeReleaseFingerprints); err == nil {
		t.Fatal("a changed SHASUMS256.txt must not verify")
	}
}

// A good signature by a key that is not pinned is refused, with the
// fingerprint in the message.
func TestVerifyNodeShasums_UnpinnedSignerIsRefused(t *testing.T) {
	needGpgv(t)
	ring, fpr := testKeyTrust(t)
	shasums, sig := readFixture(t, "latest/SHASUMS256.txt"), readFixture(t, "latest/SHASUMS256.txt.sig")
	if err := verifyNodeShasums(context.Background(), shasums, sig, ring, []string{fpr}); err != nil {
		t.Fatalf("the fixture must verify with its own key pinned: %v", err)
	}
	err := verifyNodeShasums(context.Background(), shasums, sig, ring, nodeReleaseFingerprints)
	if err == nil || !strings.Contains(err.Error(), "not pinned ("+fpr+")") {
		t.Fatalf("err = %v, want the unpinned-signer refusal", err)
	}
	// The real releasers' keyring doesn't hold the test key at all.
	real, _ := nodeReleaseKeyring()
	if err := verifyNodeShasums(context.Background(), shasums, sig, real, nodeReleaseFingerprints); err == nil {
		t.Fatal("a signature by a key outside the keyring must be refused")
	}
}

func TestPickNodeRelease_MajorArchAndVersion(t *testing.T) {
	sum := strings.Repeat("a", 64)
	shasums := []byte(sum + "  node-v24.30.0-linux-x64.tar.gz\n" +
		sum + "  node-v24.30.0-linux-arm64.tar.gz\n" +
		sum + "  node-v26.1.0-linux-x64.tar.gz\n" +
		sum + "  node-v24.30.0-linux-x64.tar.xz\n" +
		sum + "  ../node-v24.31.0-linux-x64.tar.gz\n" +
		"zz  node-v24.32.0-linux-x64.tar.gz\n")
	if r, err := pickNodeRelease(shasums, "24", "x64", ""); err != nil || r.Version != "24.30.0" {
		t.Fatalf("x64 = %+v, %v", r, err)
	}
	if r, err := pickNodeRelease(shasums, "24", "arm64", ""); err != nil || r.File != "node-v24.30.0-linux-arm64.tar.gz" {
		t.Fatalf("arm64 = %+v, %v", r, err)
	}
	if _, err := pickNodeRelease(shasums, "22", "x64", ""); err == nil {
		t.Fatal("a major the list doesn't have must fail, not cross to another major")
	}
	if _, err := pickNodeRelease(shasums, "24", "x64", "24.29.0"); err == nil {
		t.Fatal("a version the list doesn't have must fail")
	}
	two := append(append([]byte(nil), shasums...), []byte(sum+"  node-v24.30.1-linux-x64.tar.gz\n")...)
	if _, err := pickNodeRelease(two, "24", "x64", ""); err == nil {
		t.Fatal("two candidate tarballs must fail")
	}
}

// Install unpacks the verified release, flips current, keeps no download
// behind, owns nothing by the archive's uid and leaves no setuid or
// group/other-writable file. A second install of the same release makes no
// tarball download.
func TestInstallNodeRuntime_InstallsAndIsIdempotent(t *testing.T) {
	env := setupNodeRuntime(t)
	res, err := installNodeRuntime(context.Background(), "24", "")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.Version != "24.30.0" || nodeRuntimeCurrent("24") != "24.30.0" {
		t.Fatalf("res = %+v, current = %q", res, nodeRuntimeCurrent("24"))
	}
	if b, err := os.ReadFile(nodeRuntimeBin("24")); err != nil || !strings.Contains(string(b), "v24.30.0") {
		t.Fatalf("bin/node = %q, %v", b, err)
	}
	if target, err := filepath.EvalSymlinks(filepath.Join(nodeRuntimeRoot, "24", "current", "bin", "npm")); err != nil || !strings.HasSuffix(target, "npm-cli.js") {
		t.Fatalf("bin/npm resolves to %q, %v", target, err)
	}
	err = filepath.Walk(filepath.Join(nodeRuntimeRoot, "24"), func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != os.Getuid() {
			t.Errorf("%s is owned by uid %d (the archive said 1000)", path, st.Uid)
		}
		if fi.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || fi.Mode().Perm()&0o022 != 0 {
			t.Errorf("%s has mode %v", path, fi.Mode())
		}
		if fi.IsDir() && fi.Mode().Perm() != 0o755 {
			t.Errorf("dir %s has mode %v, want 0755", path, fi.Mode().Perm())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(filepath.Join(nodeRuntimeRoot, ".staging")); len(left) != 0 {
		t.Fatalf("download left behind: %v", left)
	}

	env.dist.calls = nil
	res, err = installNodeRuntime(context.Background(), "24", "")
	if err != nil || res.Changed {
		t.Fatalf("second install = %+v, %v; want no change", res, err)
	}
	for _, c := range env.dist.calls {
		if strings.HasSuffix(c, ".tar.gz") {
			t.Fatalf("an installed release was downloaded again: %v", env.dist.calls)
		}
	}
}

// --version installs an older patch only when nothing newer is installed;
// it never goes back.
func TestInstallNodeRuntime_NeverDowngrades(t *testing.T) {
	env := setupNodeRuntime(t)
	if _, err := installNodeRuntime(context.Background(), "24", ""); err != nil {
		t.Fatal(err)
	}
	env.dist.offline = true
	if _, err := installNodeRuntime(context.Background(), "24", "24.29.0"); err == nil || !strings.Contains(err.Error(), "never goes back") {
		t.Fatalf("err = %v, want the downgrade refusal", err)
	}
	if nodeRuntimeCurrent("24") != "24.30.0" {
		t.Fatal("a refused downgrade changed current")
	}
}

// A major outside the allowlist, a version of another major, and a version
// that isn't one are refused before any network call.
func TestInstallNodeRuntime_RefusesBadRequests(t *testing.T) {
	env := setupNodeRuntime(t)
	env.dist.offline = true
	for _, tc := range []struct{ major, version string }{
		{"22", ""}, {"20", ""}, {"../24", ""}, {"24", "26.1.0"}, {"24", "24.1"}, {"24", "24.1.0;rm"},
	} {
		if _, err := installNodeRuntime(context.Background(), tc.major, tc.version); err == nil {
			t.Errorf("install %q %q must be refused", tc.major, tc.version)
		}
	}
}

// A tarball whose sha256 isn't the signed one is refused; current is not
// touched and nothing is left behind.
func TestInstallNodeRuntime_WrongSHARefused(t *testing.T) {
	env := setupNodeRuntime(t)
	if _, err := installNodeRuntime(context.Background(), "24", "24.29.0"); err != nil {
		t.Fatal(err)
	}
	env.dist.files["latest-v24.x/node-v24.30.0-linux-x64.tar.gz"] = env.dist.files["v24.29.0/node-v24.29.0-linux-x64.tar.gz"]
	_, err := installNodeRuntime(context.Background(), "24", "")
	if err == nil || !strings.Contains(err.Error(), "does not match SHASUMS256.txt") {
		t.Fatalf("err = %v, want the sha mismatch", err)
	}
	if nodeRuntimeCurrent("24") != "24.29.0" {
		t.Fatal("a failed install moved current")
	}
	entries, _ := os.ReadDir(filepath.Join(nodeRuntimeRoot, "24"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("left %s behind", e.Name())
		}
	}
	if f := readNodeRuntimeError("24"); !strings.Contains(f.Error, "does not match") {
		t.Fatalf("the failure isn't recorded for the admin: %+v", f)
	}
}

// A redirect away from https://nodejs.org is refused, and so is a
// SHASUMS256.txt over the size cap.
func TestInstallNodeRuntime_RedirectAndSizeCaps(t *testing.T) {
	env := setupNodeRuntime(t)
	env.dist.redirect = map[string]string{"latest-v24.x/SHASUMS256.txt": "https://evil.example/SHASUMS256.txt"}
	if _, err := installNodeRuntime(context.Background(), "24", ""); err == nil || !strings.Contains(err.Error(), "refusing a redirect") {
		t.Fatalf("err = %v, want the redirect refusal", err)
	}
	env.dist.redirect = nil
	env.dist.files["latest-v24.x/SHASUMS256.txt"] = bytes.Repeat([]byte("x"), nodeDistSmallMax+1)
	if _, err := installNodeRuntime(context.Background(), "24", ""); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want the size cap", err)
	}
}

// Update with no major installed does nothing and calls no one.
func TestUpdateNodeRuntimes_NothingInstalledMeansNoNetwork(t *testing.T) {
	env := setupNodeRuntime(t)
	env.dist.offline = true
	res, err := updateNodeRuntimes(context.Background())
	if err != nil || len(res) != 0 {
		t.Fatalf("update = %v, %v", res, err)
	}
}

// Update moves an installed major to its newest patch and try-restarts only
// the apps that run that major; it keeps the previous release.
func TestUpdateNodeRuntimes_PatchesAndRestartsOnlyThatMajor(t *testing.T) {
	env := setupNodeRuntime(t)
	if _, err := installNodeRuntime(context.Background(), "24", "24.29.0"); err != nil {
		t.Fatal(err)
	}
	env.writeUnit(t, "jabali-app-A24.service", "ExecStart="+nodeRuntimeRoot+"/24/current/bin/node server.js\n")
	env.writeUnit(t, "jabali-app-B26.service", "ExecStart="+nodeRuntimeRoot+"/26/current/bin/node server.js\n")
	env.writeUnit(t, "jabali-app-C22.service", "ExecStart=/usr/bin/node server.js\n")
	env.systemd = nil

	res, err := updateNodeRuntimes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Version != "24.30.0" || res[0].Previous != "24.29.0" {
		t.Fatalf("update = %+v", res)
	}
	if len(env.systemd) != 1 || strings.Join(env.systemd[0], " ") != "systemctl try-restart jabali-app-A24.service" {
		t.Fatalf("systemctl calls = %v, want one try-restart of the 24 app", env.systemd)
	}
	if got := nodeRuntimeVersions("24"); strings.Join(got, ",") != "24.29.0,24.30.0" {
		t.Fatalf("kept %v, want the new release and the one before", got)
	}
}

// Remove is refused while an app runs the major, and for 22.
func TestRemoveNodeRuntime_RefusedWhileInUse(t *testing.T) {
	env := setupNodeRuntime(t)
	if _, err := installNodeRuntime(context.Background(), "24", ""); err != nil {
		t.Fatal(err)
	}
	env.writeUnit(t, "jabali-app-A24.service", "ExecStart="+nodeRuntimeRoot+"/24/current/bin/npm run start\n")
	if err := removeNodeRuntime("24"); err == nil || !strings.Contains(err.Error(), "jabali-app-A24.service") {
		t.Fatalf("err = %v, want the in-use refusal", err)
	}
	if err := removeNodeRuntime("22"); err == nil {
		t.Fatal("the system's 22 must not be removable")
	}
	if err := os.Remove(filepath.Join(env.units, "jabali-app-A24.service")); err != nil {
		t.Fatal(err)
	}
	if err := removeNodeRuntime("24"); err != nil {
		t.Fatal(err)
	}
	if nodeRuntimeCurrent("24") != "" {
		t.Fatal("24 is still installed")
	}
}

// --- the strict extractor ---

type tarEntry struct {
	name, link string
	typ        byte
	mode       int64
	body       string
}

func gzTar(t *testing.T, entries []tarEntry) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.typ, Mode: e.mode, Size: int64(len(e.body)), Uid: 1000, Gid: 1000}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "r.tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExtractNodeRuntime_RefusesUnsafeEntries(t *testing.T) {
	top := "node-v24.30.0-linux-x64"
	ok := tarEntry{name: top + "/bin/node", typ: tar.TypeReg, mode: 0o755, body: "x"}
	for name, bad := range map[string]tarEntry{
		"traversal":           {name: top + "/../etc/passwd", typ: tar.TypeReg, mode: 0o644, body: "x"},
		"absolute":            {name: "/etc/passwd", typ: tar.TypeReg, mode: 0o644, body: "x"},
		"outside the top dir": {name: "other/bin/node", typ: tar.TypeReg, mode: 0o644, body: "x"},
		"hardlink":            {name: top + "/bin/hl", link: top + "/bin/node", typ: tar.TypeLink},
		"device":              {name: top + "/dev", typ: tar.TypeChar},
		"fifo":                {name: top + "/fifo", typ: tar.TypeFifo},
		"absolute symlink":    {name: top + "/bin/sh", link: "/bin/sh", typ: tar.TypeSymlink},
		"out-of-tree symlink": {name: top + "/bin/up", link: "../../../etc", typ: tar.TypeSymlink},
		"symlink to the root": {name: top + "/lib/x", link: "..", typ: tar.TypeSymlink},
	} {
		t.Run(name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "d")
			if err := os.Mkdir(dest, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := extractNodeRuntime(gzTar(t, []tarEntry{ok, bad}), dest, top); err == nil {
				t.Fatal("must be refused")
			}
		})
	}
}

// Links that each stay inside the tree on their own can still chain out of
// it; the final pass resolves every link for real.
func TestExtractNodeRuntime_RefusesAChainedEscape(t *testing.T) {
	top := "node-v24.30.0-linux-x64"
	dest := filepath.Join(t.TempDir(), "d")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	archive := gzTar(t, []tarEntry{
		{name: top + "/c", typ: tar.TypeDir, mode: 0o755},
		{name: top + "/a/b/s", link: "../../c", typ: tar.TypeSymlink},
		{name: top + "/a/b/x", link: "s/../..", typ: tar.TypeSymlink},
	})
	if err := extractNodeRuntime(archive, dest, top); err == nil {
		t.Fatal("a symlink chain that leaves the tree must be refused")
	}
}

// The keys node.runtime.list answers with; the panel's nodeversions package
// decodes the same keys (its listJSON fixture).
func TestNodeRuntimeList_WireShape(t *testing.T) {
	b, err := json.Marshal(nodeRuntimeListResponse{
		Arch:     "x64",
		Majors:   []nodeRuntimeEntry{{Major: "24", System: true, Installed: true, Version: "24.1.0", Versions: []string{"24.1.0"}, LastError: "e", LastErrorAt: "t"}},
		OpState:  "inactive",
		OpResult: "success",
	})
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	var majors []map[string]any
	if err := json.Unmarshal(top["majors"], &majors); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"arch", "majors", "op_state", "op_result"} {
		if _, ok := top[k]; !ok {
			t.Errorf("missing %q", k)
		}
	}
	for _, k := range []string{"major", "system", "installed", "version", "versions", "last_error", "last_error_at"} {
		if _, ok := majors[0][k]; !ok {
			t.Errorf("missing majors[].%q", k)
		}
	}
}

// A run that holds the lock makes the next one a busy refusal that comes
// back as it is, so the CLI skips it without an alert, and no major's last
// error is overwritten.
func TestUpdateNodeRuntimes_BusyComesBackAsIs(t *testing.T) {
	setupNodeRuntime(t)
	if _, err := installNodeRuntime(context.Background(), "24", "24.29.0"); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockNodeRuntime()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	_, err = nodeRuntimeUpdateHandler(context.Background(), nil)
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != agentwire.CodeFailedPrecondition || ae.Message != agentwire.MsgNodeRuntimeBusy {
		t.Fatalf("update while locked: %v, want the busy refusal", err)
	}
	if _, err := os.Stat(nodeRuntimeErrorPath("24")); !os.IsNotExist(err) {
		t.Fatalf("a busy refusal was recorded as 24's last error (%v)", err)
	}
}

// A run cut short (the agent restarted mid-download) leaves its download and
// half-made tree; the next run clears them.
func TestInstallNodeRuntime_ClearsWhatACutRunLeft(t *testing.T) {
	setupNodeRuntime(t)
	staging := filepath.Join(nodeRuntimeRoot, ".staging")
	stale := []string{
		filepath.Join(staging, "node-v24.30.0-linux-x64.tar.gz.abc123"),
		filepath.Join(nodeRuntimeRoot, "24", ".tmp-24.28.0", "bin", "node"),
	}
	for _, f := range stale {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(nodeRuntimeRoot, "24", ".current.def456")
	if err := os.Symlink("24.28.0", link); err != nil {
		t.Fatal(err)
	}
	if _, err := installNodeRuntime(context.Background(), "24", "24.29.0"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{stale[0], filepath.Join(nodeRuntimeRoot, "24", ".tmp-24.28.0"), link} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there", p)
		}
	}
}

// The daily update runs in its own unit: while it runs, the admin can't start
// another install or update, and the list shows it running.
func TestNodeRuntime_TheDailyUpdateCountsAsRunning(t *testing.T) {
	env := setupNodeRuntime(t)
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "systemctl" && len(args) == 2 && args[0] == "is-active" && args[1] == nodeRuntimeTimerUnit {
			return exec.CommandContext(ctx, "echo", "activating")
		}
		return prev(ctx, name, args...)
	}
	_, err := nodeRuntimeStartOpHandler(context.Background(), json.RawMessage(`{"action":"install","major":"26"}`))
	var ae *agentwire.AgentError
	if !errors.As(err, &ae) || ae.Code != agentwire.CodeFailedPrecondition {
		t.Fatalf("start_op during the daily update: %v, want a refusal", err)
	}
	for _, c := range env.systemd {
		if c[0] == "systemd-run" {
			t.Fatalf("started a unit anyway: %v", c)
		}
	}
	if got := listNodeRuntimes(context.Background()); got.OpState != "activating" {
		t.Fatalf("op_state = %q, want activating", got.OpState)
	}
}
