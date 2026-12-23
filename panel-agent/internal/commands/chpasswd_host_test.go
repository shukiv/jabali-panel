package commands

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func zzs30User(t *testing.T) (name string, uid uint32) {
	t.Helper()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	name = "zzs30" + hex.EncodeToString(b)
	if out, err := exec.Command("useradd", "-m", name).CombinedOutput(); err != nil {
		t.Fatalf("useradd %s: %v: %s", name, err, out)
	}
	t.Cleanup(func() { _ = exec.Command("userdel", "-r", name).Run() })
	out, err := exec.Command("id", "-u", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 32)
	return name, uint32(n)
}

func shadowHash(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("getent", "shadow", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// A secret carrying a second `user:pw` line must not reach another account.
func TestChpasswd_RealHost_CanaryUntouched(t *testing.T) {
	requireHostMutationAllowed(t)
	withRealExec(t)
	victim, uid := zzs30User(t)
	canary, _ := zzs30User(t)
	before := shadowHash(t, canary)
	evil := "Passw0rd-long-12\n" + canary + ":Other-pw-long-34"

	if aerr := chpasswdStdin(context.Background(), victim, evil); aerr == nil {
		t.Fatal("ftp path accepted a secret with a line break")
	}
	raw, _ := json.Marshal(userPasswordParams{Username: victim, Password: evil, ExpectedUID: &uid})
	if _, err := userPasswordHandler(context.Background(), raw); err == nil {
		t.Fatal("user.password accepted a secret with a line break")
	}
	if after := shadowHash(t, canary); after != before {
		t.Fatalf("canary shadow entry changed:\nbefore %q\nafter  %q", before, after)
	}
}
