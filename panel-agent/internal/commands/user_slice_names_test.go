package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/cronvalidate"
)

const dashSlice = `jabali-user-a\x2db.slice`

func TestSliceNames_DashedUsername(t *testing.T) {
	cron := buildCronServiceContent("job1", "J", []*cronvalidate.Command{{Argv: []string{"wp", "cron", "event", "list"}}}, "a-b", nil, "a-b")
	if !strings.Contains(cron, "Slice="+dashSlice+"\n") {
		t.Errorf("cron unit lacks Slice=%s:\n%s", dashSlice, cron)
	}
	app := renderAppUnit(appUnitSpec{Runtime: "Node.js", AppID: "x", Username: "a-b", AppRoot: "/r", EnvPath: "/e", Start: "/s"})
	if !strings.Contains(app, "Slice="+dashSlice+"\n") {
		t.Errorf("app unit lacks Slice=%s:\n%s", dashSlice, app)
	}
	if got := buildFPMDropinContent("a-b"); !strings.Contains(got, "Slice="+dashSlice+"\n") {
		t.Errorf("FPM drop-in lacks Slice=%s:\n%s", dashSlice, got)
	}
	if got, want := SlicePathFor("a-b"), "jabali.slice/jabali-user.slice/"+dashSlice; got != want {
		t.Errorf("SlicePathFor = %q, want %q", got, want)
	}
}

func TestUserLimitsApply_DashedUsernameDropinDir(t *testing.T) {
	root := setupTempSystemdRoot(t)
	stubKillProcess(t)
	stubRunCmd(t)
	params, _ := json.Marshal(userLimitsApplyParams{Username: "a-b", CPUQuotaPercent: 100, MemoryLimitMB: 512, MaxTasks: 100})
	if _, err := userLimitsApplyHandler(context.Background(), params); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, dashSlice+".d", "limits.conf")); err != nil {
		t.Fatalf("drop-in not in the escaped dir: %v", err)
	}
}

func TestValidateTenantCompose_CgroupParentNames(t *testing.T) {
	mk := func(cg string) []byte {
		return cfg(`"memos":{"cap_drop":["ALL"],"security_opt":["no-new-privileges:true"],"cgroup_parent":` + mustJSONString(cg) + `,"volumes":[{"type":"bind","source":"` + root + `/data","target":"/data"}]}`)
	}
	if err := validateTenantCompose(mk(dashSlice), nil, root, ""); err != nil {
		t.Errorf("escaped dash name rejected: %v", err)
	}
	for _, bad := range []string{"jabali-user-a-b.slice", "jabali-user-a/b.slice", "foo.slice"} {
		if err := validateTenantCompose(mk(bad), nil, root, ""); err == nil {
			t.Errorf("cgroup_parent %q accepted", bad)
		}
	}
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
