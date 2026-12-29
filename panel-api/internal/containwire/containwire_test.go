package containwire

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dockerapp"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type fakeContainments struct {
	repository.AccountContainmentRepository
}
type fakeEgress struct{}
type fakeUsers struct{ repository.UserRepository }
type fakeDomains struct{ repository.DomainRepository }
type fakePython struct{ repository.PythonAppRepository }
type fakeDocker struct{ repository.DockerAppRepository }

func (fakeEgress) EnsureDefault(context.Context, string, string) error { return nil }

type fakeCron struct{ repository.CronJobRepository }

func (fakeCron) ListByUserID(context.Context, string) ([]*models.CronJob, error) {
	return []*models.CronJob{}, nil
}

type recAgent struct {
	calls  *[]string
	params *[]any // optional: the params of each call, in order
}

func (a recAgent) Call(_ context.Context, cmd string, p any) (json.RawMessage, error) {
	*a.calls = append(*a.calls, cmd)
	if a.params != nil {
		*a.params = append(*a.params, p)
	}
	return json.RawMessage(`{}`), nil
}

type fakePackages struct{}

func (fakePackages) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return nil, repository.ErrNotFound
}

// fakeWorkers lists a fixed set of rows; nothing else is called by a hold.
type fakeWorkers struct {
	repository.BackgroundWorkerRepository
	rows []*models.BackgroundWorker
}

func (f fakeWorkers) ListByUserID(context.Context, string) ([]*models.BackgroundWorker, error) {
	return f.rows, nil
}
func (fakeWorkers) SetLastError(context.Context, string, *string) error { return nil }

func fullInputs(calls *[]string) Inputs {
	return Inputs{
		Containments:   fakeContainments{},
		EgressPolicies: fakeEgress{},
		Users:          fakeUsers{},
		Domains:        fakeDomains{},
		PythonApps:     fakePython{},
		DockerApps:     fakeDocker{},
		CronJobs:       fakeCron{},
		Workers:        fakeWorkers{},
		Packages:       fakePackages{},
		Agent:          recAgent{calls: calls},
		Catalog:        &dockerapp.Catalog{},
		Apply:          func(context.Context) []string { return nil },
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// Every Deps field must be set: a field added to containops.Deps later fails
// here until Build fills it. There is no exemption list.
func TestBuildFillsEveryDepsField(t *testing.T) {
	d, err := Build(fullInputs(new([]string)))
	if err != nil {
		t.Fatal(err)
	}
	v := reflect.ValueOf(d)
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.Func, reflect.Interface, reflect.Ptr, reflect.Map:
			if f.IsNil() {
				t.Errorf("Deps.%s is nil", v.Type().Field(i).Name)
			}
		}
	}
	if got := UnsetFields(d); len(got) != 0 {
		t.Errorf("UnsetFields = %v", got)
	}
}

// Every input but SSOKey is required; SSOKey is the one exemption, so a
// panel without an SSO key still contains accounts.
func TestBuildRejectsEachNilInputExceptSSOKey(t *testing.T) {
	typ := reflect.TypeFor[Inputs]()
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		t.Run(name, func(t *testing.T) {
			in := fullInputs(new([]string))
			reflect.ValueOf(&in).Elem().Field(i).SetZero()
			d, err := Build(in)
			if name == "SSOKey" {
				if err != nil {
					t.Fatalf("Build with nil SSOKey failed: %v", err)
				}
				if got := UnsetFields(d); len(got) != 0 {
					t.Fatalf("UnsetFields = %v", got)
				}
				return
			}
			if err == nil {
				t.Fatalf("Build with nil %s returned no error", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Fatalf("error %q does not name %s", err, name)
			}
		})
	}
}

// A typed nil in an interface input is nil too.
func TestBuildRejectsTypedNilWorkersAndPackages(t *testing.T) {
	var pk *fakePtrPackages
	in := fullInputs(new([]string))
	in.Packages = pk
	if _, err := Build(in); err == nil || !strings.Contains(err.Error(), "Packages") {
		t.Fatalf("typed-nil Packages: err = %v", err)
	}
}

type fakePtrPackages struct{ fakePackages }

// The worker hold must reach the agent: one worker.apply with enabled=false
// per row of the account.
func TestBuiltWorkerHoldReachesTheAgent(t *testing.T) {
	var calls []string
	var params []any
	in := fullInputs(&calls)
	in.Agent = recAgent{calls: &calls, params: &params}
	in.Workers = fakeWorkers{rows: []*models.BackgroundWorker{
		{ID: "w1", UserID: "u1", Argv: []string{"/bin/true"}, Workdir: "/home/alice", Restart: "always", Enabled: true},
		{ID: "w2", UserID: "u1", Argv: []string{"/bin/true"}, Workdir: "/home/alice", Restart: "always", Enabled: true},
	}}
	d, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if w := d.HoldWorkers(context.Background(), "u1", "alice"); len(w) != 0 {
		t.Fatalf("warnings: %v", w)
	}
	// One worker.hold_all for the account, then one apply per row.
	if len(calls) != 3 || len(params) != 3 {
		t.Fatalf("agent calls = %v", calls)
	}
	if h, ok := params[0].(agentwire.WorkerUserParams); calls[0] != "worker.hold_all" || !ok || h.Username != "alice" {
		t.Errorf("call 0 = %s %+v, want worker.hold_all for alice", calls[0], params[0])
	}
	for i, c := range calls[1:] {
		i++
		p, ok := params[i].(agentwire.WorkerApplyParams)
		if c != "worker.apply" || !ok || p.Enabled {
			t.Errorf("call %d = %s %+v, want worker.apply with enabled=false", i, c, params[i])
		}
	}
}

// A nil *agent.Client held in the interface is a nil input too.
func TestBuildRejectsTypedNilAgent(t *testing.T) {
	in := fullInputs(new([]string))
	var c *agent.Client
	in.Agent = c
	if _, err := Build(in); err == nil {
		t.Fatal("Build accepted a typed-nil agent")
	}
}

// The cron hold must reach the agent: without Agent in suspendops.Deps it
// would only warn "cron_hold_skipped".
func TestBuiltCronHoldReachesTheAgent(t *testing.T) {
	var calls []string
	d, err := Build(fullInputs(&calls))
	if err != nil {
		t.Fatal(err)
	}
	if w := d.HoldCron(context.Background(), "u1", "alice"); len(w) != 0 {
		t.Fatalf("warnings: %v", w)
	}
	if len(calls) == 0 || calls[0] != "cron.stop_runs" {
		t.Fatalf("agent calls = %v, want cron.stop_runs first", calls)
	}
}
