package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type fakeClientIPAgent struct {
	replies []string // one per call; the last repeats
	calls   int
	fail    bool
}

func (f *fakeClientIPAgent) Call(_ context.Context, method string, _ any) (json.RawMessage, error) {
	if method != "mail.client_ip.ensure" {
		return nil, nil
	}
	f.calls++
	if f.fail {
		return nil, errors.New("agent down")
	}
	i := f.calls - 1
	if i >= len(f.replies) {
		i = len(f.replies) - 1
	}
	return json.RawMessage(f.replies[i]), nil
}

func newClientIPReconciler(mail bool, a *fakeClientIPAgent) *Reconciler {
	return &Reconciler{agent: a, serverSettings: &fakeSettingsRepo{srv: &models.ServerSettings{MailEnabled: mail}},
		log: slog.New(slog.DiscardHandler)}
}

// Retried while Stalwart is down or a vhost still passes the client's header;
// once done, not sent again this process.
func TestReconcileStalwartClientIP_RetriesUntilDone(t *testing.T) {
	a := &fakeClientIPAgent{replies: []string{
		`{"skipped":true}`,
		`{"client_ip_source":"peer","changed":false,"unsafe":["/etc/nginx/sites-enabled/a-mail.conf"]}`,
		`{"client_ip_source":"xForwardedFor","changed":true}`,
	}}
	r := newClientIPReconciler(true, a)
	for i := 0; i < 5; i++ {
		r.reconcileStalwartClientIP(context.Background())
	}
	if a.calls != 3 || !r.clientIPConverged {
		t.Fatalf("calls = %d (want 3), converged = %v", a.calls, r.clientIPConverged)
	}
}

func TestReconcileStalwartClientIP_FailureRetries(t *testing.T) {
	a := &fakeClientIPAgent{fail: true, replies: []string{`{"client_ip_source":"xForwardedFor"}`}}
	r := newClientIPReconciler(true, a)
	r.reconcileStalwartClientIP(context.Background())
	a.fail = false
	r.reconcileStalwartClientIP(context.Background())
	r.reconcileStalwartClientIP(context.Background())
	if a.calls != 2 || !r.clientIPConverged {
		t.Fatalf("calls = %d (want 2), converged = %v", a.calls, r.clientIPConverged)
	}
}

func TestReconcileStalwartClientIP_NoMailNoCall(t *testing.T) {
	a := &fakeClientIPAgent{replies: []string{`{}`}}
	r := newClientIPReconciler(false, a)
	r.reconcileStalwartClientIP(context.Background())
	if a.calls != 0 {
		t.Fatalf("calls = %d on a server without mail", a.calls)
	}
}
