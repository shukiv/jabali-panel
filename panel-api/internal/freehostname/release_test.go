package freehostname

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// releaseService answers /v1/release with status and the error code (the
// service's bad_token / revoked, or "x") and records each body.
func releaseService(t *testing.T, status int, code string) (*httptest.Server, *[]string) {
	t.Helper()
	var bodies []string
	svc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.URL.Path+" "+string(b))
		w.WriteHeader(status)
		w.Write([]byte(`{"error":"` + code + `","message":"m"}`))
	}))
	t.Cleanup(svc.Close)
	return svc, &bodies
}

// withCredFiles points EnvPath at a temp dir and writes the current and
// previous credentials ("" = none).
func withCredFiles(t *testing.T, api, cur, prev string) {
	t.Helper()
	orig := EnvPath
	EnvPath = filepath.Join(t.TempDir(), "hostname.env")
	t.Cleanup(func() { EnvPath = orig })
	for path, label := range map[string]string{EnvPath: cur, PrevPath(): prev} {
		if label == "" {
			continue
		}
		body := "LABEL=" + label + "\nFQDN=" + label + ".jabalihosted.com\nEMAIL=op@example.com\nTOKEN=tok-" + label + "\nAPI=" + api + "\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReleaseLocal(t *testing.T) {
	own := &models.ServerSettings{Hostname: "panel.example.com"}
	for _, tc := range []struct {
		name      string
		s         *models.ServerSettings
		previous  bool
		label     string
		status    int
		code      string
		want      ReleaseOutcome
		wantCalls int
		wantGone  bool
		timerOff  bool
	}{
		{"released", own, false, "", 200, "", ReleaseOutcome{Released: "203-0-113-7.jabalihosted.com"}, 1, true, true},
		{"previous released, timer kept", own, true, "", 200, "", ReleaseOutcome{Released: "203-0-113-9.jabalihosted.com"}, 1, true, false},
		{"already gone at the service", own, false, "", 401, "bad_token", ReleaseOutcome{Released: "203-0-113-7.jabalihosted.com"}, 1, true, true},
		{"revoked at the service", own, false, "", 403, "revoked", ReleaseOutcome{Released: "203-0-113-7.jabalihosted.com"}, 1, true, true},
		{"service error keeps the credential", own, false, "", 500, "x", ReleaseOutcome{Error: OutcomeRefused, Message: "m"}, 1, false, false},
		{"a bare 403 (a WAF in front) keeps the credential", own, false, "", 403, "x", ReleaseOutcome{Error: OutcomeRefused, Message: "m"}, 1, false, false},
		{"label changed since it was read", own, false, "203-0-113-8", 200, "", ReleaseOutcome{Error: OutcomeChanged}, 0, false, false},
		{"panel still uses it", &models.ServerSettings{Hostname: "203-0-113-7.jabalihosted.com."}, false, "", 200, "",
			ReleaseOutcome{Error: OutcomeInUse, UsedBy: []string{"panel hostname", "mail hostname", "preview URLs"}}, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, bodies := releaseService(t, tc.status, tc.code)
			withCredFiles(t, svc.URL, "203-0-113-7", "203-0-113-9")
			timerOff := false
			got := ReleaseLocal(context.Background(), svc.Client(), tc.s, tc.previous, tc.label, func() { timerOff = true })
			if got.Error != tc.want.Error || got.Released != tc.want.Released || !reflect.DeepEqual(got.UsedBy, tc.want.UsedBy) {
				t.Fatalf("outcome %+v, want %+v", got, tc.want)
			}
			if len(*bodies) != tc.wantCalls {
				t.Fatalf("service calls %v, want %d", *bodies, tc.wantCalls)
			}
			path := EnvPath
			if tc.previous {
				path = PrevPath()
			}
			if tc.wantCalls == 1 && !strings.Contains((*bodies)[0], `"token":"tok-`) {
				t.Errorf("release call %q", (*bodies)[0])
			}
			_, err := os.Stat(path)
			if gone := os.IsNotExist(err); gone != tc.wantGone {
				t.Errorf("credential gone=%v, want %v", gone, tc.wantGone)
			}
			if timerOff != tc.timerOff {
				t.Errorf("timer disabled=%v, want %v", timerOff, tc.timerOff)
			}
			b, _ := json.Marshal(got)
			if strings.Contains(string(b), "tok-") {
				t.Fatalf("outcome carries the token: %s", b)
			}
		})
	}
}

func TestReleaseLocal_NoCredential(t *testing.T) {
	withCredFiles(t, "https://x", "", "")
	if got := ReleaseLocal(context.Background(), http.DefaultClient, &models.ServerSettings{}, false, "", nil); got.Error != OutcomeNone {
		t.Fatalf("outcome %+v", got)
	}
}

// A mail hostname or preview base still under the free name counts as in use,
// even when the panel hostname moved away (a mail switchover in progress).
func TestInUse(t *testing.T) {
	mail := "mail.203-0-113-7.jabalihosted.com"
	for _, tc := range []struct {
		name string
		s    *models.ServerSettings
		want []string
	}{
		{"nothing", &models.ServerSettings{Hostname: "panel.example.com"}, nil},
		{"applied mail hostname", &models.ServerSettings{Hostname: "panel.example.com", MailHostname: &mail}, []string{"mail hostname"}},
		{"preview base", &models.ServerSettings{Hostname: "panel.example.com", PreviewBase: "p.203-0-113-7.jabalihosted.com"}, []string{"preview URLs"}},
		{"nameserver under it", &models.ServerSettings{Hostname: "panel.example.com", NS2Name: "ns2.203-0-113-7.jabalihosted.com"}, []string{"nameservers"}},
		{"another free name is not under it", &models.ServerSettings{Hostname: "x203-0-113-7.jabalihosted.com"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := InUse(tc.s, "203-0-113-7.jabalihosted.com"); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("InUse %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStatusOf(t *testing.T) {
	held := func(label string) *Held { return &Held{Label: label, FQDN: label + ".jabalihosted.com"} }
	for _, tc := range []struct {
		name          string
		h             HeldState
		s             *models.ServerSettings
		inUse, moved  bool
		wantLabelIPv4 string
		wantPrev      string
	}{
		{"none", HeldState{}, &models.ServerSettings{Hostname: "panel.example.com"}, false, false, "", ""},
		{"in use, same address", HeldState{Current: held("182-54-236-125")}, &models.ServerSettings{Hostname: "182-54-236-125.jabalihosted.com", PublicIPv4: "182.54.236.125"}, true, false, "182.54.236.125", ""},
		{"in use, moved", HeldState{Current: held("182-54-236-125")}, &models.ServerSettings{Hostname: "182-54-236-125.jabalihosted.com", PublicIPv4: "182.54.236.148"}, true, true, "182.54.236.125", ""},
		{"collision suffix, same address", HeldState{Current: held("182-54-236-125-b")}, &models.ServerSettings{Hostname: "x.example", PublicIPv4: "182.54.236.125"}, false, false, "182.54.236.125", ""},
		{"no public IPv4 known", HeldState{Current: held("182-54-236-125")}, &models.ServerSettings{Hostname: "x.example"}, false, false, "182.54.236.125", ""},
		{"previous pending", HeldState{Current: held("182-54-236-148"), Previous: held("182-54-236-125")}, &models.ServerSettings{Hostname: "182-54-236-148.jabalihosted.com", PublicIPv4: "182.54.236.148"}, true, false, "182.54.236.148", "182-54-236-125.jabalihosted.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := StatusOf(tc.h, tc.s)
			prev := ""
			if st.Previous != nil {
				prev = st.Previous.FQDN
			}
			if st.Registered != (tc.h.Current != nil) || st.InUse != tc.inUse || st.IPMoved != tc.moved || st.LabelIPv4 != tc.wantLabelIPv4 || prev != tc.wantPrev {
				t.Fatalf("status %+v", st)
			}
		})
	}
}
