package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type egressPolicyMock struct {
	repository.UserEgressPolicyRepository
	listErr error
}

func (m *egressPolicyMock) SeedMissing(_ context.Context, _ string, _ time.Time) (int64, error) {
	return 0, nil
}

func (m *egressPolicyMock) ListAllForReconcile(_ context.Context) ([]repository.PolicyForReconcile, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	return nil, nil
}

func TestReconcileUserEgress_ListAllErrorWarning(t *testing.T) {
	mock := &egressPolicyMock{
		listErr: errors.New("db down"),
	}

	r := &Reconciler{
		userEgressPolicies: mock,
	}
	r.log = discardLogger()

	warnings := r.ApplyContainment(context.Background())

	found := false
	for _, w := range warnings {
		if w == "egress_not_applied: db down" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected egress_not_applied warning, got %v", warnings)
	}
}

func TestBuildEgressUserPayload_Contained(t *testing.T) {
	p := repository.PolicyForReconcile{
		Username:          "alice",
		State:             models.UserEgressStateEnforced,
		AllowedExtra:      []models.EgressDestination{{CIDR: "8.8.8.8/32", Protocol: "tcp"}},
		EgressSSHOut:      true,
		EgressSSHOutCIDRs: `["0.0.0.0/0"]`,
		EgressICMP:        true,
		ContainedEgress:   true,
	}
	payload, err := buildEgressUserPayload(p)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if payload["state"] != "contained" {
		t.Fatalf("expected state contained, got %v", payload["state"])
	}
	extras, _ := payload["allowed_extra"].([]map[string]any)
	if len(extras) != 0 {
		t.Fatalf("contained user must have empty allowed_extra, got %v", extras)
	}
	if payload["allow_ping"] != false {
		t.Fatalf("contained user must not allow ping, got %v", payload["allow_ping"])
	}
}

func TestBuildEgressUserPayload_ContainedWithSavedStateAndSSH(t *testing.T) {
	p := repository.PolicyForReconcile{
		Username:          "alice",
		State:             models.UserEgressStateEnforced,
		AllowedExtra:      []models.EgressDestination{{CIDR: "8.8.8.8/32", Protocol: "tcp"}},
		EgressSSHOut:      true,
		EgressSSHOutCIDRs: `["140.82.112.0/20"]`,
		EgressICMP:        true,
		ContainedEgress:   true,
	}
	payload, err := buildEgressUserPayload(p)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if payload["state"] != "contained" {
		t.Fatalf("expected state contained, got %v", payload["state"])
	}
	extras, _ := payload["allowed_extra"].([]map[string]any)
	if len(extras) != 0 {
		t.Fatalf("contained payload must drop saved extras and SSH-out, got %d extras", len(extras))
	}
	if payload["allow_ping"] != false {
		t.Fatalf("contained must disable ping, got %v", payload["allow_ping"])
	}
}

func TestApplyUserEgress_ContainedBogusState(t *testing.T) {
	p := repository.PolicyForReconcile{
		Username:        "alice",
		State:           "bogus",
		ContainedEgress: true,
	}
	payload, err := buildEgressUserPayload(p)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if payload["state"] != "contained" {
		t.Fatalf("contained user should be sent as contained even with bogus state, got %v", payload["state"])
	}
}

func TestApplyUserEgress_NotContainedUnchanged(t *testing.T) {
	p := repository.PolicyForReconcile{
		Username:          "alice",
		State:             models.UserEgressStateEnforced,
		AllowedExtra:      []models.EgressDestination{{CIDR: "8.8.8.8/32", Protocol: "tcp"}},
		EgressSSHOut:      true,
		EgressSSHOutCIDRs: `["0.0.0.0/0"]`,
		EgressICMP:        true,
		ContainedEgress:   false,
	}
	payload, err := buildEgressUserPayload(p)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if payload["state"] != models.UserEgressStateEnforced {
		t.Fatalf("not contained state should be unchanged, got %v", payload["state"])
	}
	if payload["allow_ping"] != true {
		t.Fatalf("not contained allow_ping should be unchanged, got %v", payload["allow_ping"])
	}
}

func TestUsersFailOpen_Contained(t *testing.T) {
	resp := map[string]any{
		"users_fail_open": []any{"alice"},
	}
	raw, _ := json.Marshal(resp)

	containedByUser := map[string]bool{"alice": true}
	var warnings []string
	if len(raw) > 0 {
		var parsed struct {
			UsersFailOpen []string `json:"users_fail_open"`
		}
		if err := json.Unmarshal(raw, &parsed); err == nil {
			for _, name := range parsed.UsersFailOpen {
				if containedByUser[name] {
					warnings = append(warnings, "egress_fail_open("+name+")")
				}
			}
		}
	}
	if len(warnings) != 1 || warnings[0] != "egress_fail_open(alice)" {
		t.Fatalf("expected fail-open warning for contained alice, got %v", warnings)
	}
}

func TestUsersFailOpen_NotContained(t *testing.T) {
	resp := map[string]any{
		"users_fail_open": []any{"alice"},
	}
	raw, _ := json.Marshal(resp)

	containedByUser := map[string]bool{} // empty — nobody contained
	var warnings []string
	if len(raw) > 0 {
		var parsed struct {
			UsersFailOpen []string `json:"users_fail_open"`
		}
		if err := json.Unmarshal(raw, &parsed); err == nil {
			for _, name := range parsed.UsersFailOpen {
				if containedByUser[name] {
					warnings = append(warnings, "egress_fail_open("+name+")")
				}
			}
		}
	}
	if len(warnings) != 0 {
		t.Fatalf("uncontained user should not trigger fail-open warning, got %v", warnings)
	}
}
