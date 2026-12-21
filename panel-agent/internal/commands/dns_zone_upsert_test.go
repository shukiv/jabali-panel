package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func TestDNSZoneUpsertValidation(t *testing.T) {
	tests := []struct {
		name        string
		params      string
		expectedErr bool
		expectedMsg string
	}{
		{
			name:        "missing zone",
			params:      `{"records": []}`,
			expectedErr: true,
			expectedMsg: "zone required",
		},
		{
			name:        "empty zone",
			params:      `{"zone": "", "records": []}`,
			expectedErr: true,
			expectedMsg: "zone required",
		},
		{
			name:        "malformed json",
			params:      `{invalid json}`,
			expectedErr: true,
			expectedMsg: "invalid character",
		},
		{
			name:        "record missing name",
			params:      `{"zone": "example.com", "records": [{"type": "A", "content": "192.0.2.1"}]}`,
			expectedErr: true,
			expectedMsg: "record 0: name required",
		},
		{
			name:        "record missing type",
			params:      `{"zone": "example.com", "records": [{"name": "example.com", "content": "192.0.2.1"}]}`,
			expectedErr: true,
			expectedMsg: "record 0: type required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := dnsZoneUpsertHandler(context.Background(), json.RawMessage(tt.params))
			if tt.expectedErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				errMsg := err.Error()
				if !contains(errMsg, tt.expectedMsg) {
					t.Fatalf("expected error containing %q, got %q", tt.expectedMsg, errMsg)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if resp == nil {
					t.Fatalf("expected response, got nil")
				}
			}
		})
	}
}

func TestDNSZoneUpsertRejectsInvalidZoneBeforePDNS(t *testing.T) {
	assertRejectedDNSZone(t, dnsZoneUpsertHandler)
}

func assertRejectedDNSZone(t *testing.T, handler func(context.Context, json.RawMessage) (any, error)) {
	t.Helper()
	prev := execCommandContext
	commands := 0
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		commands++
		return exec.CommandContext(ctx, "true")
	}
	t.Cleanup(func() { execCommandContext = prev })
	refused := []string{"", "-x.com", "a.com$", "a.com *", "*", "a..com", "a.com.", "a/b.com", "a.com\nb.com", "single", strings.Repeat("a", 254)}
	for _, zone := range refused {
		t.Run(fmt.Sprintf("%q", zone), func(t *testing.T) {
			params, err := json.Marshal(map[string]any{"zone": zone, "records": []any{}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = handler(context.Background(), params)
			agentErr, ok := err.(*agentwire.AgentError)
			if !ok || agentErr.Code != agentwire.CodeInvalidArgument {
				t.Fatalf("error = %v, want invalid argument", err)
			}
		})
	}
	if commands != 0 {
		t.Fatalf("recorded %d external commands for refused zones", commands)
	}
}

func TestDNSZoneUpsertClientUnavailable(t *testing.T) {
	// When pdns client is not available, handler should return friendly error
	params := json.RawMessage(`{"zone": "example.com", "records": [{"name": "example.com", "type": "A", "content": "192.0.2.1"}]}`)

	// pdns.Default() will be nil if ReadEnvAndConnect wasn't called
	resp, err := dnsZoneUpsertHandler(context.Background(), params)

	if err == nil {
		t.Fatalf("expected error when pdns client unavailable")
	}

	if _, ok := err.(*agentwire.AgentError); !ok {
		t.Fatalf("expected AgentError, got %T", err)
	}

	if resp != nil {
		t.Fatalf("expected nil response on error, got %v", resp)
	}

	errMsg := err.Error()
	if !contains(errMsg, "powerdns backend not available") {
		t.Fatalf("expected error about unavailable backend, got %q", errMsg)
	}
}

func TestDNSZoneUpsertCommandRegistered(t *testing.T) {
	commands := Default.Commands()
	found := false
	for _, cmd := range commands {
		if cmd == "dns.zone.upsert" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("dns.zone.upsert command not registered; available: %v", commands)
	}
}

func TestDNSZoneUpsertAcceptsMetadata(t *testing.T) {
	// Test that allow_axfr_from and also_notify params are accepted
	// without validation errors. We can't easily test the SQL round-trip
	// without MariaDB, but we can ensure the params parse and validate.
	params := json.RawMessage(`{
		"zone": "example.com",
		"records": [{"name": "example.com", "type": "A", "content": "192.0.2.1"}],
		"allow_axfr_from": ["203.0.113.5"],
		"also_notify": ["203.0.113.5"]
	}`)

	// pdns.Default() will be nil in test, so we expect CodeInternal (backend unavailable)
	// rather than a validation error — confirms the metadata params parsed.
	resp, err := dnsZoneUpsertHandler(context.Background(), params)

	if err == nil {
		t.Fatalf("expected error when pdns client unavailable")
	}

	// Check for the specific error about backend unavailability, not a JSON parse error
	errMsg := err.Error()
	if !contains(errMsg, "powerdns backend not available") {
		t.Fatalf("expected backend unavailable error, got %q", errMsg)
	}

	if resp != nil {
		t.Fatalf("expected nil response on error, got %v", resp)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (substr == "" || (len(s) > 0 && s[0:len(substr)] == substr) || (len(s) > 0 && len(substr) > 0 && findInString(s, substr)))
}

func findInString(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
