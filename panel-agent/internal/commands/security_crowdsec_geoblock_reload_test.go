package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// GH #2982: a geoblock save whose reload and restart both fail must leave the
// file as it was and queue one more reload, so a reload job still running from
// the failed call loads the old file.
func geoblockSetEnv(t *testing.T) (calls *[]string) {
	t.Helper()
	_, calls = operatorApplyEnv(t, true, true)
	prevMasked, prevWatch := crowdsecMasked, appsecWatchExpected
	crowdsecMasked = func(context.Context) bool { return false }
	appsecWatchExpected = func() bool { return false }
	t.Cleanup(func() { crowdsecMasked, appsecWatchExpected = prevMasked, prevWatch })
	return calls
}

func callGeoblockSet(t *testing.T) error {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"mode": "allow", "countries": []string{"IL"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = csAppSecGeoblockSetHandler(context.Background(), raw)
	return err
}

func TestGeoblockSet_FailedReloadRestoresFile(t *testing.T) {
	calls := geoblockSetEnv(t)
	const old = "# jabali-mode: off\nold bytes\n"
	if err := os.WriteFile(appsecRulePath, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	err := callGeoblockSet(t)
	if err == nil || !strings.Contains(err.Error(), "nothing applied") {
		t.Fatalf("want a 'nothing applied' error, got %v", err)
	}
	if got, rerr := os.ReadFile(appsecRulePath); rerr != nil || string(got) != old {
		t.Fatalf("file not restored: %q (%v)", got, rerr)
	}
	if !slices.Contains(*calls, "systemctl reload --no-block crowdsec") {
		t.Fatalf("no queued reload, calls: %v", *calls)
	}
}

func TestGeoblockSet_FailedReloadRemovesNewFile(t *testing.T) {
	calls := geoblockSetEnv(t)
	err := callGeoblockSet(t)
	if err == nil || !strings.Contains(err.Error(), "nothing applied") {
		t.Fatalf("want a 'nothing applied' error, got %v", err)
	}
	if _, serr := os.Stat(appsecRulePath); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("file should not exist after a failed first save (err=%v)", serr)
	}
	if !slices.Contains(*calls, "systemctl reload --no-block crowdsec") {
		t.Fatalf("no queued reload, calls: %v", *calls)
	}
}

// An existing config that cannot be read must stop the save before any write:
// treating it as missing would make a failed reload delete the live file.
func TestGeoblockSet_UnreadableConfigStopsSave(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a 000 file")
	}
	calls := geoblockSetEnv(t)
	const old = "# jabali-mode: off\nold bytes\n"
	if err := os.WriteFile(appsecRulePath, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(appsecRulePath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(appsecRulePath, 0o644) })
	err := callGeoblockSet(t)
	if err == nil || !strings.Contains(err.Error(), "read appsec config") {
		t.Fatalf("want a 'read appsec config' error, got %v", err)
	}
	if fi, serr := os.Stat(appsecRulePath); serr != nil || fi.Mode().Perm() != 0 {
		t.Fatalf("mode changed: %v (%v)", fi, serr)
	}
	if err := os.Chmod(appsecRulePath, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, rerr := os.ReadFile(appsecRulePath); rerr != nil || string(got) != old {
		t.Fatalf("file changed: %q (%v)", got, rerr)
	}
	if len(*calls) != 0 {
		t.Fatalf("systemctl called: %v", *calls)
	}
}
