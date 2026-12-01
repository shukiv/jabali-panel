package commands

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// stubModuleUnits records every command the module handlers run. systemd-run
// (the install) exits installRC; `systemctl is-active --quiet` succeeds for the
// units in active only.
func stubModuleUnits(t *testing.T, active []string, installRC int) *[]string {
	t.Helper()
	fakeInstall(t, "", 0)
	fakeServerInstaller(t, "")
	var calls []string
	prev := execCommandContext
	t.Cleanup(func() { execCommandContext = prev })
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch {
		case name == "systemd-run" && installRC != 0:
			return exec.CommandContext(ctx, "false")
		case name == "systemctl" && len(args) == 3 && args[0] == "is-active" && args[1] == "--quiet":
			if slices.Contains(active, args[2]) {
				return exec.CommandContext(ctx, "true")
			}
			return exec.CommandContext(ctx, "false")
		}
		return exec.CommandContext(ctx, "true")
	}
	return &calls
}

func enableCalls(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "systemctl enable") || strings.HasPrefix(c, "systemctl start") {
			out = append(out, c)
		}
	}
	return out
}

func installModule(t *testing.T, key string) error {
	t.Helper()
	raw, _ := json.Marshal(moduleStatusRequest{Key: key})
	_, err := systemModuleInstallHandler(context.Background(), raw)
	return err
}

// GH #2640: Security off ran `systemctl disable --now crowdsec
// crowdsec-firewall-bouncer`; Security on ran the install, which restarted
// both but left them disabled, so they were off again after a reboot.
func TestSystemModuleInstall_EnablesTheUnitsItLeftRunning(t *testing.T) {
	calls := stubModuleUnits(t, []string{"crowdsec", "crowdsec-firewall-bouncer"}, 0)
	if err := installModule(t, "security"); err != nil {
		t.Fatalf("install: %v", err)
	}
	want := []string{
		"systemctl enable crowdsec",
		"systemctl enable crowdsec-firewall-bouncer",
	}
	if got := enableCalls(*calls); !slices.Equal(got, want) {
		t.Errorf("enable calls = %q, want %q", got, want)
	}
	// After the install, never before it.
	run := slices.IndexFunc(*calls, func(c string) bool { return strings.HasPrefix(c, "systemd-run ") })
	en := slices.Index(*calls, want[0])
	if run < 0 || en < run {
		t.Errorf("enable ran at %d, install at %d: want enable after install", en, run)
	}
}

// A unit the install left stopped stays stopped and disabled: with webmail
// off server-wide the reconciler stops and disables jabali-webmail, and a mail
// install must not bring it back.
func TestSystemModuleInstall_LeavesStoppedUnitsAlone(t *testing.T) {
	calls := stubModuleUnits(t, []string{"jabali-stalwart", "jabali-mailhook"}, 0)
	if err := installModule(t, "mail"); err != nil {
		t.Fatalf("install: %v", err)
	}
	want := []string{"systemctl enable jabali-stalwart", "systemctl enable jabali-mailhook"}
	if got := enableCalls(*calls); !slices.Equal(got, want) {
		t.Errorf("enable/start calls = %q, want %q", got, want)
	}
}

func TestSystemModuleInstall_FailedInstallEnablesNothing(t *testing.T) {
	calls := stubModuleUnits(t, []string{"crowdsec", "crowdsec-firewall-bouncer"}, 1)
	if err := installModule(t, "security"); err == nil {
		t.Fatal("install: want an error when install.sh fails")
	}
	if got := enableCalls(*calls); len(got) != 0 {
		t.Errorf("a failed install enabled %q", got)
	}
}
