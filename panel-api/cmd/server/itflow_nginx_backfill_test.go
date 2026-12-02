package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type fakeITFlowInstalls struct {
	ids      []string
	installs map[string]*models.ApplicationInstall
	asked    string
}

func (f *fakeITFlowInstalls) ListReadyIDsByAppType(_ context.Context, appType string) ([]string, error) {
	f.asked = appType
	return f.ids, nil
}

func (f *fakeITFlowInstalls) FindByID(_ context.Context, id string) (*models.ApplicationInstall, error) {
	if i, ok := f.installs[id]; ok {
		return i, nil
	}
	return nil, errors.New("not found")
}

type fakeITFlowDomains map[string]string

func (f fakeITFlowDomains) FindByID(_ context.Context, id string) (*models.Domain, error) {
	if name, ok := f[id]; ok {
		return &models.Domain{ID: id, Name: name}, nil
	}
	return nil, errors.New("not found")
}

type fakeITFlowAgent struct {
	calls []map[string]any
	reply func(params map[string]any) (json.RawMessage, error)
}

func (f *fakeITFlowAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	p := params.(map[string]any)
	p["_command"] = command
	f.calls = append(f.calls, p)
	return f.reply(p)
}

func TestHardenITFlowInstallsCallsTheAgentForEveryReadyInstall(t *testing.T) {
	installs := &fakeITFlowInstalls{
		ids: []string{"a", "b", "gone", "c"},
		installs: map[string]*models.ApplicationInstall{
			"a": {ID: "a", DomainID: "d1", Subdirectory: ""},
			"b": {ID: "b", DomainID: "d2", Subdirectory: "crm"},
			"c": {ID: "c", DomainID: "d3", Subdirectory: ""},
		},
	}
	domains := fakeITFlowDomains{"d1": "one.example.com", "d2": "two.example.com", "d3": "three.example.com"}
	ag := &fakeITFlowAgent{reply: func(p map[string]any) (json.RawMessage, error) {
		switch p["domain"] {
		case "one.example.com":
			return json.RawMessage(`{"changed":true}`), nil
		case "two.example.com":
			return json.RawMessage(`{"changed":false}`), nil
		}
		return nil, errors.New("agent down")
	}}

	n, err := hardenITFlowInstalls(context.Background(), ag, installs, domains)
	if installs.asked != "itflow" {
		t.Fatalf("listed app type %q", installs.asked)
	}
	if n != 1 {
		t.Fatalf("changed = %d, want 1", n)
	}
	if err == nil || !strings.Contains(err.Error(), "install gone") || !strings.Contains(err.Error(), "three.example.com: agent down") {
		t.Fatalf("err = %v, want the missing install and the agent failure named", err)
	}
	if len(ag.calls) != 3 {
		t.Fatalf("agent called %d times, want 3 (every install it could resolve): %v", len(ag.calls), ag.calls)
	}
	want := []map[string]any{
		{"_command": "itflow.nginx_harden", "domain": "one.example.com", "subdirectory": ""},
		{"_command": "itflow.nginx_harden", "domain": "two.example.com", "subdirectory": "crm"},
	}
	for i, w := range want {
		for k, v := range w {
			if ag.calls[i][k] != v {
				t.Fatalf("call %d: %s = %v, want %v", i, k, ag.calls[i][k], v)
			}
		}
	}
}
