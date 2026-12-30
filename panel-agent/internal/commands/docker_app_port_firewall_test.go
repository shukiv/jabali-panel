package commands

import (
	"context"
	"errors"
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
	nets := fakeDockerNetworks(t)
	nets.fail = "nft -f"
	prevFw, prevExec := dockerPortFirewall, execCommandContext
	dockerPortFirewall = fw
	var calls []string
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		compose := name == "docker" && len(args) > 0 && args[0] == "compose"
		if name != fw && !compose {
			return prevExec(ctx, name, args...)
		}
		calls = append(calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
		if compose && len(args) > 1 && args[1] == "up" {
			return exec.CommandContext(ctx, "false") // a failed up still refreshes
		}
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { dockerPortFirewall, execCommandContext = prevFw, prevExec })

	_, _ = runDockerCompose(context.Background(), t.TempDir(), "up", "-d")
	if len(calls) != 2 || calls[1] != fw || nets.loads != 1 {
		t.Fatalf("up must refresh both filters, got %q and %d egress loads", calls, nets.loads)
	}

	calls = nil
	if _, err := runDockerCompose(context.Background(), t.TempDir(), "down", "-v"); err != nil {
		t.Fatalf("refresh failure must not fail compose down: %v", err)
	}
	if len(calls) != 2 || calls[1] != fw || nets.loads != 2 {
		t.Fatalf("down must refresh both filters, got %q and %d egress loads", calls, nets.loads)
	}

	calls = nil
	_, _ = runDockerCompose(context.Background(), t.TempDir(), "ps", "--format", "json")
	if len(calls) != 1 || nets.loads != 2 {
		t.Fatalf("ps must not refresh either filter, got %q and %d egress loads", calls, nets.loads)
	}

	calls = nil
	dockerPortFirewall = filepath.Join(t.TempDir(), "missing")
	_, _ = runDockerCompose(context.Background(), t.TempDir(), "up", "-d")
	if len(calls) != 1 || nets.loads != 3 {
		t.Fatalf("without a port filter only egress should refresh, got %q and %d egress loads", calls, nets.loads)
	}
}

func TestRunDockerCompose_CanceledUpRefreshesEgress(t *testing.T) {
	nets := fakeDockerNetworks(t)
	prevFw, prevExec := dockerPortFirewall, execCommandContext
	dockerPortFirewall = filepath.Join(t.TempDir(), "missing")
	t.Cleanup(func() { dockerPortFirewall, execCommandContext = prevFw, prevExec })
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		switch name + " " + strings.Join(args, " ") {
		case "docker compose up -d":
			return exec.CommandContext(ctx, "true")
		case "nft -f -":
			if err := ctx.Err(); err != nil {
				t.Fatalf("egress load context already canceled: %v", err)
			}
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("egress load context has no deadline")
			}
		}
		return prevExec(ctx, name, args...)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := runDockerCompose(ctx, t.TempDir(), "up", "-d"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected compose cancellation, got %v", err)
	}
	if nets.loads != 1 {
		t.Fatalf("expected one egress load after canceled compose up, got %d", nets.loads)
	}
}
