package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/accountguard"
)

// The system pool "pma" has no OS account of its own: its unit runs as
// www-data. The config test, the owner of its error log and the install script
// must all name the same account.

func TestConfTestSystemPoolRunsAsItsUnitUser(t *testing.T) {
	rec, logDir := stubConfTestRun(t, fpmOwner{UID: 33, GID: 33, Groups: []uint32{33}}, nil)
	pinSlug(t, "pma", "8.4")
	if err := runFPMConfigTest(context.Background(), "pma"); err != nil {
		t.Fatal(err)
	}
	if len(rec.users) != 1 || rec.users[0] != "www-data" {
		t.Fatalf("looked up %q, want [www-data]", rec.users)
	}
	if rec.cred == nil || rec.cred.Uid != 33 || rec.cred.Gid != 33 {
		t.Fatalf("credential %+v, want uid 33 gid 33", rec.cred)
	}
	if len(rec.chowns) != 1 || rec.chowns[0] != [2]int{33, 33} {
		t.Fatalf("error log of pma chowned to %v, want 33:33", rec.chowns)
	}
	if _, err := os.Lstat(filepath.Join(logDir, "php-fpm-pma.log")); err != nil {
		t.Fatalf("error log: %v", err)
	}
}

func TestFPMPoolOSUser(t *testing.T) {
	for slug, want := range map[string]string{
		"pma":                               "www-data",
		"alice":                             "alice",
		"alice-php8.2":                      "alice",
		"alice-s0123456789abcdefghjkmnpqrs": "alice",
	} {
		if got := fpmPoolOSUser(slug); got != want {
			t.Errorf("fpmPoolOSUser(%q) = %q, want %q", slug, got, want)
		}
	}
	// Every system pool names an account.
	for _, slug := range accountguard.SystemFPMSlugs() {
		if fpmPoolOSUser(slug) == slug {
			t.Errorf("system pool %q has no OS account in fpmPoolOSUser", slug)
		}
	}
}

// install.sh writes User= of the pma unit; fpmPoolOSUser must agree.
func TestFPMPoolOSUserMatchesInstallScript(t *testing.T) {
	raw, err := os.ReadFile("../../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`jabali-fpm@pma\.service\.d/slice\.conf <<DROPINEOF\n\[Service\]\nUser=(\S+)\nGroup=(\S+)\n`)
	m := re.FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatal("the pma drop-in with User= and Group= was not found in install.sh")
	}
	if want := fpmPoolOSUser("pma"); m[1] != want || m[2] != want {
		t.Fatalf("install.sh runs pma as %s:%s, fpmPoolOSUser says %s", m[1], m[2], want)
	}
}

// A rules push that wrote active.rules and left a pool on the old rules is not
// an error: the response carries the failures, so the panel can record them.
func TestSnuffleupagusApplyGateFailureIsInTheResponse(t *testing.T) {
	useSnuffleupagusTempPaths(t)
	resetRetryState(t)
	failConfTest(t, true)
	t.Setenv("JABALI_PHP_POOL_SKIP_RELOAD", "")
	prev := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		switch {
		case len(args) > 0 && args[0] == "list-units":
			return exec.CommandContext(ctx, "printf", "jabali-fpm@alice.service loaded active running PHP-FPM\n")
		case len(args) > 0 && args[0] == "is-active":
			return exec.CommandContext(ctx, "printf", "active\n")
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })

	body, _ := json.Marshal(map[string]string{"body": "# rules\n"})
	res, err := snuffleupagusApplyHandler(context.Background(), body)
	if err != nil {
		t.Fatalf("a push that left a pool on old rules returned the error %v", err)
	}
	raw, _ := json.Marshal(res)
	var got struct {
		Sha256 string `json:"sha256"`
		Failed int    `json:"failed"`
		Pools  []struct {
			Unit   string `json:"unit"`
			OK     bool   `json:"ok"`
			Detail string `json:"detail"`
		} `json:"pools"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Sha256 == "" || got.Failed != 1 || len(got.Pools) != 1 ||
		got.Pools[0].Unit != "jabali-fpm@alice.service" || got.Pools[0].OK ||
		!strings.Contains(got.Pools[0].Detail, confTestErrLine) {
		t.Fatalf("response %s", raw)
	}
	if data, _ := os.ReadFile(snuffleupagusActiveRulesPath); string(data) != "# rules\n" {
		t.Fatalf("active.rules not written: %q", data)
	}
}

// Before or during the write of active.rules a failure is still an error.
func TestSnuffleupagusApplyWriteFailureStillErrors(t *testing.T) {
	useSnuffleupagusTempPaths(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	snuffleupagusActiveRulesDir = filepath.Join(blocker, "dir")
	body, _ := json.Marshal(map[string]string{"body": "# rules\n"})
	if _, err := snuffleupagusApplyHandler(context.Background(), body); err == nil {
		t.Fatal("a failed write of active.rules must be an error")
	}
	if _, err := snuffleupagusApplyHandler(context.Background(), []byte(`{}`)); err == nil {
		t.Fatal("an empty body must be an error")
	}
}

// The response of snuffleupagus.apply_rules, as the panel reads it: the same
// fixture is decoded by the panel's reconciler tests.
func TestSnuffleupagusApplyResponseContract(t *testing.T) {
	raw, err := os.ReadFile("../../../panel-api/internal/agent/testdata/snuffleupagus_apply_rules_response.json")
	if err != nil {
		t.Fatal(err)
	}
	var typed snuffleupagusApplyResponse
	if err := json.Unmarshal(raw, &typed); err != nil {
		t.Fatal(err)
	}
	back, _ := json.Marshal(typed)
	var want, got any
	_ = json.Unmarshal(raw, &want)
	_ = json.Unmarshal(back, &got)
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("fixture and response type differ\nfixture: %s\nagent:   %s", raw, back)
	}
}
