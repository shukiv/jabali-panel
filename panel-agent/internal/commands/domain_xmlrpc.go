package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// domain.xmlrpc_block reports or sets the per-domain xmlrpc.php deny: the
// admin's choice (Shuki 11-28), off unless chosen. It is the same snippet a
// panel WordPress install writes, so the switch shows and controls that block
// too.
type domainXmlrpcParams struct {
	Domain string `json:"domain"`
	Action string `json:"action"` // "status" | "block" | "allow"
}

type domainXmlrpcResp struct {
	Blocked bool `json:"blocked"`
}

func xmlrpcBlocked(domain string) (bool, error) {
	_, err := os.Stat(filepath.Join(nginxJabaliDir, domain, "wordpress-xmlrpc.conf"))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func domainXmlrpcHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p domainXmlrpcParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	if !domainRegex.MatchString(p.Domain) {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "invalid domain"}
	}
	var err error
	switch p.Action {
	case "status":
	case "block":
		err = writeWordPressXmlrpcBlock(ctx, p.Domain)
	case "allow":
		err = removeWordPressXmlrpcBlock(ctx, p.Domain)
	default:
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "action must be status, block or allow"}
	}
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	blocked, err := xmlrpcBlocked(p.Domain)
	if err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: err.Error()}
	}
	return domainXmlrpcResp{Blocked: blocked}, nil
}

func init() {
	Default.Register("domain.xmlrpc_block", domainXmlrpcHandler)
}
