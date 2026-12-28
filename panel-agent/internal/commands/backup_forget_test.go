package commands

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/backup"
)

const (
	forgetJobA = "01HZZZZZZZZZZZZZZZZZZZZZZA"
	forgetJobB = "01HZZZZZZZZZZZZZZZZZZZZZZB"
	forgetUser = "01HZZZZZZZZZZZZZZZZZZZZZZV"
)

type forgetRunner struct {
	calls [][]string
	snaps string
}

func (r *forgetRunner) Run(_ context.Context, _ string, args []string, _ []string, _ io.Reader) ([]byte, []byte, error) {
	r.calls = append(r.calls, append([]string(nil), args...))
	if strings.Contains(" "+strings.Join(args, " ")+" ", " snapshots ") {
		return []byte(r.snaps), nil, nil
	}
	return []byte("ok"), nil, nil
}

func useForgetRunner(t *testing.T, r *forgetRunner) {
	t.Helper()
	old := forgetResticConfig
	forgetResticConfig = func(repo, creds, pw string, sftp *backupSFTPInputs) (backup.ResticConfig, error) {
		cfg, err := old(repo, creds, pw, sftp)
		cfg.Runner = r
		return cfg, err
	}
	t.Cleanup(func() { forgetResticConfig = old })
}

func forgetCall(t *testing.T, params map[string]any) (*backupForgetResponse, error) {
	t.Helper()
	raw, _ := json.Marshal(params)
	out, err := backupForgetHandler(context.Background(), raw)
	if err != nil {
		return nil, err
	}
	return out.(*backupForgetResponse), nil
}

func TestBackupForget_JobIDsOneSnapshotsCallThenOneForget(t *testing.T) {
	r := &forgetRunner{snaps: `[{"id":"s1"},{"id":"s2"}]`}
	useForgetRunner(t, r)
	resp, err := forgetCall(t, map[string]any{"job_ids": []string{forgetJobA, forgetJobB}, "user_id": forgetUser, "kind": "account_backup"})
	if err != nil {
		t.Fatalf("forget: %v", err)
	}
	if len(r.calls) != 2 {
		t.Fatalf("want 1 snapshots + 1 forget call, got %d: %v", len(r.calls), r.calls)
	}
	snap := strings.Join(r.calls[0], " ")
	if !strings.Contains(snap, "--tag job-id="+forgetJobA) || !strings.Contains(snap, "--tag job-id="+forgetJobB) {
		t.Fatalf("snapshots must carry one --tag flag per job: %s", snap)
	}
	if got := strings.Join(r.calls[1], " "); !strings.Contains(got, " forget s1 s2") || !strings.Contains(got, "--prune") {
		t.Fatalf("forget call: %s", got)
	}
	if resp.Removed != 2 || len(resp.JobIDs) != 2 {
		t.Fatalf("response: %+v", resp)
	}
}

func TestBackupForget_LoneJobIDStillWorks(t *testing.T) {
	r := &forgetRunner{snaps: `[{"id":"s1"}]`}
	useForgetRunner(t, r)
	resp, err := forgetCall(t, map[string]any{"job_id": forgetJobA, "user_id": forgetUser, "kind": "account_backup"})
	if err != nil {
		t.Fatalf("forget: %v", err)
	}
	if resp.Removed != 1 || len(resp.JobIDs) != 1 || resp.JobIDs[0] != forgetJobA {
		t.Fatalf("response: %+v", resp)
	}
}

func TestBackupForget_NoSnapshotsIsSuccess(t *testing.T) {
	r := &forgetRunner{snaps: `null`}
	useForgetRunner(t, r)
	resp, err := forgetCall(t, map[string]any{"job_ids": []string{forgetJobA}, "user_id": forgetUser, "kind": "account_backup"})
	if err != nil || resp.Removed != 0 || len(r.calls) != 1 {
		t.Fatalf("resp=%+v err=%v calls=%v", resp, err, r.calls)
	}
}

func TestBackupForget_RejectsTooManyAndBadIDs(t *testing.T) {
	r := &forgetRunner{snaps: `[]`}
	useForgetRunner(t, r)
	many := make([]string, maxForgetJobIDs+1)
	for i := range many {
		many[i] = forgetJobA
	}
	for name, ids := range map[string][]string{"501 ids": many, "bad id": {forgetJobA, "not-a-ulid"}, "none": nil} {
		_, err := forgetCall(t, map[string]any{"job_ids": ids, "user_id": forgetUser, "kind": "account_backup"})
		ae, ok := err.(*agentwire.AgentError)
		if !ok || ae.Code != agentwire.CodeInvalidArgument {
			t.Fatalf("%s: want invalid argument, got %v", name, err)
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("restic must not run on invalid input: %v", r.calls)
	}
}

func TestBackupForget_UserIDIsEmptyOrAULID(t *testing.T) {
	r := &forgetRunner{snaps: `[]`}
	useForgetRunner(t, r)
	for _, bad := range []string{"not-a-ulid", forgetUser + "x", "../etc"} {
		_, err := forgetCall(t, map[string]any{"job_ids": []string{forgetJobA}, "user_id": bad, "kind": "account_backup"})
		ae, ok := err.(*agentwire.AgentError)
		if !ok || ae.Code != agentwire.CodeInvalidArgument {
			t.Fatalf("user_id %q: want invalid argument, got %v", bad, err)
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("restic must not run on invalid input: %v", r.calls)
	}
	for _, ok := range []string{"", forgetUser} {
		if _, err := forgetCall(t, map[string]any{"job_ids": []string{forgetJobA}, "user_id": ok, "kind": "account_backup"}); err != nil {
			t.Fatalf("user_id %q must be accepted: %v", ok, err)
		}
	}
}
