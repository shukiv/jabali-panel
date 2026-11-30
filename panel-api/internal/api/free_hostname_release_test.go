package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// withFakeTLSService is withFakeService over TLS: a stored credential's API
// must be https. It records "<path> <body>" for every call.
func withFakeTLSService(t *testing.T, handler http.HandlerFunc) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	svc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, r.URL.Path+" "+string(b))
		mu.Unlock()
		handler(w, r)
	}))
	oldAPI, oldHTTP := freeHostnameAPI, freeHostnameHTTP
	freeHostnameAPI, freeHostnameHTTP = svc.URL, svc.Client()
	t.Cleanup(func() {
		freeHostnameAPI, freeHostnameHTTP = oldAPI, oldHTTP
		svc.Close()
	})
	return svc.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
}

func storedCred(api, label, token string) map[string]any {
	return map[string]any{"present": true, "content": "LABEL=" + label + "\nFQDN=" + label +
		".jabalihosted.com\nEMAIL=op@example.com\nTOKEN=" + token + "\nAPI=" + api + "\n"}
}

// After an IP move the claim gets a new name, switches the panel to it, and
// releases the old name with the old token.
func TestFreeHostnameClaim_AfterIPMoveReleasesTheOldName(t *testing.T) {
	api, calls := withFakeTLSService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/claim" {
			w.Write([]byte(`{"label":"182-54-236-148","fqdn":"182-54-236-148.jabalihosted.com","token":"newtok"}`))
			return
		}
		w.Write([]byte(`{"ok":true}`))
	})
	mockAgent := agent.NewMockClient().
		On("hostname.free.read", storedCred(api, "182-54-236-125", "oldtok")).
		On("hostname.free.apply", map[string]any{"ok": true}).
		On("system.set_hostname", map[string]any{"ok": true}).
		On("nginx.panel_landing_rehost", map[string]any{"ok": true})
	repo := &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, Hostname: "182-54-236-125.jabalihosted.com", PublicIPv4: "182.54.236.148"}}
	router := settingsRouter(true, repo, mockAgent)

	w := postFH(t, router, "/api/v1/admin/settings/free-hostname/claim", `{"email":"op@example.com","code":"123456"}`)
	if w.Code != 200 {
		t.Fatalf("claim HTTP %d: %s", w.Code, w.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if out["fqdn"] != "182-54-236-148.jabalihosted.com" || out["released"] != "182-54-236-125.jabalihosted.com" {
		t.Fatalf("claim response %v", out)
	}
	got := calls()
	if len(got) != 2 || !strings.HasPrefix(got[0], "/v1/claim ") || got[1] != `/v1/release {"token":"oldtok"}` {
		t.Fatalf("service calls %q", got)
	}
	if repo.getResult.Hostname != "182-54-236-148.jabalihosted.com" {
		t.Errorf("hostname %q", repo.getResult.Hostname)
	}
}

// A re-claim that gets the same name back releases nothing.
func TestFreeHostnameClaim_SameNameReleasesNothing(t *testing.T) {
	api, calls := withFakeTLSService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"label":"182-54-236-125","fqdn":"182-54-236-125.jabalihosted.com","token":"newtok"}`))
	})
	mockAgent := agent.NewMockClient().
		On("hostname.free.read", storedCred(api, "182-54-236-125", "oldtok")).
		On("hostname.free.apply", map[string]any{"ok": true}).
		On("system.set_hostname", map[string]any{"ok": true}).
		On("nginx.panel_landing_rehost", map[string]any{"ok": true})
	router := settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1}}, mockAgent)
	if w := postFH(t, router, "/api/v1/admin/settings/free-hostname/claim", `{"email":"op@example.com","code":"123456"}`); w.Code != 200 || strings.Contains(w.Body.String(), "released") {
		t.Fatalf("claim HTTP %d: %s", w.Code, w.Body.String())
	}
	if got := calls(); len(got) != 1 {
		t.Fatalf("service calls %q, want the claim only", got)
	}
}

func TestFreeHostnameRelease(t *testing.T) {
	for _, tc := range []struct {
		name      string
		hostname  string
		wantCode  int
		wantCalls int
		wantClear bool
	}{
		{"panel uses its own hostname", "panel.example.com", 200, 1, true},
		{"panel still uses the free name", "182-54-236-125.jabalihosted.com", http.StatusConflict, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, calls := withFakeTLSService(t, func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`{"ok":true}`))
			})
			mockAgent := agent.NewMockClient().
				On("hostname.free.read", storedCred(api, "182-54-236-125", "oldtok")).
				On("hostname.free.clear", map[string]any{"ok": true})
			router := settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, Hostname: tc.hostname}}, mockAgent)
			w := postFH(t, router, "/api/v1/admin/settings/free-hostname/release", `{}`)
			if w.Code != tc.wantCode {
				t.Fatalf("release HTTP %d: %s", w.Code, w.Body.String())
			}
			if got := calls(); len(got) != tc.wantCalls {
				t.Fatalf("service calls %q", got)
			}
			cleared := false
			for _, c := range mockAgent.Calls() {
				if c.Command == "hostname.free.clear" && strings.Contains(string(c.Params), `"label":"182-54-236-125"`) {
					cleared = true
				}
			}
			if cleared != tc.wantClear {
				t.Errorf("cleared=%v, want %v", cleared, tc.wantClear)
			}
		})
	}
}

func TestFreeHostnameRelease_NoneIs404(t *testing.T) {
	mockAgent := agent.NewMockClient().On("hostname.free.read", map[string]any{"present": false})
	router := settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1}}, mockAgent)
	if w := postFH(t, router, "/api/v1/admin/settings/free-hostname/release", `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("release HTTP %d: %s", w.Code, w.Body.String())
	}
}

// The status names the move and never carries the token.
func TestFreeHostnameStatus_MovedAndNoToken(t *testing.T) {
	mockAgent := agent.NewMockClient().On("hostname.free.read", storedCred("https://api.example", "182-54-236-125", "secrettok"))
	router := settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, Hostname: "182-54-236-125.jabalihosted.com", PublicIPv4: "182.54.236.148"}}, mockAgent)
	req := httptest.NewRequest("GET", "/api/v1/admin/settings/free-hostname", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status HTTP %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "secrettok") {
		t.Fatalf("status leaks the token: %s", w.Body.String())
	}
	var st map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	if st["registered"] != true || st["in_use"] != true || st["ip_moved"] != true || st["label_ipv4"] != "182.54.236.125" {
		t.Fatalf("status %v", st)
	}
}
