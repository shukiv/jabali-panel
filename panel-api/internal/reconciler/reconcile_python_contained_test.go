package reconciler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

type countingAgent struct{ calls int }

func (a *countingAgent) Call(ctx context.Context, m string, p interface{}) (json.RawMessage, error) {
	a.calls++
	return notActiveAgent{}.Call(ctx, m, p)
}

// A contained app is never applied: an apply enables the unit and may start
// it. The containment starts the app again when it is lifted.
func TestReconcileOnePythonApp_SkipsContainStoppedApp(t *testing.T) {
	uname := "tenant"
	port := 8123
	for _, contained := range []bool{true, false} {
		ag := &countingAgent{}
		r := &Reconciler{
			agent:      ag,
			pythonApps: &statusCaptureRepo{},
			users:      notActiveUsers{u: &models.User{ID: "01USER", Username: &uname}},
			log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		app := &models.PythonApp{
			ID: "01APP", UserID: "01USER", AppRoot: "/home/tenant/app", PythonVersion: "3.12",
			AppType: "wsgi", Entrypoint: "wsgi:app", LoopbackPort: &port, ContainStopped: contained,
		}
		r.reconcileOnePythonApp(context.Background(), app)
		if contained && ag.calls != 0 {
			t.Fatalf("a contain-stopped app must not be applied: %d agent calls", ag.calls)
		}
		if !contained && ag.calls == 0 {
			t.Fatal("control: an ordinary app must be applied")
		}
	}
}
