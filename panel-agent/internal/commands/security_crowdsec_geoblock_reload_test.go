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
