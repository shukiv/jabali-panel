package api

// Hotfix branch only: stable has no backups_me_create_password_test.go, which
// declares these on main. Drop this file in the merge-back to main.

import (
	"context"
	"encoding/json"
	"sync"
)

type meCreateCall struct {
	method string
	params map[string]any
}

type meCreateAgent struct {
	mu    sync.Mutex
	calls []meCreateCall
}

func (a *meCreateAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, _ := params.(map[string]any)
	a.calls = append(a.calls, meCreateCall{method, p})
	return json.RawMessage(`{}`), nil
}

func (a *meCreateAgent) find(method string) *meCreateCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.calls {
		if a.calls[i].method == method {
			return &a.calls[i]
		}
	}
	return nil
}

type meCreateJobs struct {
	stubBackupJobs
}
