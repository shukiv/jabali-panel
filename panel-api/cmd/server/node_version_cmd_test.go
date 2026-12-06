package main

import (
	"errors"
	"fmt"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func TestCheckInstallableMajor(t *testing.T) {
	for major, ok := range map[string]bool{"24": true, "26": true, "22": false, "20": false, "": false, "24.1.0": false, "../24": false} {
		if err := checkInstallableMajor(major); (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok=%v", major, err, ok)
		}
	}
}

// --node-version takes the system's 22 or an allowlisted major; whether that
// major is installed is the agent's to say (cliCheckNodeVersion).
func TestCLINodeCreate_Majors(t *testing.T) {
	for v, ok := range map[string]bool{"22": true, "24": true, "26": true, "20": false, "25": false} {
		appType, entry := "", "server.js"
		if err := cliNodeCreate(&appType, &entry, v, "", false); (err == nil) != ok {
			t.Errorf("%q: err = %v, want ok=%v", v, err, ok)
		}
	}
}

// Only the agent's busy refusal is skipped without an alert; every other
// failure, a different precondition included, raises one.
func TestNodeRuntimeBusy(t *testing.T) {
	busy := &agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: agentwire.MsgNodeRuntimeBusy}
	if !nodeRuntimeBusy(busy) || !nodeRuntimeBusy(fmt.Errorf("call: %w", busy)) {
		t.Fatal("busy refusal not recognised")
	}
	for _, err := range []error{
		nil,
		errors.New(agentwire.MsgNodeRuntimeBusy),
		&agentwire.AgentError{Code: agentwire.CodeFailedPrecondition, Message: "Node.js 24 is used by 1 app(s)"},
		&agentwire.AgentError{Code: agentwire.CodeInternal, Message: agentwire.MsgNodeRuntimeBusy},
	} {
		if nodeRuntimeBusy(err) {
			t.Errorf("%v counted as busy", err)
		}
	}
}
