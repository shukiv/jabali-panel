package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GH #2650: a vsftpd session runs as the FTP user, so the passive data socket
// is the user's. With egress enforced, the LIST reply to the client's
// ephemeral port went through the user's chain and was dropped: FTP logged in,
// then "Failed to retrieve directory listing". Replies from vsftpd's passive
// range are accepted; nothing the user opens is.

const pasvRule = "tcp sport 40000-40100 ct direction reply accept"

func renderOneEnforced(t *testing.T, pasv [2]int) string {
	t.Helper()
	d := CanonicalDefaults()
	d.FTPPassive = pasv
	users := []EgressUser{{Username: "ftpuser", State: "enforced", UID: 5001}}
	return RenderEgressNFT(users, d, nil, func(string) bool { return true })
}

func TestRenderEgressNFT_FTPPassiveRepliesAcceptedBeforeTheDrop(t *testing.T) {
	out := renderOneEnforced(t, [2]int{40000, 40100})
	rule := strings.Index(out, pasvRule)
	drop := strings.Index(out, "counter name user_ftpuser_drops drop")
	if rule < 0 {
		t.Fatalf("no passive-reply accept in the user's chain\n%s", out)
	}
	if drop < 0 || rule > drop {
		t.Errorf("passive-reply accept must come before the chain's drop\n%s", out)
	}
	// Scope guard: only the reply direction, never a plain source-port accept
	// (a connection the user opens from that port).
	if strings.Contains(out, "tcp sport 40000-40100 accept") {
		t.Errorf("source-port accept without ct direction reply\n%s", out)
	}
}

func TestRenderEgressNFT_NoFTPNoPassiveRule(t *testing.T) {
	if out := renderOneEnforced(t, [2]int{}); strings.Contains(out, "ct direction reply") {
		t.Errorf("no vsftpd passive range, but a reply accept was rendered\n%s", out)
	}
}

func TestVsftpdPassiveRange(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, tc := range map[string]struct {
		body string
		want [2]int
	}{
		"install.sh":   {"listen=YES\npasv_enable=YES\npasv_min_port=40000\npasv_max_port=40100\n", [2]int{40000, 40100}},
		"no range":     {"listen=YES\n", [2]int{}},
		"privileged":   {"pasv_min_port=20\npasv_max_port=40100\n", [2]int{}},
		"reversed":     {"pasv_min_port=40100\npasv_max_port=40000\n", [2]int{}},
		"out of range": {"pasv_min_port=40000\npasv_max_port=70000\n", [2]int{}},
		"not a number": {"pasv_min_port=4e4\npasv_max_port=40100\n", [2]int{}},
	} {
		if got := vsftpdPassiveRange(write(strings.ReplaceAll(name, " ", "_"), tc.body)); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
	if got := vsftpdPassiveRange(filepath.Join(dir, "missing")); got != ([2]int{}) {
		t.Errorf("missing vsftpd.conf: got %v, want none", got)
	}
}
