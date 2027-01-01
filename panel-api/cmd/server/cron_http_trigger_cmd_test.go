package main

import (
	"context"
	"encoding/base64"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestHTTPTriggerUsesFixedCurlPath(t *testing.T) {
	if curlPath != "/usr/bin/curl" {
		t.Errorf("curlPath = %q, want /usr/bin/curl", curlPath)
	}

	prevLookup := curlLookupIP
	t.Cleanup(func() { curlLookupIP = prevLookup })
	curlLookupIP = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.IPv4(93, 184, 216, 34)}}, nil
	}

	prevCurl := curlCmd
	t.Cleanup(func() { curlCmd = prevCurl })

	var gotCmd string
	curlCmd = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		gotCmd = name
		return exec.Command("true")
	}

	if err := runCronHTTPTrigger(context.Background(), "http://example.com"); err != nil {
		t.Fatalf("runCronHTTPTrigger: %v", err)
	}
	if gotCmd != curlPath {
		t.Errorf("curl binary = %q, want %q", gotCmd, curlPath)
	}
}

// runCronHTTPTrigger must reject non-routable targets, bad schemes, and
// non-web ports BEFORE issuing any request. These paths don't hit the
// network (scheme/port fail pre-resolve; "localhost" resolves via /etc/hosts
// to loopback, which the SSRF guard blocks).
func TestRunCronHTTPTrigger_Rejects(t *testing.T) {
	cases := []struct {
		desc      string
		url       string
		wantInErr string
	}{
		{"bad scheme", "ftp://example.com/x", "scheme must be"},
		{"non-web port", "http://localhost:8080/x", "ports 80/443"},
		{"loopback host (SSRF)", "http://localhost/x", "non-routable"},
		{"empty host", "http:///x", "no host"},
	}
	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			err := runCronHTTPTrigger(context.Background(), tc.url)
			if err == nil {
				t.Fatalf("expected error for %q, got nil", tc.url)
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantInErr)
			}
		})
	}
}

func TestHTTPTriggerURLEnv(t *testing.T) {
	const url = "https://example.com/tick?task=nightly"
	const key = "JABALI_HTTP_TRIGGER_URL_12"
	prevLookup, prevCmd := curlLookupIP, curlCmd
	t.Cleanup(func() { curlLookupIP, curlCmd = prevLookup, prevCmd })
	ip := net.IPv4(93, 184, 216, 34)
	curlLookupIP = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if host != "example.com" {
			t.Fatalf("lookup host = %q", host)
		}
		return []net.IPAddr{{IP: ip}}, nil
	}
	var calls int
	curlCmd = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls++
		if args[len(args)-1] != url || !strings.Contains(strings.Join(args, " "), "--resolve example.com:443:"+ip.String()) {
			t.Fatalf("curl args = %q", args)
		}
		for _, name := range []string{key, "JABALI_EXEC_SPEC_0", "JABALI_HTTP_TRIGGER_URL_1"} {
			if _, ok := os.LookupEnv(name); ok {
				t.Fatalf("%s still set", name)
			}
		}
		return exec.CommandContext(ctx, "true")
	}
	run := func(args ...string) error {
		cmd := newCronHTTPTriggerCmd()
		cmd.SetArgs(args)
		cmd.SilenceErrors = true
		return cmd.Execute()
	}
	t.Setenv(key, base64.StdEncoding.EncodeToString([]byte(url)))
	t.Setenv("JABALI_EXEC_SPEC_0", "unused")
	t.Setenv("JABALI_HTTP_TRIGGER_URL_1", "unused")
	if err := run("--url-env", "12"); err != nil {
		t.Fatal(err)
	}
	if err := run(url); err != nil {
		t.Fatal(err)
	}
	ip = net.IPv4(127, 0, 0, 1)
	t.Setenv(key, base64.StdEncoding.EncodeToString([]byte(url)))
	if err := run("--url-env", "12"); err == nil || !strings.Contains(err.Error(), "non-routable") {
		t.Fatalf("blocked address: %v", err)
	}
	if _, ok := os.LookupEnv(key); ok {
		t.Fatal("URL still set after refusal")
	}
	t.Setenv(key, base64.StdEncoding.EncodeToString([]byte(url)))
	if err := run("--url-env", "12", url); err == nil || !strings.Contains(err.Error(), "together") {
		t.Fatalf("both URL sources: %v", err)
	}
	for _, index := range []string{"100", "a", "-1", ""} {
		if err := run("--url-env=" + index); err == nil || !strings.Contains(err.Error(), "cron index") {
			t.Fatalf("index %q: %v", index, err)
		}
	}
	t.Setenv(key, "invalid!")
	if err := run("--url-env", "12"); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Fatalf("bad base64: %v", err)
	}
	if err := run("--url-env", "12"); err == nil || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("missing variable: %v", err)
	}
	if calls != 2 {
		t.Fatalf("curl called %d times, want 2", calls)
	}
}
