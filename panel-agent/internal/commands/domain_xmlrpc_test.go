package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

func callXmlrpc(t *testing.T, domain, action string) (domainXmlrpcResp, error) {
	t.Helper()
	raw, _ := json.Marshal(domainXmlrpcParams{Domain: domain, Action: action})
	out, err := domainXmlrpcHandler(context.Background(), raw)
	if err != nil {
		return domainXmlrpcResp{}, err
	}
	return out.(domainXmlrpcResp), nil
}

func TestDomainXmlrpcBlock_StatusBlockAllow(t *testing.T) {
	cmds := withSnippetSeams(t)
	const dom = "shop.example.com"
	snippet := filepath.Join(nginxJabaliDir, dom, "wordpress-xmlrpc.conf")

	for _, step := range []struct {
		action string
		want   bool
	}{
		{"status", false},
		{"block", true},
		{"status", true},
		{"block", true}, // idempotent
		{"allow", false},
		{"allow", false}, // idempotent
	} {
		got, err := callXmlrpc(t, dom, step.action)
		if err != nil {
			t.Fatalf("%s: %v", step.action, err)
		}
		if got.Blocked != step.want {
			t.Fatalf("%s: blocked = %v, want %v", step.action, got.Blocked, step.want)
		}
		_, statErr := os.Stat(snippet)
		if (statErr == nil) != step.want {
			t.Fatalf("%s: snippet present = %v, want %v", step.action, statErr == nil, step.want)
		}
	}
	// block and allow each test and reload nginx; status touches nothing.
	if n := len(cmds()); n != 8 {
		t.Errorf("ran %d commands, want 8 (nginx -t + reload for each of 4 changes): %q", n, cmds())
	}
}

func TestDomainXmlrpcBlock_RejectsBadInput(t *testing.T) {
	withSnippetSeams(t)
	for _, tc := range []struct{ domain, action string }{
		{"../../etc", "block"},
		{"shop.example.com/../x", "block"},
		{"", "status"},
		{"shop.example.com", "delete"},
	} {
		_, err := callXmlrpc(t, tc.domain, tc.action)
		var ae *agentwire.AgentError
		if !errors.As(err, &ae) || ae.Code != agentwire.CodeInvalidArgument {
			t.Errorf("%q %q: err = %v, want invalid argument", tc.domain, tc.action, err)
		}
	}
	if entries, _ := os.ReadDir(nginxJabaliDir); len(entries) != 0 {
		t.Errorf("bad input wrote %d entries under the snippet dir", len(entries))
	}
}
