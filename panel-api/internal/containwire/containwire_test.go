package containwire

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"testing"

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

type recAgent struct{ calls *[]string }

func (a recAgent) Call(_ context.Context, cmd string, _ any) (json.RawMessage, error) {
	*a.calls = append(*a.calls, cmd)
	return json.RawMessage(`{}`), nil
}

func fullInputs(calls *[]string) Inputs {
	return Inputs{
		Containments:   fakeContainments{},
		EgressPolicies: fakeEgress{},
		Users:          fakeUsers{},
		Domains:        fakeDomains{},
		PythonApps:     fakePython{},
		DockerApps:     fakeDocker{},
		CronJobs:       fakeCron{},
		Agent:          recAgent{calls},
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

func TestBuildRejectsEachNilInput(t *testing.T) {
	typ := reflect.TypeFor[Inputs]()
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		t.Run(name, func(t *testing.T) {
			in := fullInputs(new([]string))
			reflect.ValueOf(&in).Elem().Field(i).SetZero()
			if _, err := Build(in); err == nil {
				t.Fatalf("Build with nil %s returned no error", name)
			}
		})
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
