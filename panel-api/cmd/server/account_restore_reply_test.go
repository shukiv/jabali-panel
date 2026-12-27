package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/dbops"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const restoreReplyWithMeta = `{"user":{"id":"01U","username":"alice","is_admin":false},"metadata":{"schema_version":2},"applied":[]}`
const restoreReplyUserOnly = `{"user":{"id":"01U","username":"alice","email":"a@example.test","is_admin":false},"applied":[]}`

func runRestoreReply(t *testing.T, raw string, apply bool, ensureErr error) (metaCalls, userCalls int, out string) {
	t.Helper()
	var buf bytes.Buffer
	handleRestoreReply(&buf, json.RawMessage(raw), apply,
		func(json.RawMessage) { metaCalls++ },
		func(accountRestoreUserBlock) error { userCalls++; return ensureErr })
	return metaCalls, userCalls, buf.String()
}

// --apply=false is the staging-only smoke test: the agent still returns the
// metadata bundle, and the CLI must not reinstate it onto the live panel.
func TestHandleRestoreReply_ReconModeWritesNothing(t *testing.T) {
	for _, raw := range []string{restoreReplyWithMeta, restoreReplyUserOnly} {
		meta, user, out := runRestoreReply(t, raw, false, nil)
		if meta != 0 || user != 0 {
			t.Fatalf("recon mode reinstated panel state: metadata=%d user=%d", meta, user)
		}
		if !strings.Contains(out, "NOT reconstructed") {
			t.Fatalf("recon mode output does not say nothing was applied: %q", out)
		}
	}
}

func TestHandleRestoreReply_AppliedRestoreReinstates(t *testing.T) {
	if meta, user, _ := runRestoreReply(t, restoreReplyWithMeta, true, nil); meta != 1 || user != 0 {
		t.Fatalf("metadata bundle: metadata=%d user=%d, want 1/0", meta, user)
	}
	if meta, user, _ := runRestoreReply(t, restoreReplyUserOnly, true, nil); meta != 0 || user != 1 {
		t.Fatalf("no bundle: metadata=%d user=%d, want 0/1", meta, user)
	}
	_, _, out := runRestoreReply(t, restoreReplyUserOnly, true, errors.New("boom"))
	if !strings.Contains(out, "jabali user create --user-id 01U --username alice") {
		t.Fatalf("a failed user-row rebuild must print the manual command: %q", out)
	}
}

// GH #1993: after the CLI restores an account, the PostgreSQL databases the
// agent loaded get their users granted again, and the CLI prints what didn't
// work.
func TestRegrantRestoredPostgresCLI_GrantsTheLoadedDatabasesForTheAccount(t *testing.T) {
	prev := regrantRestoredPostgres
	t.Cleanup(func() { regrantRestoredPostgres = prev })
	var gotAccount string
	var gotNames []string
	regrantRestoredPostgres = func(_ context.Context, _ dbops.AgentCaller, _ repository.DatabaseRepository, _ repository.DatabaseUserGrantRepository, _ repository.DatabaseUserRepository, accountID string, names []string) ([]string, []string) {
		gotAccount, gotNames = accountID, names
		return []string{"db alice_pg (postgres): granting alice_u on it again failed: boom"}, []string{"db alice_bare (postgres): no database user is granted on it"}
	}
	var buf bytes.Buffer
	regrantRestoredPostgresCLI(context.Background(), &buf, nil,
		json.RawMessage(`{"restored_postgres_databases":["alice_pg","alice_bare"]}`), "01U")

	if gotAccount != "01U" || strings.Join(gotNames, ",") != "alice_pg,alice_bare" {
		t.Fatalf("regranted %v for %q, want both databases for 01U", gotNames, gotAccount)
	}
	if out := buf.String(); !strings.Contains(out, "WARNING: db alice_pg (postgres): granting alice_u") || !strings.Contains(out, "note: db alice_bare (postgres)") {
		t.Errorf("output %q should print the failure and the note", out)
	}

	gotNames = nil
	regrantRestoredPostgresCLI(context.Background(), &buf, nil, json.RawMessage(`{"applied":[]}`), "01U")
	if gotNames != nil {
		t.Errorf("a reply naming no PostgreSQL database regranted %v", gotNames)
	}
}

// The printed reply leaves out the account metadata: it holds the database
// users' password hashes and the domains' TLS private keys.
func TestRestoreReplyForPrint_LeavesOutTheMetadata(t *testing.T) {
	raw := json.RawMessage(`{"job_id":"01JJOB","staging_cleanup":"kept (recon mode)",` +
		`"metadata":{"databases":[{"users":[{"password_hash":"*SECRETHASH","native_password_hash":"*NATIVEHASH"}]}],` +
		`"ssl_certs":[{"key_pem":"-----BEGIN PRIVATE KEY-----"}]}}`)
	out := string(restoreReplyForPrint(raw))
	for _, leak := range []string{"SECRETHASH", "NATIVEHASH", "PRIVATE KEY", "password_hash", "key_pem"} {
		if strings.Contains(out, leak) {
			t.Fatalf("printed reply shows %q:\n%s", leak, out)
		}
	}
	for _, want := range []string{`"job_id": "01JJOB"`, "kept (recon mode)", "bytes, not shown"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printed reply lacks %q:\n%s", want, out)
		}
	}
	// A reply with no metadata prints as it is.
	if got := string(restoreReplyForPrint(json.RawMessage(`{"job_id":"01JJOB"}`))); !strings.Contains(got, `"job_id": "01JJOB"`) || strings.Contains(got, "not shown") {
		t.Fatalf("reply without metadata: %s", got)
	}
}

// A failed stage of a restore reply, such as a home copy stopped on the disk
// quota, is printed with its explanation; other stages are not.
func TestPrintFailedRestoreStages(t *testing.T) {
	var resp struct {
		Stages []restoreReplyStage `json:"stages"`
	}
	raw := `{"stages":[{"name":"db","status":"ok"},{"name":"home","status":"failed","error":"The restore stopped because the account reached its disk quota."}]}`
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printFailedRestoreStages(&buf, resp.Stages)
	if got, want := buf.String(), "  restore stage failed: home: The restore stopped because the account reached its disk quota.\n"; got != want {
		t.Errorf("printed %q, want %q", got, want)
	}
}

// `jabali backup account-restore` prints each failed stage to stderr, one
// line each, and fails; a restore with no failed stage succeeds and prints
// nothing there.
func TestFailedRestoreStages_FailTheCommand(t *testing.T) {
	var buf bytes.Buffer
	raw := `{"stages":[{"name":"db","status":"ok"},{"name":"home","status":"failed","error":"The restore stopped because the account reached its disk quota."},{"name":"mail","status":"failed","error":"maildir: no space"}]}`
	err := failedRestoreStages(&buf, json.RawMessage(raw))
	if err == nil || !strings.Contains(err.Error(), "2 stage(s) failed") {
		t.Errorf("err %v, want 2 failed stages", err)
	}
	want := "  restore stage failed: home: The restore stopped because the account reached its disk quota.\n" +
		"  restore stage failed: mail: maildir: no space\n"
	if buf.String() != want {
		t.Errorf("printed %q, want %q", buf.String(), want)
	}

	buf.Reset()
	if err := failedRestoreStages(&buf, json.RawMessage(`{"stages":[{"name":"home","status":"ok"}]}`)); err != nil || buf.Len() != 0 {
		t.Errorf("all stages ok: err %v, printed %q", err, buf.String())
	}
}
