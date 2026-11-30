package freehostname

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// fakeAgent answers hostname.free.read with content (present when non-empty)
// and records hostname.free.clear calls.
type fakeAgent struct {
	content string
	cleared []string
}

func (f *fakeAgent) Call(_ context.Context, cmd string, params any) (json.RawMessage, error) {
	switch cmd {
	case "hostname.free.read":
		return json.Marshal(map[string]any{"present": f.content != "", "content": f.content})
	case "hostname.free.clear":
		p, _ := params.(map[string]string)
		f.cleared = append(f.cleared, p["label"])
		return json.RawMessage(`{"ok":true}`), nil
	}
	return nil, errors.New("unexpected " + cmd)
}

func credFile(api string) string {
	return "LABEL=203-0-113-7\nFQDN=203-0-113-7.jabalihosted.com\nEMAIL=op@example.com\nTOKEN=tok123\nAPI=" + api + "\n"
}

// releaseService answers /v1/release with status and records each body.
func releaseService(t *testing.T, status int) (*httptest.Server, *[]string) {
	t.Helper()
	var bodies []string
	svc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.URL.Path+" "+string(b))
		w.WriteHeader(status)
		w.Write([]byte(`{"error":"x","message":"m"}`))
	}))
	t.Cleanup(svc.Close)
	return svc, &bodies
}

func TestReleaseStored(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hostname   string
		status     int
		wantErr    error
		wantCalls  int
		wantForget bool
	}{
		{"released", "panel.example.com", http.StatusOK, nil, 1, true},
		{"already gone at the service", "panel.example.com", http.StatusUnauthorized, nil, 1, true},
		{"revoked at the service", "panel.example.com", http.StatusForbidden, nil, 1, true},
		{"panel still uses it", "203-0-113-7.jabalihosted.com.", http.StatusOK, ErrInUse, 0, false},
		{"service error keeps the credential", "panel.example.com", http.StatusInternalServerError, nil, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, bodies := releaseService(t, tc.status)
			ag := &fakeAgent{content: credFile(svc.URL)}
			fqdn, err := ReleaseStored(context.Background(), ag, svc.Client(), tc.hostname)
			if fqdn != "203-0-113-7.jabalihosted.com" {
				t.Errorf("fqdn %q", fqdn)
			}
			switch {
			case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
				t.Errorf("err %v, want %v", err, tc.wantErr)
			case tc.status == http.StatusInternalServerError:
				var se *ServiceError
				if !errors.As(err, &se) || se.Status != 500 {
					t.Errorf("err %v, want a ServiceError 500", err)
				}
			case tc.wantErr == nil && tc.status != http.StatusInternalServerError && err != nil:
				t.Errorf("err %v", err)
			}
			if len(*bodies) != tc.wantCalls {
				t.Fatalf("service calls %v, want %d", *bodies, tc.wantCalls)
			}
			if tc.wantCalls == 1 && (*bodies)[0] != `/v1/release {"token":"tok123"}` {
				t.Errorf("release call %q", (*bodies)[0])
			}
			if forgot := len(ag.cleared) == 1 && ag.cleared[0] == "203-0-113-7"; forgot != tc.wantForget {
				t.Errorf("cleared %v, want forget=%v", ag.cleared, tc.wantForget)
			}
		})
	}
}

func TestReleaseStored_NoCredential(t *testing.T) {
	if _, err := ReleaseStored(context.Background(), &fakeAgent{}, http.DefaultClient, "x"); !errors.Is(err, ErrNoCredential) {
		t.Fatalf("err %v, want ErrNoCredential", err)
	}
}

// A malformed file read through the agent is refused like one read from disk.
func TestStored_RefusesBadValues(t *testing.T) {
	ag := &fakeAgent{content: credFile("http://plain.example")}
	if _, err := Stored(context.Background(), ag); err == nil || strings.Contains(err.Error(), "tok123") {
		t.Fatalf("err %v, want a refusal without the token", err)
	}
}

func TestStatusOf(t *testing.T) {
	cred := func(label string) *Credential {
		return &Credential{Label: label, FQDN: label + ".jabalihosted.com", Token: "t", API: "https://x"}
	}
	for _, tc := range []struct {
		name           string
		cred           *Credential
		s              *models.ServerSettings
		inUse, moved   bool
		wantLabelIPv4  string
		wantRegistered bool
	}{
		{"none", nil, &models.ServerSettings{Hostname: "panel.example.com"}, false, false, "", false},
		{"in use, same address", cred("182-54-236-125"), &models.ServerSettings{Hostname: "182-54-236-125.jabalihosted.com", PublicIPv4: "182.54.236.125"}, true, false, "182.54.236.125", true},
		{"in use, moved", cred("182-54-236-125"), &models.ServerSettings{Hostname: "182-54-236-125.jabalihosted.com", PublicIPv4: "182.54.236.148"}, true, true, "182.54.236.125", true},
		{"collision suffix, same address", cred("182-54-236-125-b"), &models.ServerSettings{Hostname: "x.example", PublicIPv4: "182.54.236.125"}, false, false, "182.54.236.125", true},
		{"no public IPv4 known", cred("182-54-236-125"), &models.ServerSettings{Hostname: "x.example"}, false, false, "182.54.236.125", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := StatusOf(tc.cred, tc.s)
			if st.Registered != tc.wantRegistered || st.InUse != tc.inUse || st.IPMoved != tc.moved || st.LabelIPv4 != tc.wantLabelIPv4 {
				t.Fatalf("status %+v", st)
			}
			b, _ := json.Marshal(st)
			if strings.Contains(string(b), `"t"`) || strings.Contains(string(b), "token") {
				t.Fatalf("status JSON carries the token: %s", b)
			}
		})
	}
}
