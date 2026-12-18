package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/settingsops"
)

func TestSettingsSetAuditMetaIncludesChangedSwitch(t *testing.T) {
	before := &models.ServerSettings{}
	after := &models.ServerSettings{AutomationApiPublicEnabled: true}
	meta := settingsChangeAuditMeta(before, after)
	if meta == nil {
		t.Fatal("expected audit metadata for a changed setting")
	}
	fields, ok := meta["fields"].([]string)
	if !ok || len(fields) != 1 || fields[0] != "automation_api_public_enabled" {
		t.Fatalf("fields = %#v", meta["fields"])
	}
	switches, ok := meta["switches"].(map[string]bool)
	if !ok || switches["automation_api_public_enabled"] != true {
		t.Fatalf("switches = %#v", meta["switches"])
	}
	raw, err := json.Marshal(meta)
	if err != nil || strings.Contains(string(raw), "true") == false {
		t.Fatalf("unexpected audit meta %s (err=%v)", raw, err)
	}
}

// TestSettingsRegistryApply covers Gitea #539 criterion #4: unknown keys and
// invalid values are rejected; valid values apply and flag nginx side effects.
func TestSettingsRegistryApply(t *testing.T) {
	t.Run("unknown key rejected", func(t *testing.T) {
		if _, ok := settableKeys["does_not_exist"]; ok {
			t.Fatal("unexpected key in registry")
		}
	})

	cases := []struct {
		name    string
		key     string
		val     string
		wantErr bool
		check   func(t *testing.T, s *models.ServerSettings)
	}{
		{name: "bool true", key: "webmail_enabled", val: "true", check: func(t *testing.T, s *models.ServerSettings) {
			if !s.WebmailEnabled {
				t.Fatal("want WebmailEnabled true")
			}
		}},
		{name: "bool off alias", key: "postgres_enabled", val: "off", check: func(t *testing.T, s *models.ServerSettings) {
			if s.PostgresEnabled {
				t.Fatal("want PostgresEnabled false")
			}
		}},
		{name: "bool invalid", key: "webmail_enabled", val: "maybe", wantErr: true},
		// GH #2131: stored in the same form the REST PATCH stores it.
		{name: "dns secondaries normalized", key: "dns_secondary_ips", val: " 192.0.2.53 2001:DB8::0:53,", check: func(t *testing.T, s *models.ServerSettings) {
			if s.DNSSecondaryIPs != "192.0.2.53,2001:db8::53" {
				t.Fatalf("want 192.0.2.53,2001:db8::53 got %q", s.DNSSecondaryIPs)
			}
		}},
		{name: "nginx str", key: "nginx_client_max_body_size", val: "50m", check: func(t *testing.T, s *models.ServerSettings) {
			if s.NginxClientMaxBodySize != "50m" {
				t.Fatalf("want 50m got %q", s.NginxClientMaxBodySize)
			}
		}},
		{name: "nginx worker_connections valid", key: "nginx_worker_connections", val: "1024", check: func(t *testing.T, s *models.ServerSettings) {
			if s.NginxWorkerConnections != 1024 {
				t.Fatalf("want 1024 got %d", s.NginxWorkerConnections)
			}
		}},
		{name: "nginx worker_connections invalid", key: "nginx_worker_connections", val: "lots", wantErr: true},
		// PR #2180: validation policy only, so nginx isn't re-applied, as on REST.
		{name: "nginx proxy allow internal", key: "nginx_proxy_allow_internal", val: "on", check: func(t *testing.T, s *models.ServerSettings) {
			if !s.NginxProxyAllowInternal || nginxDirty {
				t.Fatalf("want flag on and nginx untouched, got flag=%v nginxDirty=%v", s.NginxProxyAllowInternal, nginxDirty)
			}
		}},
		{name: "dns preset valid", key: "dns_user_record_policy_preset", val: "hosting-safe"},
		{name: "dns preset invalid", key: "dns_user_record_policy_preset", val: "nope", wantErr: true},
		{name: "hostname fqdn", key: "hostname", val: "  182-54-236-60-b.jabalihosted.com  ", check: func(t *testing.T, s *models.ServerSettings) {
			if s.Hostname != "182-54-236-60-b.jabalihosted.com" {
				t.Fatalf("want trimmed fqdn, got %q", s.Hostname)
			}
		}},
		{name: "hostname empty rejected", key: "hostname", val: "   ", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nginxDirty = false
			def, ok := settableKeys[tc.key]
			if !ok {
				t.Fatalf("key %q not in registry", tc.key)
			}
			s := &models.ServerSettings{ID: 1, SSHPort: 22}
			err := def.apply(s, tc.val)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error for %s=%s", tc.key, tc.val)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.check != nil {
				tc.check(t, s)
			}
		})
	}
}

// TestSettingsHostnameParity covers the JAB-213 CLI gap: `settings set
// hostname=` must (1) reach the same FQDN validation the REST PATCH uses via
// settingsops.Validate, and (2) be detectable as a change so the
// system.set_hostname side effect fires. Without a CLI writer for hostname the
// free-hostname conversion could not be driven headlessly.
func TestSettingsHostnameParity(t *testing.T) {
	def := settableKeys["hostname"]

	t.Run("valid fqdn passes shared validation", func(t *testing.T) {
		s := &models.ServerSettings{ID: 1, SSHPort: 22}
		if err := def.apply(s, "182-54-236-60-b.jabalihosted.com"); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if err := settingsops.Validate(s); err != nil {
			t.Fatalf("settingsops.Validate rejected a valid fqdn: %v", err)
		}
	})

	t.Run("invalid fqdn rejected by shared validation", func(t *testing.T) {
		s := &models.ServerSettings{ID: 1, SSHPort: 22}
		// Passes the setter's non-empty guard but must fail hostnameRE.
		if err := def.apply(s, "bad host!name"); err != nil {
			t.Fatalf("apply should defer format checks to settingsops.Validate: %v", err)
		}
		if err := settingsops.Validate(s); err == nil {
			t.Fatal("settingsops.Validate accepted an invalid hostname")
		}
	})

	t.Run("change is detectable for the side effect", func(t *testing.T) {
		s := &models.ServerSettings{ID: 1, SSHPort: 22, Hostname: "mx.jabali-panel.com"}
		before := *s
		if err := def.apply(s, "182-54-236-60-b.jabalihosted.com"); err != nil {
			t.Fatal(err)
		}
		if s.Hostname == before.Hostname {
			t.Fatal("hostname change not detectable — system.set_hostname would not fire")
		}
	})

	t.Run("hostname key does not flip nginxDirty", func(t *testing.T) {
		nginxDirty = false
		s := &models.ServerSettings{ID: 1, SSHPort: 22}
		if err := def.apply(s, "host.example.com"); err != nil {
			t.Fatal(err)
		}
		if nginxDirty {
			t.Fatal("hostname must not trigger the nginx side effect")
		}
	})
}

// TestSettingsNginxDirtyFlag verifies nginx-key setters flip nginxDirty so the
// nginx.tunables.apply side effect fires, while non-nginx keys do not.
func TestSettingsNginxDirtyFlag(t *testing.T) {
	nginxDirty = false
	s := &models.ServerSettings{ID: 1, SSHPort: 22}
	if err := settableKeys["webmail_enabled"].apply(s, "true"); err != nil {
		t.Fatal(err)
	}
	if nginxDirty {
		t.Fatal("non-nginx key must not set nginxDirty")
	}
	if err := settableKeys["nginx_gzip"].apply(s, "off"); err != nil {
		t.Fatal(err)
	}
	if !nginxDirty {
		t.Fatal("nginx key must set nginxDirty")
	}
	nginxDirty = false
}

// nginx_post_quantum_tls is a bool switch in the nginx family: it sets the
// field, including off, and marks the nginx side effect dirty.
func TestSettableKeys_NginxPostQuantumTLS(t *testing.T) {
	s := &models.ServerSettings{ID: 1, SSHPort: 22, NginxPostQuantumTLS: true}
	nginxDirty = false
	if err := settableKeys["nginx_post_quantum_tls"].apply(s, "off"); err != nil {
		t.Fatal(err)
	}
	if s.NginxPostQuantumTLS {
		t.Fatal("off must persist as false")
	}
	if !nginxDirty {
		t.Fatal("nginx key must set nginxDirty")
	}
	nginxDirty = false
}

// mail_exchange is the server-wide Exchange switch: on/off persist both ways.
func TestSettableKeys_MailExchange(t *testing.T) {
	s := &models.ServerSettings{ID: 1, SSHPort: 22}
	for _, tc := range []struct {
		raw  string
		want bool
	}{{"on", true}, {"off", false}, {"true", true}, {"0", false}} {
		if err := settableKeys["mail_exchange"].apply(s, tc.raw); err != nil {
			t.Fatal(err)
		}
		if s.MailExchangeEnabled != tc.want {
			t.Fatalf("%s: MailExchangeEnabled = %v", tc.raw, s.MailExchangeEnabled)
		}
	}
	if err := settableKeys["mail_exchange"].apply(s, "maybe"); err == nil {
		t.Fatal("an unknown value was accepted")
	}
}

func TestSettableKeys_AutomationAPIPublicEnabled(t *testing.T) {
	def, ok := settableKeys["automation_api_public_enabled"]
	if !ok {
		t.Fatal("automation_api_public_enabled missing from settableKeys")
	}
	for _, tc := range []struct {
		raw  string
		want bool
	}{{"true", true}, {"false", false}, {"on", true}, {"off", false}} {
		s := &models.ServerSettings{ID: 1, SSHPort: 22}
		if err := def.apply(s, tc.raw); err != nil {
			t.Fatalf("apply %q: %v", tc.raw, err)
		}
		if s.AutomationApiPublicEnabled != tc.want {
			t.Fatalf("%q: AutomationApiPublicEnabled = %v, want %v", tc.raw, s.AutomationApiPublicEnabled, tc.want)
		}
	}
	if err := def.apply(&models.ServerSettings{}, "maybe"); err == nil {
		t.Fatal("non-bool value was accepted")
	}
}

func TestPanelExtraHostnamesSetting(t *testing.T) {
	s := &models.ServerSettings{Hostname: "panel.example.com"}
	if err := settableKeys["panel_extra_hostnames"].apply(s, " Alias.Example.org.,alias.example.org "); err != nil {
		t.Fatal(err)
	}
	if s.PanelExtraHostnames != "alias.example.org" {
		t.Fatalf("got %q", s.PanelExtraHostnames)
	}
	if err := settableKeys["panel_extra_hostnames"].apply(s, "panel.example.com"); err == nil {
		t.Fatal("expected invalid hostname error")
	}
}

func TestSettingsFTPEnabled(t *testing.T) {
	def, ok := settableKeys["ftp_enabled"]
	if !ok {
		t.Fatal("ftp_enabled missing from settableKeys")
	}

	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{name: "enable", raw: "true", want: true},
		{name: "disable", raw: "false", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &models.ServerSettings{}
			if err := def.apply(s, tc.raw); err != nil {
				t.Fatal(err)
			}
			if s.FTPEnabled != tc.want {
				t.Fatalf("FTPEnabled = %v, want %v", s.FTPEnabled, tc.want)
			}
		})
	}
}

func TestSettingsKeysListsFTPEnabled(t *testing.T) {
	cmd := newSettingsKeysCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ftp_enabled\t") {
		t.Fatalf("settings keys omitted ftp_enabled: %s", out.String())
	}
}

func TestApplySettingsSideEffectsFTP(t *testing.T) {
	for _, tc := range []struct {
		name       string
		before     bool
		after      bool
		wantMethod string
		wantParams map[string]any
	}{
		{name: "enable", after: true, wantMethod: "system.module.install", wantParams: map[string]any{"key": "ftp"}},
		{name: "disable", before: true, wantMethod: "ftp.disable", wantParams: map[string]any{}},
		{name: "unchanged", before: true, after: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := stubSettingsDispatch(t, nil)
			before := models.ServerSettings{FTPEnabled: tc.before}
			after := models.ServerSettings{FTPEnabled: tc.after}
			err := applySettingsSideEffects(context.Background(), applyCmd(), nil, &after, before)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantMethod == "" {
				if len(*calls) != 0 {
					t.Fatalf("unexpected calls: %+v", *calls)
				}
				return
			}
			if len(*calls) != 1 {
				t.Fatalf("calls = %+v, want one %s", *calls, tc.wantMethod)
			}
			if (*calls)[0].Method != tc.wantMethod || !reflect.DeepEqual((*calls)[0].Params, tc.wantParams) {
				t.Fatalf("call = %+v, want %s with %v", (*calls)[0], tc.wantMethod, tc.wantParams)
			}
		})
	}

	t.Run("disable failure reports DB remains updated", func(t *testing.T) {
		stubSettingsDispatch(t, errors.New("agent unavailable"))
		after := models.ServerSettings{FTPEnabled: false}
		err := applySettingsSideEffects(context.Background(), applyCmd(), nil, &after, models.ServerSettings{FTPEnabled: true})
		if err == nil || !strings.Contains(err.Error(), "DB updated, but ftp.disable failed") || !strings.Contains(err.Error(), "panel retries the shutdown on its next pass") {
			t.Fatalf("error = %v", err)
		}
		if after.FTPEnabled {
			t.Fatal("failed shutdown reverted the requested DB value")
		}
	})

	t.Run("FTP config reapply is consumed", func(t *testing.T) {
		calls := stubSettingsDispatch(t, nil)
		before := models.ServerSettings{FTPEnabled: true}
		after := models.ServerSettings{FTPEnabled: true, FTPAllowPlaintext: true}
		if err := applySettingsSideEffects(context.Background(), applyCmd(), nil, &after, before); err != nil {
			t.Fatal(err)
		}
		if len(*calls) != 1 || (*calls)[0].Method != "system.module.install" || !reflect.DeepEqual((*calls)[0].Params, map[string]any{"key": "ftp"}) {
			t.Fatalf("calls = %+v", *calls)
		}
	})
}

func TestRunSettingsSetFTPEnabledPersistsBeforeDispatch(t *testing.T) {
	repo := &recordingRepo{current: &models.ServerSettings{SSHPort: 22}}
	calls := stubSettingsDispatch(t, nil)
	cmd := applyCmd()
	if err := runSettingsSetWithRepo(cmd, []string{"ftp_enabled=true"}, repo); err != nil {
		t.Fatal(err)
	}
	if !repo.current.FTPEnabled {
		t.Fatal("persisted settings row has FTPEnabled false")
	}
	if len(*calls) != 1 || (*calls)[0].Method != "system.module.install" {
		t.Fatalf("calls = %+v", *calls)
	}

	repo = &recordingRepo{current: &models.ServerSettings{SSHPort: 22, FTPEnabled: true}}
	calls = stubSettingsDispatch(t, errors.New("agent unavailable"))
	err := runSettingsSetWithRepo(cmd, []string{"ftp_enabled=false"}, repo)
	if err == nil || !strings.Contains(err.Error(), "DB updated, but ftp.disable failed") {
		t.Fatalf("error = %v", err)
	}
	if repo.current.FTPEnabled {
		t.Fatal("failed shutdown reverted the persisted operator setting")
	}
}
