package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Docker-published ports bypass UFW; the port filter must re-run after every
// `compose up` so a port the admin made public for an app opens right away,
// and must not run for other compose commands.
func TestRunDockerCompose_UpRefreshesPortFirewall(t *testing.T) {
	fw := filepath.Join(t.TempDir(), "jabali-docker-port-firewall")
	if err := os.WriteFile(fw, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevFw, prevExec := dockerPortFirewall, execCommandContext
	dockerPortFirewall = fw
	var calls []string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		if name == "docker" && len(args) > 1 && args[1] == "up" {
			return exec.CommandContext(ctx, "false") // a failed up still refreshes
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { dockerPortFirewall, execCommandContext = prevFw, prevExec })

	_, _ = runDockerCompose(context.Background(), t.TempDir(), "up", "-d")
	if len(calls) != 2 || calls[1] != fw {
		t.Fatalf("up must run compose then the port filter, got %q", calls)
	}

	calls = nil
	_, _ = runDockerCompose(context.Background(), t.TempDir(), "down", "-v")
	if len(calls) != 2 || calls[1] != fw {
		t.Fatalf("down must run compose then the port filter, got %q", calls)
	}

	calls = nil
	_, _ = runDockerCompose(context.Background(), t.TempDir(), "ps", "--format", "json")
	if len(calls) != 1 {
		t.Fatalf("ps must not run the port filter, got %q", calls)
	}

	calls = nil
	dockerPortFirewall = filepath.Join(t.TempDir(), "missing")
	_, _ = runDockerCompose(context.Background(), t.TempDir(), "up", "-d")
	if len(calls) != 1 {
		t.Fatalf("host without the filter must not try to run it, got %q", calls)
	}
}
