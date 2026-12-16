package main

import (
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestPickReusableJob(t *testing.T) {
	id := func(v string) *string { return &v }
	job := func(id string, target *string) models.MigrationJob {
		return models.MigrationJob{ID: id, TargetUserID: target}
	}
	tests := []struct {
		name     string
		jobs     []models.MigrationJob
		targetID string
		exists   map[string]bool
		wantID   string
	}{
		{
			name:     "exact target beats unbound job",
			jobs:     []models.MigrationJob{job("unbound", nil), job("exact", id("target"))},
			targetID: "target",
			exists:   map[string]bool{"target": true},
			wantID:   "exact",
		},
		{name: "unbound target", jobs: []models.MigrationJob{job("free", id(""))}, wantID: "free"},
		{
			name:   "deleted target",
			jobs:   []models.MigrationJob{job("deleted", id("gone"))},
			exists: map[string]bool{"gone": false},
			wantID: "deleted",
		},
		{
			name:   "different existing target is not reused",
			jobs:   []models.MigrationJob{job("other", id("other-user"))},
			exists: map[string]bool{"other-user": true},
		},
		{name: "empty", jobs: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			picked, ok := pickReusableJob(tc.jobs, tc.targetID, func(id string) bool { return tc.exists[id] })
			if tc.wantID == "" {
				if ok || picked != nil {
					t.Fatalf("picked %v, want no reusable job", picked)
				}
				return
			}
			if !ok || picked == nil || picked.ID != tc.wantID {
				t.Fatalf("picked %v, want job %q", picked, tc.wantID)
			}
		})
	}
}
