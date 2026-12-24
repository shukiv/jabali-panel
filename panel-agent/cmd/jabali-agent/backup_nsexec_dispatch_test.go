package main

import (
	"os"
	"strings"
	"testing"
)

// The backup helper must be dispatched before main parses flags or starts
// anything: it runs in a child of the agent and execs restic.
func TestBackupNSExecDispatchedFirst(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	start := strings.Index(body, "\nfunc main() {")
	if start < 0 {
		t.Fatal("func main not found")
	}
	body = body[start:]
	dispatch := "if len(os.Args) > 1 && os.Args[1] == \"backup-nsexec\" {\n\t\tos.Exit(commands.RunBackupNSExec(os.Args[2:]))\n\t}"
	at := strings.Index(body, dispatch)
	flagAt := strings.Index(body, "flag.")
	if at < 0 || flagAt < 0 || at > flagAt {
		t.Fatal("main must dispatch backup-nsexec to commands.RunBackupNSExec before any flag handling")
	}
}
