package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/containops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

type stubContainments struct {
	row *models.AccountContainment
	err error
}

func (s stubContainments) Get(context.Context, string) (*models.AccountContainment, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.row == nil {
		return nil, repository.ErrNotFound
	}
	return s.row, nil
}

func withContainments(t *testing.T, g containops.ContainmentGetter) {
	t.Helper()
	old := cliContainments
	cliContainments = func() containops.ContainmentGetter { return g }
	t.Cleanup(func() { cliContainments = old })
}

func TestCLIDockerGuard(t *testing.T) {
	ctx := context.Background()
	uid := "u1"

	withContainments(t, stubContainments{row: &models.AccountContainment{UserID: uid, Docker: true}})
	err := cliDockerGuard(ctx, &uid)
	if err == nil || err.Error() != containops.AccountContainedDetail {
		t.Fatalf("want the account_contained detail, got %v", err)
	}
	if err := cliDockerGuard(ctx, nil); err != nil {
		t.Fatalf("an admin app (no owner) must pass: %v", err)
	}

	withContainments(t, stubContainments{err: errors.New("db down")})
	if err := cliDockerGuard(ctx, &uid); err == nil || !errors.Is(err, containops.ErrContainmentUnreadable) || err.Error() == containops.AccountContainedDetail {
		t.Fatalf("a containment read error must refuse as unreadable, never as contained, got %v", err)
	}

	withContainments(t, stubContainments{})
	if err := cliDockerGuard(ctx, &uid); err != nil {
		t.Fatalf("not contained must pass: %v", err)
	}
}

// The production reader is built on the shared DB, never nil.
func TestCLIContainmentReaderIsWired(t *testing.T) {
	if cliContainments() == nil {
		t.Fatal("cliContainments builds no reader")
	}
	if cliDockerEditConfig(nil).Containments == nil {
		t.Fatal("cliDockerEditConfig (edit / ports / domain) has no containment reader")
	}
}

// cmd/server has no DB/agent fixture (see docker_app_lifecycle_gate_test.go),
// so pin that every CLI bring-up door runs the guard BEFORE its agent call.
func TestCLIBringUpDoorsRunTheContainmentGuard(t *testing.T) {
	doors := []struct{ file, start, guard, call string }{
		{"docker_app_cmd.go", "func newDockerAppLifecycleCmd(", "cliDockerGuard(ctx, app.UserID)", `sharedAgent.Call(ctx, "docker_app."+verb, params)`},
		{"docker_app_cmd.go", "func newDockerAppUpdateCmd(", "cliDockerGuard(ctx, app.UserID)", `sharedAgent.Call(ctx, "docker_app.update", updateParams)`},
		{"docker_app_parity_cmd.go", "func applyDockerEnvWithBase(", "cliDockerGuard(ctx, app.UserID)", `sharedAgent.Call(ctx, "docker_app.update", params)`},
		{"docker_app_parity_cmd.go", "func newDockerAppRestoreCmd(", "cliDockerGuard(ctx, app.UserID)", `sharedAgent.Call(ctx, "docker_app.restore", params)`},
		{"docker_app_tenant_cmd.go", "func runTenantDockerInstall(", "cliDockerGuard(ctx, &user.ID)", `sharedAgent.Call(ctx, "docker_app.install"`},
	}
	for _, d := range doors {
		b, err := os.ReadFile(d.file)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		i := strings.Index(src, d.start)
		if i < 0 {
			t.Fatalf("%s: %s not found", d.file, d.start)
		}
		body := src[i:]
		if end := strings.Index(body[1:], "\nfunc "); end > 0 {
			body = body[:end+1]
		}
		g, c := strings.Index(body, d.guard), strings.Index(body, d.call)
		if g < 0 || c < 0 || g > c {
			t.Errorf("%s %s: the containment guard must run before the agent call (guard@%d call@%d)", d.file, d.start, g, c)
		}
	}
}
