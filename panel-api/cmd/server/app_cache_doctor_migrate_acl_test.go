package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

func TestMigrateCacheACL_LegacyOnly(t *testing.T) {
	rows := []models.ApplicationInstall{
		{ID: "a1", UserID: "a", AppType: "wordpress", CacheEnabled: true, Status: "ready"},
		{ID: "a2", UserID: "a", AppType: "wordpress", CacheEnabled: true, Status: "ready"},
		{ID: "b1", UserID: "b", AppType: "wordpress", CacheEnabled: true, Status: "ready"},
	}
	usernames := map[string]string{"a": "alice", "b": "bob"}
	lookup := func(_ context.Context, _ *redis.Client, user string) (bool, error) { return user == "alice", nil }
	t.Run("account without legacy user is untouched", func(t *testing.T) {
		var sets, reaps []string
		var out bytes.Buffer
		_, err := runCacheACLMigration(context.Background(), rows[2:], usernames, api.ApplicationHandlerConfig{}, true, &out, lookup,
			func(_ context.Context, _ api.ApplicationHandlerConfig, id string, _, _ bool, _ string) error {
				sets = append(sets, id)
				return nil
			}, func(_ context.Context, _ *redis.Client, user string) error { reaps = append(reaps, user); return nil })
		if err != nil || len(sets) != 0 || len(reaps) != 0 {
			t.Fatalf("err=%v sets=%v reaps=%v, want no calls", err, sets, reaps)
		}
	})
	t.Run("all installs succeed then reap", func(t *testing.T) {
		var sets, reaps []string
		var out bytes.Buffer
		result, err := runCacheACLMigration(context.Background(), rows[:2], usernames, api.ApplicationHandlerConfig{}, true, &out, lookup,
			func(_ context.Context, _ api.ApplicationHandlerConfig, id string, _, _ bool, _ string) error {
				sets = append(sets, id)
				return nil
			},
			func(_ context.Context, _ *redis.Client, user string) error { reaps = append(reaps, user); return nil })
		if err != nil || len(sets) != 2 || len(reaps) != 1 || reaps[0] != "alice" || result.LegacyUsers != 1 {
			t.Fatalf("result=%+v err=%v sets=%v reaps=%v", result, err, sets, reaps)
		}
	})
	t.Run("one install failure skips reap", func(t *testing.T) {
		var sets, reaps []string
		var out bytes.Buffer
		_, err := runCacheACLMigration(context.Background(), rows[:2], usernames, api.ApplicationHandlerConfig{}, true, &out, lookup,
			func(_ context.Context, _ api.ApplicationHandlerConfig, id string, _, _ bool, _ string) error {
				sets = append(sets, id)
				if id == "a2" {
					return errors.New("provision failed")
				}
				return nil
			}, func(_ context.Context, _ *redis.Client, user string) error { reaps = append(reaps, user); return nil })
		if err == nil || len(sets) != 2 || len(reaps) != 0 || !strings.Contains(out.String(), "SKIP reap wp_alice") {
			t.Fatalf("err=%v sets=%v reaps=%v out=%q", err, sets, reaps, out.String())
		}
	})
	t.Run("lookup error fails account without provisioning or reap", func(t *testing.T) {
		var sets, reaps []string
		var out bytes.Buffer
		badLookup := func(context.Context, *redis.Client, string) (bool, error) {
			return false, errors.New("redis unavailable")
		}
		result, err := runCacheACLMigration(context.Background(), rows[:2], usernames, api.ApplicationHandlerConfig{}, true, &out, badLookup,
			func(_ context.Context, _ api.ApplicationHandlerConfig, id string, _, _ bool, _ string) error {
				sets = append(sets, id)
				return nil
			},
			func(_ context.Context, _ *redis.Client, user string) error { reaps = append(reaps, user); return nil })
		if err == nil || result.Failed != 1 || len(sets) != 0 || len(reaps) != 0 {
			t.Fatalf("result=%+v err=%v sets=%v reaps=%v out=%q", result, err, sets, reaps, out.String())
		}
	})
}

func TestCacheDoctorLegacyOnlyRequiresMigrateACL(t *testing.T) {
	cmd := newAppCacheDoctorCmd()
	cmd.PreRunE = nil
	cmd.SetArgs([]string{"--legacy-only"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--legacy-only needs --migrate-acl") {
		t.Fatalf("err=%v, want legacy-only validation error", err)
	}
}

func TestCacheDoctorLegacyOnlySkipsDriftScan(t *testing.T) {
	oldHealth := cacheDoctorCacheHealth
	t.Cleanup(func() { cacheDoctorCacheHealth = oldHealth })

	healthCalls := 0
	cacheDoctorCacheHealth = func(context.Context, string, string) (json.RawMessage, error) {
		healthCalls++
		return nil, nil
	}
	var report bytes.Buffer
	runCacheDoctorDriftScan(true, func() {
		_, _ = cacheDoctorCacheHealth(context.Background(), "/site", "tenant")
		_, _ = report.WriteString("DRIFT site\n")
	})
	if healthCalls != 0 || report.Len() != 0 {
		t.Fatalf("health calls=%d report=%q, want no health calls or report", healthCalls, report.String())
	}
}
