package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// A unit that crashed stays "failed" after it is stopped and disabled, and a
// failed unit keeps raising service-down alerts. Turning its feature off must
// clear that state: system.module.disable runs `systemctl reset-failed` on
// each unit after `disable --now` (and after the mask).
func TestSystemModuleDisable_ResetsFailedState(t *testing.T) {
	cases := map[string][]string{
		"mail": {
			"systemctl disable --now jabali-stalwart",
			"systemctl reset-failed jabali-stalwart",
			"systemctl disable --now jabali-webmail",
			"systemctl reset-failed jabali-webmail",
			"systemctl disable --now jabali-mailhook",
			"systemctl reset-failed jabali-mailhook",
		},
		"dns": {
			"systemctl disable --now pdns",
			"systemctl reset-failed pdns",
		},
		"security": {
			"systemctl disable --now crowdsec",
			"systemctl mask crowdsec",
			"systemctl reset-failed crowdsec",
			"systemctl disable --now crowdsec-firewall-bouncer",
			"systemctl reset-failed crowdsec-firewall-bouncer",
		},
	}
	for key, want := range cases {
		t.Run(key, func(t *testing.T) {
			var calls []string
			prev := execCommandContext
			t.Cleanup(func() { execCommandContext = prev })
			execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
				if name == "systemctl" && len(args) > 0 {
					switch args[0] {
					case "show":
						return exec.CommandContext(ctx, "echo", "loaded")
					case "is-active":
					default:
						calls = append(calls, "systemctl "+strings.Join(args, " "))
					}
				}
				// reset-failed exits non-zero on a unit that never failed;
				// that must not fail the disable.
				if len(args) > 0 && args[0] == "reset-failed" {
					return exec.CommandContext(ctx, "false")
				}
				return exec.CommandContext(ctx, "true")
			}
			raw, _ := json.Marshal(moduleStatusRequest{Key: key})
			if _, err := systemModuleDisableHandler(context.Background(), raw); err != nil {
				t.Fatalf("disable %s: %v", key, err)
			}
			if !slices.Equal(calls, want) {
				t.Errorf("calls = %q, want %q", calls, want)
			}
		})
	}
}

// service.disable (the Services page, and the webmail daemon when webmail is
// turned off) clears a failed state after the disable, before it reports the
// unit's state back, so the reply is not a stale "failed". A reset-failed
// that errors does not fail the disable.
func TestServiceDisable_ResetsFailedState(t *testing.T) {
	for _, resetErr := range []error{nil, errors.New("exit status 1")} {
		var calls [][]string
		failed := true
		orig := systemctlRunner
		t.Cleanup(func() { systemctlRunner = orig })
		systemctlRunner = func(_ context.Context, args ...string) (string, error) {
			calls = append(calls, args)
			switch args[0] {
			case "show":
				return "loaded", nil
			case "is-enabled":
				return "disabled", nil
			case "is-active":
				if strings.HasSuffix(args[len(args)-1], ".socket") {
					return "inactive", errors.New("exit status 3")
				}
				if failed {
					return "failed", errors.New("exit status 3")
				}
				return "inactive", errors.New("exit status 3")
			case "reset-failed":
				if resetErr != nil {
					return "", resetErr
				}
				failed = false
			}
			return "", nil
		}

		out, err := serviceDisableHandler(context.Background(), json.RawMessage(`{"name":"jabali-webmail"}`))
		if err != nil {
			t.Fatalf("service.disable (reset-failed err %v): %v", resetErr, err)
		}
		disable, reset := -1, -1
		for i, c := range calls {
			switch c[0] {
			case "disable":
				disable = i
			case "reset-failed":
				reset = i
				if !slices.Equal(c, []string{"reset-failed", "jabali-webmail.service"}) {
					t.Errorf("reset-failed call = %q", c)
				}
			}
		}
		if disable < 0 || reset < disable {
			t.Fatalf("want reset-failed after disable, calls %q", calls)
		}
		if resetErr == nil {
			if got := out.(serviceActionResponse).Active; got != "inactive" {
				t.Errorf("reply active = %q, want inactive (state read after reset-failed)", got)
			}
		}
	}
}
