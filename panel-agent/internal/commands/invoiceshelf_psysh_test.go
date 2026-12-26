package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// psyshTestEnv points the finalise step at a temporary staging root, makes the
// tenant "lookup" return the test process's own ids (so a descriptor chown
// succeeds without root) and captures every run.
func psyshTestEnv(t *testing.T, runErr error) (root string, runs *[]phpScriptRun) {
	t.Helper()
	root = t.TempDir()
	oldStage, oldIDs, oldExec := psyshStagingDir, psyshLookupIDs, invoiceshelfFinaliseExec
	t.Cleanup(func() { psyshStagingDir, psyshLookupIDs, invoiceshelfFinaliseExec = oldStage, oldIDs, oldExec })
	psyshStagingDir = func(prefix string) (string, error) {
		d, err := os.MkdirTemp(root, prefix)
		if err != nil {
			return "", err
		}
		return d, os.Chmod(d, 0o755)
	}
	psyshLookupIDs = func(string) (uint32, uint32, error) {
		return uint32(os.Getuid()), uint32(os.Getgid()), nil
	}
	got := []phpScriptRun{}
	invoiceshelfFinaliseExec = func(_ context.Context, r phpScriptRun) ([]byte, error) {
		got = append(got, r)
		return nil, runErr
	}
	return root, &got
}

func psyshTestReq() invoiceshelfInstallReq {
	return invoiceshelfInstallReq{OSUser: "alice", AdminEmail: "a@example.com", AdminPass: "x"}
}

func TestInvoiceShelfFinalise_PrivateRandomConfigDir(t *testing.T) {
	root, runs := psyshTestEnv(t, nil)
	// Names an attacker could pre-create at the old fixed path.
	old := filepath.Join(os.TempDir(), "jabali-psysh-alice")
	var homes []string
	for i := 0; i < 2; i++ {
		if _, err := invoiceshelfFinalise(context.Background(), psyshTestReq(), "php8.4", "/srv/app"); err != nil {
			t.Fatal(err)
		}
		env := (*runs)[i].Env
		home := env["XDG_CONFIG_HOME"]
		homes = append(homes, home)
		// Judge only the part below the test's own root (it can hold the test name).
		if below := strings.TrimPrefix(home, root); strings.Contains(below, "jabali-psysh") || strings.Contains(below, "alice") {
			t.Errorf("XDG_CONFIG_HOME %q is fixed/guessable or under /tmp", home)
		}
		if home == old {
			t.Errorf("XDG_CONFIG_HOME is the old fixed path")
		}
		if !strings.HasPrefix(home, root+string(filepath.Separator)) {
			t.Errorf("XDG_CONFIG_HOME %q not under the staging root %q", home, root)
		}
		cfg := env["PSYSH_CONFIG"]
		if cfg == "" || filepath.Dir(cfg) != filepath.Dir(home) {
			t.Errorf("PSYSH_CONFIG %q must be a file in the same random parent as %q", cfg, home)
		}
	}
	if homes[0] == homes[1] {
		t.Errorf("two installs for one user shared a config dir: %q", homes[0])
	}
}

// The production default must be the staging helper, not os.TempDir.
func TestPsyshStagingDir_DefaultIsStagingHelper(t *testing.T) {
	if reflect.ValueOf(psyshStagingDir).Pointer() != reflect.ValueOf(stagingMkdirTemp).Pointer() {
		t.Error("psyshStagingDir default is not stagingMkdirTemp")
	}
}

func TestInvoiceShelfFinalise_OldFixedNameIgnored(t *testing.T) {
	// The code must never look at the old fixed name; plant one in the real
	// temp dir area of this test (not the real /tmp) and check it is untouched.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	_, runs := psyshTestEnv(t, nil)
	oldDir := filepath.Join(tmp, "jabali-psysh-alice")
	if err := os.Mkdir(oldDir, 0o777); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(oldDir, "psysh", "config.php")
	if err := os.MkdirAll(filepath.Dir(marker), 0o777); err != nil || os.WriteFile(marker, []byte("<?php evil();"), 0o666) != nil {
		t.Fatal("setup")
	}
	if _, err := invoiceshelfFinalise(context.Background(), psyshTestReq(), "php8.4", "/srv/app"); err != nil {
		t.Fatalf("pre-existing old name broke the run: %v", err)
	}
	if b, _ := os.ReadFile(marker); string(b) != "<?php evil();" {
		t.Error("old directory was modified")
	}
	if strings.Contains((*runs)[0].Env["XDG_CONFIG_HOME"], oldDir) {
		t.Error("run used the old directory")
	}
	// A regular file at the old name must not matter either.
	fileAt := filepath.Join(tmp, "jabali-psysh-bob")
	if err := os.WriteFile(fileAt, []byte("x"), 0o666); err != nil {
		t.Fatal(err)
	}
	r := psyshTestReq()
	r.OSUser = "bob"
	if _, err := invoiceshelfFinalise(context.Background(), r, "php8.4", "/srv/app"); err != nil {
		t.Fatalf("regular file at old name broke the run: %v", err)
	}
}

func TestInvoiceShelfFinalise_DescriptorCreatedPrivateDir(t *testing.T) {
	_, runs := psyshTestEnv(t, nil)
	var seen os.FileInfo
	var cfgBody []byte
	invoiceshelfFinaliseExec = func(_ context.Context, r phpScriptRun) ([]byte, error) {
		*runs = append(*runs, r)
		var err error
		if seen, err = os.Stat(r.Env["XDG_CONFIG_HOME"]); err != nil {
			t.Fatal(err)
		}
		cfgBody, _ = os.ReadFile(r.Env["PSYSH_CONFIG"])
		ci, err := os.Stat(r.Env["PSYSH_CONFIG"])
		if err != nil || ci.Mode().Perm() != 0o644 || !ci.Mode().IsRegular() {
			t.Errorf("PSYSH_CONFIG must be a 0644 regular file: %v %v", ci, err)
		}
		pi, _ := os.Stat(filepath.Dir(r.Env["XDG_CONFIG_HOME"]))
		if pi.Mode().Perm() != 0o755 {
			t.Errorf("parent mode %v, want 0755", pi.Mode().Perm())
		}
		return nil, nil
	}
	if _, err := invoiceshelfFinalise(context.Background(), psyshTestReq(), "php8.4", "/srv/app"); err != nil {
		t.Fatal(err)
	}
	if !seen.IsDir() || seen.Mode().Perm() != 0o700 {
		t.Errorf("config dir mode %v, want a 0700 directory", seen.Mode())
	}
	if st := seen.Sys().(*syscall.Stat_t); int(st.Uid) != os.Getuid() {
		t.Errorf("config dir uid %d, want the tenant's", st.Uid)
	}
	if string(cfgBody) != "<?php return [];\n" {
		t.Errorf("config body %q", cfgBody)
	}
}

func TestPsyshConfigHome_PathBasedHelperGone(t *testing.T) {
	for _, f := range []string{"invoiceshelf_install.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"psyshConfigHome", `"/tmp/jabali-psysh`, `"mkdir", "-m", "0700", "-p"`} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s still contains %q", f, bad)
			}
		}
	}
}

func TestInvoiceShelfFinalise_ParentRemoved(t *testing.T) {
	for name, runErr := range map[string]error{"success": nil, "failing run": errors.New("boom")} {
		t.Run(name, func(t *testing.T) {
			root, _ := psyshTestEnv(t, runErr)
			_, err := invoiceshelfFinalise(context.Background(), psyshTestReq(), "php8.4", "/srv/app")
			if (err != nil) != (runErr != nil) {
				t.Fatalf("err = %v", err)
			}
			if ents, _ := os.ReadDir(root); len(ents) != 0 {
				t.Errorf("staging root not empty after run: %v", ents)
			}
		})
	}
}

func TestInvoiceShelfFinalise_SetupFailureCleansUp(t *testing.T) {
	root, runs := psyshTestEnv(t, nil)
	psyshLookupIDs = func(string) (uint32, uint32, error) { return 0, 0, errors.New("no such user") }
	if _, err := invoiceshelfFinalise(context.Background(), psyshTestReq(), "php8.4", "/srv/app"); err == nil {
		t.Fatal("expected error")
	}
	if len(*runs) != 0 {
		t.Error("finalise ran despite setup failure")
	}
	if ents, _ := os.ReadDir(root); len(ents) != 0 {
		t.Errorf("parent left behind: %v", ents)
	}
}
