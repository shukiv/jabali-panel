package cpanel

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type dbNameCollisionAgent struct {
	users          *engineAgent
	collisionName  string
	createFailures []string
	restored       []string
	dropped        []string
}

func (a *dbNameCollisionAgent) Call(ctx context.Context, command string, params any) (json.RawMessage, error) {
	p, _ := params.(map[string]any)
	name, _ := p["db_name"].(string)
	switch command {
	case "db.create":
		if name == a.collisionName {
			a.createFailures = append(a.createFailures, name)
			return nil, errors.New("database already exists")
		}
	case "db.restore":
		a.restored = append(a.restored, name)
	case "db.drop":
		a.dropped = append(a.dropped, name)
	}
	return a.users.Call(ctx, command, params)
}

func TestImportDatabases_NameCollisionSkipsOnlyCollidingDump(t *testing.T) {
	dir, dumps := writeDumps(t, "vmin_x_app.sql", "vmin_blog.sql")
	agent := &dbNameCollisionAgent{
		users:         &engineAgent{accounts: map[string]string{}},
		collisionName: "alice_x_app",
	}
	res, err := ImportDatabases(context.Background(), gh723DBRepo{}, &ownerRows{}, &grantRows{}, agent,
		&ParsedTarball{ExtractDir: dir, SourceUser: "vmin", MySQLDumps: dumps}, ownerAlice, "alice", false)
	if err != nil {
		t.Fatalf("ImportDatabases: %v", err)
	}
	if len(agent.createFailures) != 1 || agent.createFailures[0] != "alice_x_app" {
		t.Fatalf("db.create failures = %v, want only alice_x_app", agent.createFailures)
	}
	if len(agent.restored) != 1 || agent.restored[0] != "alice_blog" {
		t.Fatalf("db.restore calls = %v, want only alice_blog", agent.restored)
	}
	for _, name := range agent.dropped {
		if name == "alice_x_app" {
			t.Fatalf("db.drop called for colliding database %q", name)
		}
	}
	if res.Created != 1 {
		t.Fatalf("Created = %d, want 1; skipped=%v", res.Created, res.Skipped)
	}
	if !skippedHas(res, "alice_x_app: db.create failed:") {
		t.Fatalf("collision was not reported in Skipped: %v", res.Skipped)
	}
}
