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
// (the install) exits installRC; `systemctl show -p LoadState` reports the
// units in loaded as "loaded" and every other unit as "not-found".
func stubModuleUnits(t *testing.T, loaded []string, installRC int) *[]string {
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
		case name == "systemctl" && len(args) > 0 && args[0] == "show":
			if slices.Contains(loaded, args[len(args)-1]) {
				return exec.CommandContext(ctx, "echo", "loaded")
			}
			return exec.CommandContext(ctx, "echo", "not-found")
		}
		return exec.CommandContext(ctx, "true")
	}
	return &calls
}

func enableCalls(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "systemctl enable ") {
			out = append(out, c)
		}
	}
	return out
}

// GH #2640: Security off ran `systemctl disable --now crowdsec
// crowdsec-firewall-bouncer`; Security on ran the install, which restarted
// crowdsec but left it disabled, so it was off again after a reboot.
func TestSystemModuleInstall_EnablesTheUnitsDisableTurnedOff(t *testing.T) {
	calls := stubModuleUnits(t, []string{"crowdsec", "crowdsec-firewall-bouncer"}, 0)
	raw, _ := json.Marshal(moduleStatusRequest{Key: "security"})
	if _, err := systemModuleInstallHandler(context.Background(), raw); err != nil {
		t.Fatalf("install: %v", err)
	}
	want := []string{
		"systemctl enable --now crowdsec",
		"systemctl enable --now crowdsec-firewall-bouncer",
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

func TestSystemModuleInstall_SkipsUnitsThatAreNotLoaded(t *testing.T) {
	// The bouncer is missing (partial install).
	calls := stubModuleUnits(t, []string{"crowdsec"}, 0)
	raw, _ := json.Marshal(moduleStatusRequest{Key: "security"})
	if _, err := systemModuleInstallHandler(context.Background(), raw); err != nil {
		t.Fatalf("install: %v", err)
	}
	if got, want := enableCalls(*calls), []string{"systemctl enable --now crowdsec"}; !slices.Equal(got, want) {
		t.Errorf("enable calls = %q, want %q", got, want)
	}
}

func TestSystemModuleInstall_FailedInstallEnablesNothing(t *testing.T) {
	calls := stubModuleUnits(t, []string{"crowdsec", "crowdsec-firewall-bouncer"}, 1)
	raw, _ := json.Marshal(moduleStatusRequest{Key: "security"})
	if _, err := systemModuleInstallHandler(context.Background(), raw); err == nil {
		t.Fatal("install: want an error when install.sh fails")
	}
	if got := enableCalls(*calls); len(got) != 0 {
		t.Errorf("a failed install enabled %q", got)
	}
}
