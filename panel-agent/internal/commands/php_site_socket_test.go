package commands

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testSiteSockA = "/run/php/jabali-alice/s-01arz3ndektsv4rrffq69g5fav.sock"
	testSiteSockB = "/run/php/jabali-bob/s-01bx5zzkbkactav9wevgemmvry.sock"
)

// listenUnix binds a real unix socket at path (the directory is created).
func listenUnix(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen %s: %v", path, err)
	}
	t.Cleanup(func() { l.Close() })
}

// TestVhostFPMSocket: a domain's vhost uses its site socket only when that is
// the expected path for the domain and a live socket; anything else falls back
// to the account socket (GH #2680).
func TestVhostFPMSocket(t *testing.T) {
	// Short root: unix socket paths are capped at 108 bytes.
	root, err := os.MkdirTemp("", "vs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })

	const domainID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	const otherID = "01BX5ZZKBKACTAV9WEVGEMMVRY"
	poolDir := filepath.Join(root, "jabali-bob")
	account := filepath.Join(poolDir, "fpm.sock")
	site := filepath.Join(poolDir, "s-01arz3ndektsv4rrffq69g5fav.sock")
	listenUnix(t, account)
	listenUnix(t, site)

	regular := filepath.Join(root, "jabali-bob", "s-01bx5zzkbkactav9wevgemmvry.sock")
	if err := os.WriteFile(regular, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	otherDir := filepath.Join(root, "jabali-alice", "s-01arz3ndektsv4rrffq69g5fav.sock")
	listenUnix(t, otherDir)

	tests := []struct {
		name     string
		domainID string
		siteSock string
		want     string
	}{
		{"live site socket at the expected path", domainID, site, site},
		{"site socket missing from the request", domainID, "", account},
		{"site socket is for another domain", otherID, site, account},
		{"site socket in another account's dir", domainID, otherDir, account},
		{"site socket path is a regular file", otherID, regular, account},
		{"domain id is not a ULID", "../x", site, account},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := domainCreateParams{FPMSocket: account, FPMSiteSocket: tt.siteSock, DomainID: tt.domainID}
			if got := vhostFPMSocket(p); got != tt.want {
				t.Errorf("vhostFPMSocket = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOwnerPoolSocketAcceptsSiteSocket(t *testing.T) {
	if !ownerPoolSocket(testSiteSockA, "alice") {
		t.Errorf("alice's own site socket must belong to alice")
	}
	if ownerPoolSocket(testSiteSockB, "alice") {
		t.Errorf("bob's site socket must not belong to alice")
	}
}

func TestWithVhostFPMSocketMovesToSiteSocket(t *testing.T) {
	body := []byte("location ~ \\.php$ {\n    fastcgi_pass unix:/run/php/jabali-alice/fpm.sock;\n}\n")
	got, ok := withVhostFPMSocket(body, "alice", testSiteSockA)
	if !ok {
		t.Fatal("snippet not moved to the site socket")
	}
	if !strings.Contains(string(got), "fastcgi_pass unix:"+testSiteSockA+";") {
		t.Errorf("snippet does not pass to the site socket:\n%s", got)
	}
}

// GH #2680: a dedicated master's socket is /run/php/jabali-<slug>-s<ULID>/fpm.sock.
// Only its owner's socket counts as the owner's pool (decision 6: exact owner).
func TestOwnerPoolSocketDedicatedMaster(t *testing.T) {
	const ulid = "01m8vp1fn0hdymv0hq2j5p7bq0"
	tests := []struct {
		name   string
		socket string
		owner  string
		want   bool
	}{
		{"default-version dedicated", "/run/php/jabali-alice-s" + ulid + "/fpm.sock", "alice", true},
		{"versioned dedicated", "/run/php/jabali-alice-php8.2-s" + ulid + "/fpm.sock", "alice", true},
		{"another account's dedicated", "/run/php/jabali-bob-s" + ulid + "/fpm.sock", "alice", false},
		{"prefix-sharing account", "/run/php/jabali-alicex-s" + ulid + "/fpm.sock", "alice", false},
		{"dedicated socket with a bad ULID", "/run/php/jabali-alice-s" + "ilo0" + ulid[4:] + "/fpm.sock", "alice", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ownerPoolSocket(tt.socket, tt.owner); got != tt.want {
				t.Errorf("ownerPoolSocket(%q, %q) = %v, want %v", tt.socket, tt.owner, got, tt.want)
			}
		})
	}
}

// GH #2680 step 2: a dedicated domain's vhost moves to the dedicated master's
// socket (/run/php/jabali-<slug>-s<id>/fpm.sock) only while that socket is live.
func TestVhostFPMSocketDedicatedMaster(t *testing.T) {
	root, err := os.MkdirTemp("", "vd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })

	const domainID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	account := filepath.Join(root, "jabali-alice", "fpm.sock")
	dedicated := filepath.Join(root, "jabali-alice-s01arz3ndektsv4rrffq69g5fav", "fpm.sock")
	section := filepath.Join(root, "jabali-alice", "s-01arz3ndektsv4rrffq69g5fav.sock")

	// Dedicated socket not up yet: the domain stays on the section socket.
	p := domainCreateParams{FPMSocket: account, FPMSiteSocket: dedicated, DomainID: domainID}
	if got := vhostFPMSocket(p); got == dedicated {
		t.Fatalf("dedicated socket used before it is live: %q", got)
	}

	listenUnix(t, dedicated)
	if got := vhostFPMSocket(p); got != dedicated {
		t.Errorf("live dedicated socket not used: got %q, want %q", got, dedicated)
	}

	// A dedicated socket for another domain is not this domain's master.
	other := domainCreateParams{FPMSocket: account, FPMSiteSocket: dedicated, DomainID: "01BX5ZZKBKACTAV9WEVGEMMVRY"}
	if got := vhostFPMSocket(other); got == dedicated {
		t.Errorf("dedicated socket accepted for a different domain ID")
	}
	_ = section
}
