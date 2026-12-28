package commands

import (
	"context"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

// A suspension can land between the panel's account_suspended read and the
// agent's run. user.suspend puts the account in the deny group first, so the
// handler checks that group before either run path.

func fakeDenyGroup(t *testing.T, member bool, aerr *agentwire.AgentError) *int {
	t.Helper()
	calls := new(int)
	prev := cronDenyGroupMember
	cronDenyGroupMember = func(context.Context, string) (bool, *agentwire.AgentError) {
		*calls++
		return member, aerr
	}
	t.Cleanup(func() { cronDenyGroupMember = prev })
	return calls
}

func wantRunNowRefusal(t *testing.T, err error, code string) {
	t.Helper()
	ae, ok := err.(*agentwire.AgentError)
	if !ok || ae.Code != code {
		t.Fatalf("want agent error %v, got %v", code, err)
	}
}

func TestCronRunNow_DenyGroupMemberWithUnitIsRefused(t *testing.T) {
	fakeDenyGroup(t, true, nil)
	f := &cronExecFake{showBefore: "LoadState=loaded\nActiveState=inactive"}
	f.install(t)
	_, err := runNowAs(t, context.Background(), nil)
	wantRunNowRefusal(t, err, agentwire.CodeFailedPrecondition)
	if f.ran("systemctl", "start") || f.ran("runuser", "") {
		t.Fatalf("nothing may run for a suspended account, calls %q", f.calls)
	}
}

func TestCronRunNow_DenyGroupMemberWithoutUnitIsRefused(t *testing.T) {
	fakeDenyGroup(t, true, nil)
	f := &cronExecFake{showBefore: "LoadState=not-found\nActiveState=inactive"}
	f.install(t)
	_, err := runNowAs(t, context.Background(), nil)
	wantRunNowRefusal(t, err, agentwire.CodeFailedPrecondition)
	if f.ran("runuser", "") {
		t.Fatalf("runuser must not be built, calls %q", f.calls)
	}
}

func TestCronRunNow_NotInDenyGroupRunsAsBefore(t *testing.T) {
	fakeDenyGroup(t, false, nil)
	f := &cronExecFake{showBefore: "LoadState=loaded\nActiveState=inactive"}
	f.install(t)
	if _, err := runNowAs(t, context.Background(), nil); err != nil {
		t.Fatalf("unit path: %v", err)
	}
	if !f.ran("systemctl", "start") {
		t.Fatalf("unit not started, calls %q", f.calls)
	}

	f2 := &cronExecFake{showBefore: "LoadState=not-found\nActiveState=inactive"}
	f2.install(t)
	if _, err := runNowAs(t, context.Background(), nil); err != nil {
		t.Fatalf("runuser path: %v", err)
	}
	if !f2.ran("runuser", "") {
		t.Fatalf("runuser not used, calls %q", f2.calls)
	}
}

func TestCronRunNow_DenyGroupLookupErrorFailsClosed(t *testing.T) {
	fakeDenyGroup(t, false, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: "boom"})
	f := &cronExecFake{showBefore: "LoadState=loaded\nActiveState=inactive"}
	f.install(t)
	_, err := runNowAs(t, context.Background(), nil)
	wantRunNowRefusal(t, err, agentwire.CodeInternal)
	if f.ran("systemctl", "start") || f.ran("runuser", "") {
		t.Fatalf("nothing may run when membership is unknown, calls %q", f.calls)
	}
}

func TestCronRunNow_RootJobSkipsDenyGroupCheck(t *testing.T) {
	calls := fakeDenyGroup(t, true, nil)
	f := &cronExecFake{showBefore: "LoadState=loaded\nActiveState=inactive"}
	f.install(t)
	_, err := cronRunNowHandler(context.Background(), []byte(`{"user_id":"u1","username":"root","job_id":"`+runNowTestJobID+`","command":"/usr/bin/true","run_as_root":true,"account_suspended":false}`))
	if ae, ok := err.(*agentwire.AgentError); ok && ae.Code == agentwire.CodeFailedPrecondition {
		t.Fatalf("root job refused: %v", err)
	}
	if *calls != 0 {
		t.Fatalf("deny group consulted %d times for a root job", *calls)
	}
}
