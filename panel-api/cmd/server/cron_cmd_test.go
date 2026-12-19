package main

import (
	"bytes"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestCronCreateHumanOutputReportsWhatHappened(t *testing.T) {
	for _, tc := range []struct {
		name               string
		enabled, suspended bool
		want               string
	}{
		{"applied", true, false, "Created cron job job-1 (Daily) for alice (applied).\n"},
		{"disabled", false, false, "Created cron job job-1 (Daily) for alice (disabled; no timer installed).\n"},
		{"suspended", true, true, "Created cron job job-1 (Daily) for alice (saved; the timer is installed when the account is unsuspended).\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			printCronCreateResult(&out, &models.CronJob{ID: "job-1", Name: "Daily", Enabled: tc.enabled}, "alice", tc.suspended)
			if got := out.String(); got != tc.want {
				t.Fatalf("stdout = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCronUpdateHumanOutputReportsWhatHappened(t *testing.T) {
	for _, tc := range []struct {
		name               string
		enabled, suspended bool
		want               string
	}{
		{"applied", true, false, "Updated cron job job-1 (applied).\n"},
		{"disabled", false, false, "Updated cron job job-1 (disabled; no timer installed).\n"},
		{"suspended", true, true, "Updated cron job job-1 (saved; the timer is installed when the account is unsuspended).\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			printCronUpdateResult(&out, &models.CronJob{ID: "job-1", Enabled: tc.enabled}, tc.suspended)
			if got := out.String(); got != tc.want {
				t.Fatalf("stdout = %q, want %q", got, tc.want)
			}
		})
	}
}
