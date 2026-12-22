package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// mail.contained.sync keeps Stalwart's in-memory lookup "jabali-contained"
// with the full list of contained domains. The installer's MtaStageMail
// isSenderAllowed expression reads it with key_exists(), refusing mail from a
// contained domain's sender at the MAIL FROM stage. The panel sends the full
// list every call; an empty list removes every key.
//
// Why a memory lookup and not SQL: with a SQL lookup, an unreachable database
// made the expression fail, Stalwart fell back to its built-in expression, and
// contained senders would not be blocked (drill with the mail-elsewhere lookup
// on 0.16, 2026-11-02). key_exists() reads memory and cannot fail that way.
//
// This verb only manages the lookup keys. The installer
// (converge_stalwart_contained_sender) sets the global MtaStageMail expression,
// which takes effect at the Stalwart restart that _install_stalwart_apply_plan
// does at its end.

const (
	containedNamespace  = "jabali-contained"
	containedMaxDomains = 5000
)

var containedDomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?)+$`)

var (
	containedMu            sync.Mutex
	containedReloadPending bool
)

type mailContainedSyncParams struct {
	Domains []string `json:"domains"`
}

type mailContainedSyncResponse struct {
	KeysAdded   int `json:"keys_added"`
	KeysRemoved int `json:"keys_removed"`
	Total       int `json:"total"`
}

type containedKeyRow struct {
	ID        string `json:"id"`
	Namespace string `json:"namespace"`
	Key       string `json:"key"`
}

func mailContainedSyncHandler(ctx context.Context, params json.RawMessage) (any, error) {
	if len(params) == 0 {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "params required"}
	}
	var p mailContainedSyncParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("parse params: %v", err)}
	}
	if len(p.Domains) > containedMaxDomains {
		return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "too many domains"}
	}
	want := make(map[string]bool, len(p.Domains))
	seen := map[string]bool{}
	for _, d := range p.Domains {
		name := strings.ToLower(d)
		if !containedDomainRe.MatchString(name) {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("invalid domain %q", d)}
		}
		if seen[name] {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: fmt.Sprintf("duplicate domain %q", d)}
		}
		seen[name] = true
		want[name] = true
	}

	containedMu.Lock()
	defer containedMu.Unlock()

	resp, err := mailContainedSync(ctx, want)
	if err != nil && isStalwartUnavailable(err) {
		return nil, err
	}
	return resp, err
}

func mailContainedSync(ctx context.Context, want map[string]bool) (mailContainedSyncResponse, error) {
	var resp mailContainedSyncResponse

	keys, err := containedKeys(ctx)
	if err != nil {
		return resp, err
	}

	create := map[string]any{}
	var destroy []string
	have := map[string]bool{}
	for _, k := range keys {
		name := strings.ToLower(k.Key)
		if !want[name] || have[name] {
			destroy = append(destroy, k.ID)
			continue
		}
		have[name] = true
	}
	names := make([]string, 0, len(want))
	for name := range want {
		if !have[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for i, name := range names {
		create[fmt.Sprintf("k%d", i)] = map[string]any{
			"namespace":     containedNamespace,
			"key":           name,
			"isGlobPattern": false,
		}
	}
	if len(create) > 0 || len(destroy) > 0 {
		args := map[string]any{}
		if len(create) > 0 {
			args["create"] = create
		}
		if len(destroy) > 0 {
			args["destroy"] = destroy
		}
		var sr jmapSetResult
		if err := jmapCall(ctx, "x:MemoryLookupKey/set", args, &sr); err != nil {
			return resp, err
		}
		containedReloadPending = true
		if err := containedSetErrors("lookup key", sr.NotCreated, sr.NotDestroyed); err != nil {
			return resp, err
		}
		resp.KeysAdded = len(create)
		resp.KeysRemoved = len(destroy)
	}
	if containedReloadPending {
		args := map[string]any{"create": map[string]any{"reload": map[string]any{"@type": "ReloadLookupStores"}}}
		var sr jmapSetResult
		if err := jmapCall(ctx, "x:Action/set", args, &sr); err != nil {
			return resp, fmt.Errorf("reload lookup stores: %w", err)
		}
		if len(sr.NotCreated) > 0 {
			return resp, &agentwire.AgentError{Code: agentwire.CodeInternal, Message: "stalwart refused to reload lookup stores"}
		}
		containedReloadPending = false
	}

	resp.Total = len(want)
	return resp, nil
}

func containedKeys(ctx context.Context) ([]containedKeyRow, error) {
	var qr jmapQueryResult
	if err := jmapCall(ctx, "x:MemoryLookupKey/query", map[string]any{
		"filter": map[string]any{"namespace": containedNamespace},
		"limit":  containedMaxDomains,
	}, &qr); err != nil {
		return nil, err
	}
	if len(qr.IDs) == 0 {
		return nil, nil
	}
	var gr jmapGetResult
	if err := jmapCall(ctx, "x:MemoryLookupKey/get", map[string]any{"ids": qr.IDs, "properties": []string{"namespace", "key"}}, &gr); err != nil {
		return nil, err
	}
	rows := make([]containedKeyRow, 0, len(gr.List))
	for _, raw := range gr.List {
		var row containedKeyRow
		if json.Unmarshal(raw, &row) != nil || row.ID == "" {
			continue
		}
		if row.Namespace != containedNamespace {
			continue
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func containedSetErrors(what string, sets ...map[string]json.RawMessage) error {
	for _, set := range sets {
		for id, reason := range set {
			return &agentwire.AgentError{
				Code:    agentwire.CodeInternal,
				Message: fmt.Sprintf("stalwart refused %s change for %s: %s", what, id, string(reason)),
			}
		}
	}
	return nil
}

func init() {
	Default.Register("mail.contained.sync", mailContainedSyncHandler)
}
