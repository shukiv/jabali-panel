package dbops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

// rotAgent records every call with its params. db.processlist answers with the
// configured open sessions; failOn makes one verb fail.
type rotAgent struct {
	calls     []string
	params    map[string][]map[string]any
	sessions  []map[string]string
	failOn    string
	killOrder []string
	// failKillIDs makes db.kill fail for these ids only.
	failKillIDs map[string]bool
	// relist, when set, answers every db.processlist after the first.
	relist []map[string]string
	// failListCall (1-based) makes that db.processlist call fail.
	failListCall int
	listCalls    int
}

func (a *rotAgent) Call(_ context.Context, command string, params any) (json.RawMessage, error) {
	a.calls = append(a.calls, command)
	if a.params == nil {
		a.params = map[string][]map[string]any{}
	}
	if m, ok := params.(map[string]any); ok {
		a.params[command] = append(a.params[command], m)
	}
	if command == a.failOn {
		return nil, errors.New(command + " boom")
	}
	if command == "db.processlist" {
		a.listCalls++
		if a.listCalls == a.failListCall {
			return nil, errors.New("db.processlist relist boom")
		}
		if a.listCalls > 1 && a.relist != nil {
			return json.Marshal(map[string]any{"processes": a.relist})
		}
		return json.Marshal(map[string]any{"processes": a.sessions})
	}
	if command == "db.kill" {
		id := fmt.Sprint(params.(map[string]any)["id"])
		a.killOrder = append(a.killOrder, id)
		if a.failKillIDs[id] {
			return nil, errors.New("kill failed")
		}
	}
	return json.RawMessage(`{}`), nil
}

// twoUserFixture: alice_blog with two exclusive users, moved to bob.
func twoUserFixture() (*caFixture, *rotAgent) {
	f := newCAFixture()
	f.dus.byID["du2"] = &models.DatabaseUser{ID: "du2", UserID: "alice", Username: "alice_ro", Engine: "mariadb"}
	g2 := models.DatabaseUserGrant{ID: "g2", DatabaseID: "db1", DatabaseUserID: "du2", GrantLevel: "ro", Privileges: "SELECT"}
	f.grants.byDB["db1"] = append(f.grants.byDB["db1"], g2)
	f.grants.byUser["du2"] = []models.DatabaseUserGrant{g2}
	ag := &rotAgent{}
	f.deps.Agent = ag
	return f, ag
}

// rotatedFromJSON reads rotated_passwords off the result's JSON form, so the
// test pins the wire shape the CLI --json and REST callers both see.
func rotatedFromJSON(t *testing.T, res *ReassignResult) []map[string]string {
	t.Helper()
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Rotated []map[string]string `json:"RotatedPasswords"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.Rotated == nil {
		var alt struct {
			Rotated []map[string]string `json:"rotated_passwords"`
		}
		_ = json.Unmarshal(raw, &alt)
		out.Rotated = alt.Rotated
	}
	return out.Rotated
}

func TestReassign_RotatesPasswordOfEveryMovedUser(t *testing.T) {
	f, ag := twoUserFixture()
	res, err := ReassignDatabaseOwner(context.Background(), f.deps, ReassignInput{DatabaseID: "db1", NewOwnerID: "bob"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	rot := ag.params["db_user.rotate_password"]
	if len(rot) != 2 {
		t.Fatalf("rotate_password calls = %d, want 2 (calls=%v)", len(rot), ag.calls)
	}
	pw := map[string]string{}
	for _, p := range rot {
		pw[fmt.Sprint(p["db_user_name"])] = fmt.Sprint(p["new_password"])
	}
	if pw["bob_web"] == "" || pw["bob_ro"] == "" {
		t.Fatalf("rotate must target the NEW names, got %v", pw)
	}
	if pw["bob_web"] == pw["bob_ro"] {
		t.Errorf("both users got the same password")
	}
	if len(f.dus.hashes) != 2 || f.dus.hashes["du1"] == "" || f.dus.hashes["du2"] == "" {
		t.Errorf("hashes stored = %v, want both rows", f.dus.hashes)
	}
	for id, h := range f.dus.hashes {
		for _, p := range pw {
			if strings.Contains(h, p) {
				t.Errorf("row %s stores the plaintext password", id)
			}
		}
	}
	got := rotatedFromJSON(t, res)
	if len(got) != 2 {
		t.Fatalf("result carries %d rotated passwords, want 2", len(got))
	}
	for _, g := range got {
		if g["password"] != pw[g["db_user_name"]] {
			t.Errorf("result password for %s does not match the one sent to the agent", g["db_user_name"])
		}
	}
}

func TestReassign_RotateFailureIsAFailureNotSuccess(t *testing.T) {
	f, ag := twoUserFixture()
	ag.failOn = "db_user.rotate_password"
	res, err := ReassignDatabaseOwner(context.Background(), f.deps, ReassignInput{DatabaseID: "db1", NewOwnerID: "bob"})
	if err == nil || !errors.Is(err, ErrAgentFailed) {
		t.Fatalf("want ErrAgentFailed, got res=%v err=%v", res, err)
	}
	if f.dbs.newOwner != "" || len(f.dus.reowned) != 0 {
		t.Errorf("rows were repointed despite the failed rotate: db=%q users=%v", f.dbs.newOwner, f.dus.reowned)
	}
}

func TestReassign_HashStoreFailureIsAFailure(t *testing.T) {
	f, _ := twoUserFixture()
	f.dus.hashErr = errors.New("db down")
	_, err := ReassignDatabaseOwner(context.Background(), f.deps, ReassignInput{DatabaseID: "db1", NewOwnerID: "bob"})
	if err == nil || !errors.Is(err, ErrInternal) {
		t.Fatalf("want ErrInternal, got %v", err)
	}
}

func TestReassign_KillsOpenSessionsOfEachMovedUserAfterItsRotate(t *testing.T) {
	f, ag := twoUserFixture()
	ag.sessions = []map[string]string{
		{"id": "11", "user": "alice_web"}, // opened before the rename: still listed under the old name
		{"id": "12", "user": "bob_ro"},
		{"id": "13", "user": "unrelated"},
	}
	if _, err := ReassignDatabaseOwner(context.Background(), f.deps, ReassignInput{DatabaseID: "db1", NewOwnerID: "bob"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Join(ag.killOrder, ",") != "11,12" {
		t.Errorf("killed %v, want [11 12]", ag.killOrder)
	}
	// Each kill comes after the rotate of the user it belongs to.
	firstRotate, firstKill := -1, -1
	for i, c := range ag.calls {
		if c == "db_user.rotate_password" && firstRotate < 0 {
			firstRotate = i
		}
		if c == "db.kill" && firstKill < 0 {
			firstKill = i
		}
	}
	if firstKill < firstRotate {
		t.Errorf("a session was killed before its user's password was rotated: %v", ag.calls)
	}
}

func TestReassign_KillFailureIsReportedLikeOtherStepFailures(t *testing.T) {
	f, ag := twoUserFixture()
	ag.sessions = []map[string]string{{"id": "11", "user": "bob_web"}}
	ag.failOn = "db.kill"
	_, err := ReassignDatabaseOwner(context.Background(), f.deps, ReassignInput{DatabaseID: "db1", NewOwnerID: "bob"})
	if err == nil || !errors.Is(err, ErrAgentFailed) {
		t.Fatalf("want ErrAgentFailed, got %v", err)
	}
	if f.dbs.newOwner != "" {
		t.Errorf("rows were repointed despite the failed kill")
	}
}

// A connection that ended on its own between the list and the kill is not a
// failure: after the re-list it is gone.
func TestReassign_KillRaceSessionAlreadyGoneSucceeds(t *testing.T) {
	f, ag := twoUserFixture()
	ag.sessions = []map[string]string{{"id": "7", "user": "bob_web"}}
	ag.failKillIDs = map[string]bool{"7": true}
	ag.relist = []map[string]string{}
	res, err := ReassignDatabaseOwner(context.Background(), f.deps, ReassignInput{DatabaseID: "db1", NewOwnerID: "bob"})
	if err != nil {
		t.Fatalf("a session that ended on its own must not fail the move: %v", err)
	}
	if got := rotatedFromJSON(t, res); len(got) != 2 {
		t.Errorf("rotated passwords = %d, want 2", len(got))
	}
}

func TestReassign_KillFailsAndSessionStillListedFails(t *testing.T) {
	f, ag := twoUserFixture()
	ag.sessions = []map[string]string{{"id": "7", "user": "bob_web"}}
	ag.failKillIDs = map[string]bool{"7": true}
	ag.relist = []map[string]string{{"id": "7", "user": "bob_web"}}
	_, err := ReassignDatabaseOwner(context.Background(), f.deps, ReassignInput{DatabaseID: "db1", NewOwnerID: "bob"})
	if err == nil || !errors.Is(err, ErrAgentFailed) {
		t.Fatalf("want ErrAgentFailed, got %v", err)
	}
	if !strings.Contains(err.Error(), "kill process 7") {
		t.Errorf("error should name the process: %v", err)
	}
	if ag.listCalls != 2 {
		t.Errorf("processlist calls = %d, want a re-list after the failed kill", ag.listCalls)
	}
}

func TestReassign_RelistFailureFails(t *testing.T) {
	f, ag := twoUserFixture()
	ag.sessions = []map[string]string{{"id": "7", "user": "bob_web"}}
	ag.failKillIDs = map[string]bool{"7": true}
	ag.failListCall = 2
	_, err := ReassignDatabaseOwner(context.Background(), f.deps, ReassignInput{DatabaseID: "db1", NewOwnerID: "bob"})
	if err == nil || !errors.Is(err, ErrAgentFailed) {
		t.Fatalf("want ErrAgentFailed, got %v", err)
	}
	if !strings.Contains(err.Error(), "list processes") {
		t.Errorf("the re-list error should be returned, got %v", err)
	}
}
