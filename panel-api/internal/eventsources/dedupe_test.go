package eventsources

import (
	"context"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestShouldFireMatchesWholeDedupeTag(t *testing.T) {
	tests := []struct {
		name string
		tag  string
		body string
		want bool
	}{
		{name: "user tag is not a prefix match", tag: "user:client1", body: "Alert (user:client10)", want: true},
		{name: "user tag exact match", tag: "user:client1", body: "Alert (user:client1)", want: false},
		{name: "mount tag is not a path prefix match", tag: "mount:/", body: "Alert (mount:/var/www)", want: true},
		{name: "mount tag exact match", tag: "mount:/", body: "Alert (mount:/)", want: false},
		{name: "dedupe equals tag at end", tag: "backup_job_id=123", body: "Backup failed. dedupe=backup_job_id=123", want: false},
		{name: "dedupe equals tag before newline", tag: "backup_job_id=123", body: "Backup failed. dedupe=backup_job_id=123\nerror details", want: false},
		{name: "dedupe equals value is not a prefix match", tag: "backup_job_id=12", body: "Backup failed. dedupe=backup_job_id=123", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			history := &fakeHistory{rows: []models.NotificationHistory{{
				EventKind: "test.event",
				Body:      tt.body,
				CreatedAt: time.Now(),
			}}}
			deps := Deps{History: history, Now: time.Now}
			if got := shouldFire(context.Background(), deps, "test.event", tt.tag, time.Hour); got != tt.want {
				t.Fatalf("shouldFire() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestContainsDedupeTag(t *testing.T) {
	tests := []struct {
		name string
		body string
		tag  string
		want bool
	}{
		{name: "start and end", body: "tag", tag: "tag", want: true},
		{name: "parentheses", body: "(tag)", tag: "tag", want: true},
		{name: "equals prefix", body: "dedupe=tag", tag: "tag", want: true},
		{name: "whitespace and newline suffix", body: "dedupe=tag\nmore", tag: "tag", want: true},
		{name: "longer parenthetical value", body: "(tagged)", tag: "tag", want: false},
		{name: "longer equals value", body: "dedupe=tagged", tag: "tag", want: false},
		{name: "invalid preceding delimiter", body: "x-tag", tag: "tag", want: false},
		{name: "invalid following delimiter", body: "tag,", tag: "tag", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := containsDedupeTag(tt.body, tt.tag); got != tt.want {
				t.Fatalf("containsDedupeTag(%q, %q) = %t, want %t", tt.body, tt.tag, got, tt.want)
			}
		})
	}
}
