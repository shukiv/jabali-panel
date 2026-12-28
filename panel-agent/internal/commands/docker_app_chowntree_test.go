package commands

import (
	"os"
	"strings"
	"testing"
)

// TestDockerAppInstall_VolumeOwnerUsesFdChownTree pins that the install
// handler sets volume ownership by file descriptor (fsperm.ChownTree, anchored
// at dockerAppDataRoot) and not by path. The walk itself is covered by
// internal/fsperm TestChownTree_DirectorySwappedForALinkMidWalk.
func TestDockerAppInstall_VolumeOwnerUsesFdChownTree(t *testing.T) {
	raw, err := os.ReadFile("docker_app.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	start := strings.Index(src, "func dockerAppInstallHandler(")
	if start < 0 {
		t.Fatal("dockerAppInstallHandler not found")
	}
	body := src[start:]
	if end := strings.Index(body[1:], "\nfunc "); end >= 0 {
		body = body[:end+1]
	}
	if !strings.Contains(body, "fsperm.ChownTree(dockerAppDataRoot, vd, uid, gid)") {
		t.Error("install handler must call fsperm.ChownTree(dockerAppDataRoot, vd, uid, gid)")
	}
	if strings.Contains(body, "lchownTree(") {
		t.Error("install handler must not re-own volumes by path (lchownTree)")
	}
}
