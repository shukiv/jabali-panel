package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// disableCalls runs system.module.disable for key with every unit loaded and
// returns the systemctl calls that change unit state.
func disableCalls(t *testing.T, key string) []string {
	t.Helper()
	var calls []string
	prev := execCommandContext
	t.Cleanup(func() { execCommandContext = prev })
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name == "systemctl" && len(args) > 0 {
			switch args[0] {
			case "show":
				return exec.CommandContext(ctx, "echo", "loaded")
			case "disable", "mask", "unmask", "enable", "start", "restart":
				calls = append(calls, "systemctl "+strings.Join(args, " "))
			}
		}
		return exec.CommandContext(ctx, "true")
	}
	raw, _ := json.Marshal(moduleStatusRequest{Key: key})
	if _, err := systemModuleDisableHandler(context.Background(), raw); err != nil {
		t.Fatalf("disable %s: %v", key, err)
	}
	return calls
}

// GH #2640: an update and every WAF config reload restarted a crowdsec that
// Security off had only disabled. A mask keeps it off.
func TestSystemModuleDisable_SecurityMasksItsUnits(t *testing.T) {
	// The bouncer's unit file is in /etc/systemd/system, which can't be masked.
	want := []string{
		"systemctl disable --now crowdsec",
		"systemctl mask crowdsec",
		"systemctl disable --now crowdsec-firewall-bouncer",
	}
	if got := disableCalls(t, "security"); !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

// Only Security masks: install_module_mail and the others don't unmask.
func TestSystemModuleDisable_OtherModulesDoNotMask(t *testing.T) {
	for _, key := range []string{"mail", "dns", "ftp"} {
		for _, c := range disableCalls(t, key) {
			if strings.HasPrefix(c, "systemctl mask") {
				t.Errorf("disable %s ran %q", key, c)
			}
		}
	}
}

func TestCrowdsecReload_MaskedReloadsNothing(t *testing.T) {
	prevMasked, prevExec := crowdsecMasked, execCommandContext
	t.Cleanup(func() { crowdsecMasked, execCommandContext = prevMasked, prevExec })
	crowdsecMasked = func(context.Context) bool { return true }
	var calls []string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return exec.CommandContext(ctx, "true")
	}
	if err := reloadCrowdsec(context.Background()); err != nil {
		t.Fatalf("reloadCrowdsec on a masked crowdsec: %v", err)
	}
	if len(calls) != 0 {
		t.Errorf("a masked crowdsec ran %q", calls)
	}
}
