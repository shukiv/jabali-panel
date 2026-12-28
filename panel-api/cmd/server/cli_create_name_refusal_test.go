package main

import (
	"errors"
	"fmt"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func TestAgentNameRefusal(t *testing.T) {
	for _, code := range []string{agentwire.CodeAlreadyExists, agentwire.CodeInvalidArgument, agentwire.CodePermissionDenied} {
		err := fmt.Errorf("call: %w", &agentwire.AgentError{Code: code, Message: "x"})
		if agentNameRefusal(err) == nil {
			t.Errorf("%s must be a name refusal (fail closed)", code)
		}
	}
	for _, err := range []error{
		&agentwire.AgentError{Code: agentwire.CodeInternal, Message: "useradd failed"},
		errors.New("context deadline exceeded"),
	} {
		if agentNameRefusal(err) != nil {
			t.Errorf("%v is transient and must keep the saved+warning path", err)
		}
	}
}
