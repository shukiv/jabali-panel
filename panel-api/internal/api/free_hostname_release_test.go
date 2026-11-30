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

// withRecordingService is withFakeService that records "<path> <body>".
func withRecordingService(t *testing.T, handler http.HandlerFunc) func() []string {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
}

func held(cur, prev string) map[string]any {
	out := map[string]any{}
	if cur != "" {
		out["current"] = map[string]string{"label": cur, "fqdn": cur + ".jabalihosted.com"}
	}
	if prev != "" {
		out["previous"] = map[string]string{"label": prev, "fqdn": prev + ".jabalihosted.com"}
	}
	return out
}

func fhAgentCall(m *agent.MockClient, command string) (map[string]any, bool) {
	for _, c := range m.Calls() {
		if c.Command == command {
			var p map[string]any
			_ = json.Unmarshal(c.Params, &p)
			return p, true
		}
	}
	return nil, false
}

func claimMock(prior string) *agent.MockClient {
	return agent.NewMockClient().
		On("hostname.free.read", held(prior, "")).
		On("hostname.free.apply", map[string]any{"ok": true}).
		On("hostname.free.release", map[string]any{"released": prior + ".jabalihosted.com"}).
		On("system.set_hostname", map[string]any{"ok": true}).
		On("nginx.panel_landing_rehost", map[string]any{"ok": true})
}

// After an IP move the claim gets a new name, switches the panel to it, and
// has the agent release the previous one; panel-api never handles its token.
func TestFreeHostnameClaim_AfterIPMoveReleasesThePreviousName(t *testing.T) {
	calls := withRecordingService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"label":"182-54-236-148","fqdn":"182-54-236-148.jabalihosted.com","token":"newtok"}`))
	})
	mockAgent := claimMock("182-54-236-125")
	repo := &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, Hostname: "182-54-236-125.jabalihosted.com", PublicIPv4: "182.54.236.148"}}
	w := postFH(t, settingsRouter(true, repo, mockAgent), "/api/v1/admin/settings/free-hostname/claim", `{"email":"op@example.com","code":"123456"}`)
	if w.Code != 200 {
		t.Fatalf("claim HTTP %d: %s", w.Code, w.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if out["fqdn"] != "182-54-236-148.jabalihosted.com" || out["released"] != "182-54-236-125.jabalihosted.com" {
		t.Fatalf("claim response %v", out)
	}
	p, ok := fhAgentCall(mockAgent, "hostname.free.release")
	if !ok || p["previous"] != true || p["label"] != "182-54-236-125" {
		t.Fatalf("release call %v %v", p, ok)
	}
	if got := calls(); len(got) != 1 || !strings.HasPrefix(got[0], "/v1/claim ") {
		t.Fatalf("service calls %q, want the claim only (the release runs root-side)", got)
	}
	if repo.getResult.Hostname != "182-54-236-148.jabalihosted.com" {
		t.Errorf("hostname %q", repo.getResult.Hostname)
	}
}

// The service still sees the old address: the new name is a duplicate on it.
// It is given back at once and nothing on the server changes.
func TestFreeHostnameClaim_SameAddressGivesTheDuplicateBack(t *testing.T) {
	calls := withRecordingService(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/claim" {
			w.Write([]byte(`{"label":"182-54-236-125-b","fqdn":"182-54-236-125-b.jabalihosted.com","token":"duptok"}`))
			return
		}
		w.Write([]byte(`{"ok":true}`))
	})
	mockAgent := claimMock("182-54-236-125")
	repo := &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, Hostname: "182-54-236-125.jabalihosted.com", PublicIPv4: "182.54.236.148"}}
	w := postFH(t, settingsRouter(true, repo, mockAgent), "/api/v1/admin/settings/free-hostname/claim", `{"email":"op@example.com","code":"123456"}`)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "same_address") {
		t.Fatalf("claim HTTP %d: %s", w.Code, w.Body.String())
	}
	if got := calls(); len(got) != 2 || got[1] != `/v1/release {"token":"duptok"}` {
		t.Fatalf("service calls %q", got)
	}
	for _, cmd := range []string{"hostname.free.apply", "hostname.free.release"} {
		if _, ok := fhAgentCall(mockAgent, cmd); ok {
			t.Errorf("%s ran on a same-address claim", cmd)
		}
	}
	if repo.getResult.Hostname != "182-54-236-125.jabalihosted.com" {
		t.Errorf("hostname changed to %q", repo.getResult.Hostname)
	}
}

// A replaced name still pending: another claim would overwrite its
// credential, so it is refused before the code is spent.
func TestFreeHostnameClaim_RefusedWhileAPreviousNameIsPending(t *testing.T) {
	calls := withRecordingService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"label":"182-54-236-160","fqdn":"182-54-236-160.jabalihosted.com","token":"newtok"}`))
	})
	mockAgent := agent.NewMockClient().On("hostname.free.read", held("182-54-236-148", "182-54-236-125"))
	w := postFH(t, settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1}}, mockAgent), "/api/v1/admin/settings/free-hostname/claim", `{"email":"op@example.com","code":"123456"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "previous_pending") {
		t.Fatalf("claim HTTP %d: %s", w.Code, w.Body.String())
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("service called: %q", got)
	}
}

// A re-claim of the same name releases nothing.
func TestFreeHostnameClaim_SameNameReleasesNothing(t *testing.T) {
	withRecordingService(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"label":"182-54-236-125","fqdn":"182-54-236-125.jabalihosted.com","token":"newtok"}`))
	})
	mockAgent := claimMock("182-54-236-125")
	w := postFH(t, settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1}}, mockAgent), "/api/v1/admin/settings/free-hostname/claim", `{"email":"op@example.com","code":"123456"}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), "released") {
		t.Fatalf("claim HTTP %d: %s", w.Code, w.Body.String())
	}
	if _, ok := fhAgentCall(mockAgent, "hostname.free.release"); ok {
		t.Error("released on a same-name re-claim")
	}
}

func TestFreeHostnameRelease_OutcomeStatuses(t *testing.T) {
	for _, tc := range []struct {
		outcome map[string]any
		want    int
		body    string
	}{
		{map[string]any{"released": "182-54-236-125.jabalihosted.com"}, 200, `"released":"182-54-236-125.jabalihosted.com"`},
		{map[string]any{"error": "hostname_in_use", "message": "m", "used_by": []string{"panel hostname"}}, 409, `"used_by":["panel hostname"]`},
		{map[string]any{"error": "changed", "message": "m"}, 409, `"changed"`},
		{map[string]any{"error": "release_failed", "message": "nope"}, 422, `"nope"`},
		{map[string]any{"error": "service_unreachable", "message": "m"}, 502, `{"error":"service_unreachable"}`},
		{map[string]any{"error": "credential_remove_failed", "message": "m"}, 500, `"credential_remove_failed"`},
	} {
		t.Run(tc.body, func(t *testing.T) {
			mockAgent := agent.NewMockClient().
				On("hostname.free.read", held("182-54-236-125", "")).
				On("hostname.free.release", tc.outcome)
			w := postFH(t, settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1}}, mockAgent), "/api/v1/admin/settings/free-hostname/release", `{}`)
			if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("HTTP %d %s, want %d with %s", w.Code, w.Body.String(), tc.want, tc.body)
			}
			if p, _ := fhAgentCall(mockAgent, "hostname.free.release"); p["label"] != "182-54-236-125" || p["previous"] != false {
				t.Errorf("release params %v", p)
			}
		})
	}
}

func TestFreeHostnameRelease_PreviousAndNone(t *testing.T) {
	mockAgent := agent.NewMockClient().
		On("hostname.free.read", held("182-54-236-148", "182-54-236-125")).
		On("hostname.free.release", map[string]any{"released": "182-54-236-125.jabalihosted.com"})
	router := settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1}}, mockAgent)
	if w := postFH(t, router, "/api/v1/admin/settings/free-hostname/release", `{"previous":true}`); w.Code != 200 {
		t.Fatalf("HTTP %d %s", w.Code, w.Body.String())
	}
	if p, _ := fhAgentCall(mockAgent, "hostname.free.release"); p["label"] != "182-54-236-125" || p["previous"] != true {
		t.Errorf("release params %v", p)
	}

	none := agent.NewMockClient().On("hostname.free.read", held("", ""))
	if w := postFH(t, settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1}}, none), "/api/v1/admin/settings/free-hostname/release", `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("none: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestFreeHostnameStatus_Moved(t *testing.T) {
	mockAgent := agent.NewMockClient().On("hostname.free.read", held("182-54-236-125", ""))
	router := settingsRouter(true, &mockServerSettingsRepo{getResult: &models.ServerSettings{ID: 1, Hostname: "182-54-236-125.jabalihosted.com", PublicIPv4: "182.54.236.148"}}, mockAgent)
	req := httptest.NewRequest("GET", "/api/v1/admin/settings/free-hostname", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	var st map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	if w.Code != 200 || st["registered"] != true || st["in_use"] != true || st["ip_moved"] != true || st["label_ipv4"] != "182.54.236.125" {
		t.Fatalf("HTTP %d status %v", w.Code, st)
	}
}
