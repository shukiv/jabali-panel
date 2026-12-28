package commands

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/appseccfg"
)

// unreadable makes path mode 0 for the test and returns a check that the file
// still has mode 0 and its old bytes.
func unreadable(t *testing.T, path string) (check func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root can read a 000 file")
	}
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	return func() {
		t.Helper()
		if fi, serr := os.Stat(path); serr != nil || fi.Mode().Perm() != 0 {
			t.Fatalf("%s: mode changed or file gone: %v (%v)", path, fi, serr)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if got, rerr := os.ReadFile(path); rerr != nil || string(got) != string(old) {
			t.Fatalf("%s changed: %q (%v)", path, got, rerr)
		}
		if err := os.Chmod(path, 0o000); err != nil {
			t.Fatal(err)
		}
	}
}

func wantReadErr(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "read") {
		t.Fatalf("want an error containing %q, got %v", "read", err)
	}
}

// snapshot is every file's bytes (or absence) for a before/after comparison.
func (e *challengeEnv) snapshot(paths ...string) map[string]string {
	e.t.Helper()
	m := map[string]string{}
	for _, p := range paths {
		if _, err := os.Lstat(p); err != nil {
			m[p] = "<absent>"
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			m[p] = string(b)
		} else {
			m[p] = "<unreadable>"
		}
	}
	return m
}

func (e *challengeEnv) assertSame(before map[string]string) {
	e.t.Helper()
	paths := make([]string, 0, len(before))
	for p := range before {
		paths = append(paths, p)
	}
	for p, v := range e.snapshot(paths...) {
		if v != before[p] {
			e.t.Fatalf("%s changed:\n got %q\nwant %q", p, v, before[p])
		}
	}
}

func seededBotEnv(t *testing.T) *challengeEnv {
	e := newChallengeEnv(t, "1.8.3")
	e.out["cscli appsec-configs list -o json"] = botLeavesJSON
	e.write(botExemptConfigPath, "name: crowdsecurity/jabali-bot-exempt\n# previous\n")
	e.write(appsecAcquisPath, "appsec_configs:\n  - crowdsecurity/jabali-appsec\n  - crowdsecurity/jabali-bot-exempt\n")
	return e
}

func TestBotDetectionApplyOn_UnreadableAppsecConfigStopsSave(t *testing.T) {
	e := seededBotEnv(t)
	check := unreadable(t, appsecRulePath)
	before := e.snapshot(botExemptConfigPath, appsecAcquisPath)
	_, err := botDetectionApplyOn(context.Background(), "balanced", "all", "off", nil)
	wantReadErr(t, err)
	check()
	e.assertSame(before)
	if e.ran("systemctl restart crowdsec") {
		t.Fatal("crowdsec restarted")
	}
}

func TestBotDetectionApplyOn_UnreadableExemptStopsSave(t *testing.T) {
	e := seededBotEnv(t)
	check := unreadable(t, botExemptConfigPath)
	before := e.snapshot(appsecRulePath, appsecAcquisPath)
	_, err := botDetectionApplyOn(context.Background(), "balanced", "all", "off", nil)
	wantReadErr(t, err)
	check()
	e.assertSame(before)
}

func TestBotDetectionApplyOff_UnreadableExemptStopsSave(t *testing.T) {
	e := seededBotEnv(t)
	check := unreadable(t, botExemptConfigPath)
	before := e.snapshot(appsecRulePath, appsecAcquisPath)
	_, err := botDetectionApplyOff(context.Background(), "off", nil)
	wantReadErr(t, err)
	check()
	e.assertSame(before)
}

func TestBotDetectionRefreshExempt_UnreadableExemptStopsSave(t *testing.T) {
	e := seededBotEnv(t)
	check := unreadable(t, botExemptConfigPath)
	before := e.snapshot(appsecRulePath, appsecAcquisPath, challengePagePath)
	_, err := e.refresh(strPtr(testChallengePage))
	wantReadErr(t, err)
	check()
	e.assertSame(before)
}

func TestOperatorApply_UnreadableBeforePluginStopsSave(t *testing.T) {
	path, calls := operatorApplyEnv(t, false, false)
	seedOperatorFile(t, path, "# old before-plugin\n")
	seedOperatorFile(t, appsecRulePath, renderJabaliAppsec("off", nil, "off", "all"))
	check := unreadable(t, path)
	ruleBefore, _ := os.ReadFile(appsecRulePath)
	_, err := callOperatorApply(t, appseccfg.NewOperatorApplyParams([]appseccfg.Exclusion{flarumRow()}, nil))
	wantReadErr(t, err)
	check()
	if got, _ := os.ReadFile(appsecRulePath); string(got) != string(ruleBefore) {
		t.Fatal("AppSec config changed")
	}
	if len(*calls) != 0 {
		t.Fatalf("commands ran: %v", *calls)
	}
}

func TestOperatorApply_UnreadableAppsecConfigStopsSave(t *testing.T) {
	path, calls := operatorApplyEnv(t, false, false)
	seedOperatorFile(t, path, "# old before-plugin\n")
	seedOperatorFile(t, appsecRulePath, renderJabaliAppsec("off", nil, "off", "all"))
	check := unreadable(t, appsecRulePath)
	_, err := callOperatorApply(t, appseccfg.NewOperatorApplyParams([]appseccfg.Exclusion{flarumRow()}, nil))
	wantReadErr(t, err)
	check()
	if got, _ := os.ReadFile(path); string(got) != "# old before-plugin\n" {
		t.Fatalf("before-plugin changed: %q", got)
	}
	if len(*calls) != 0 {
		t.Fatalf("commands ran: %v", *calls)
	}
}

func TestSnapshotFile(t *testing.T) {
	dir := t.TempDir()
	ok := filepath.Join(dir, "ok")
	bad := filepath.Join(dir, "bad")
	for _, p := range []string{ok, bad} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(bad, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(bad, 0o644) })
	}
	b, had, err := snapshotFile(filepath.Join(dir, "missing"))
	if b != nil || had || err != nil {
		t.Fatalf("missing: %q %v %v", b, had, err)
	}
	b, had, err = snapshotFile(ok)
	if string(b) != "x" || !had || err != nil {
		t.Fatalf("readable: %q %v %v", b, had, err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read a 000 file")
	}
	b, had, err = snapshotFile(bad)
	if b != nil || had || err == nil {
		t.Fatalf("unreadable: %q %v %v", b, had, err)
	}
}
