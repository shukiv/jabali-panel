package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

const dbCleanULID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

// dbCleanCerts answers FindByDomainID with one certificate status, "" for
// no certificate record.
type dbCleanCerts struct {
	repository.SSLCertificateRepository
	status string
}

func (f dbCleanCerts) FindByDomainID(context.Context, string) (*models.SSLCertificate, error) {
	if f.status == "" {
		return nil, repository.ErrNotFound
	}
	return &models.SSLCertificate{Status: f.status}, nil
}

// The address the agent is told to set is built from the panel's record:
// https when the domain has an active certificate, the host, the subdirectory.
func TestAppDBClean_PlanParamsFromPanelRecord(t *testing.T) {
	// uncertain: the certificate state sent when the scheme is not known.
	for mode, c := range map[string]struct{ sslMode, certStatus, wantURL, uncertain string }{
		"issued":              {"le", models.SSLStatusIssued, "https://www.example.com/blog", ""},
		"self-signed":         {"self", models.SSLStatusSelfSigned, "https://www.example.com/blog", ""},
		"TLS off, old record": {"none", models.SSLStatusIssued, "http://www.example.com/blog", ""},
		"TLS off, no record":  {"none", "", "http://www.example.com/blog", ""},
		"still being issued":  {"le", models.SSLStatusIssuing, "https://www.example.com/blog", "pending"},
		"waiting for a retry": {"le", models.SSLStatusPendingACMERetry, "https://www.example.com/blog", "pending"},
		"failed":              {"le", models.SSLStatusFailed, "https://www.example.com/blog", "failed"},
		"no certificate":      {"le", "", "https://www.example.com/blog", "pending"},
	} {
		wantURL := c.wantURL
		cfg, ag := dbScanFixture()
		dom := cfg.Domains.(dbScanDomains).rows["D1"]
		dom.SSLMode, dom.SSLEnabled = c.sslMode, c.sslMode != "none"
		ag.On(agentwire.WPDBCleanPlanCmd, agentwire.WPDBCleanPlan{PlanID: dbCleanULID})
		plan, err := api.RunWordPressDBCleanPlan(context.Background(), cfg, dbCleanCerts{status: c.certStatus}, "I-wp")
		if err != nil || plan.PlanID != dbCleanULID {
			t.Fatalf("%s: %+v %v", mode, plan, err)
		}
		calls := ag.Calls()
		if len(calls) != 1 || calls[0].Command != "wordpress.db_clean_plan" {
			t.Fatalf("%s: agent calls: %+v", mode, calls)
		}
		var p agentwire.WPDBCleanPlanParams
		if err := json.Unmarshal(calls[0].Params, &p); err != nil {
			t.Fatal(err)
		}
		want := agentwire.WPDBCleanPlanParams{OSUser: "alice", DBName: "alice_wp", InstallPath: "/home/alice/domains/example.com/public_html/blog",
			InstallID: "I-wp", SiteURL: wantURL, Domain: "www.example.com", SiteURLUncertain: c.uncertain}
		if p != want {
			t.Errorf("%s: agent params %+v, want %+v", mode, p, want)
		}
	}
}

func TestAppDBClean_ApplyAndUndoParams(t *testing.T) {
	cfg, ag := dbScanFixture()
	ag.On(agentwire.WPDBCleanApplyCmd, agentwire.WPDBCleanApplyResult{RunID: dbCleanULID, Applied: []string{"post:5"}})
	ag.On(agentwire.WPDBCleanUndoCmd, agentwire.WPDBCleanUndoResult{Restored: []string{"post:5"}})
	if _, err := api.RunWordPressDBCleanApply(context.Background(), cfg, "I-wp", dbCleanULID, []string{"post:5"}, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := api.RunWordPressDBCleanApply(context.Background(), cfg, "I-wp", dbCleanULID, nil, []string{"evil.example"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := api.RunWordPressDBCleanUndo(context.Background(), cfg, "I-wp", dbCleanULID); err != nil {
		t.Fatal(err)
	}
	calls := ag.Calls()
	if len(calls) != 3 {
		t.Fatalf("agent calls: %+v", calls)
	}
	var a, byHost agentwire.WPDBCleanApplyParams
	if err := json.Unmarshal(calls[0].Params, &a); err != nil {
		t.Fatal(err)
	}
	if a.DBName != "alice_wp" || a.OSUser != "alice" || a.InstallID != "I-wp" || a.PlanID != dbCleanULID || a.AllFixes ||
		len(a.Items) != 1 || a.Items[0] != "post:5" || len(a.Hosts) != 0 {
		t.Errorf("apply params: %+v", a)
	}
	if err := json.Unmarshal(calls[1].Params, &byHost); err != nil {
		t.Fatal(err)
	}
	if byHost.AllFixes || len(byHost.Items) != 0 || len(byHost.Hosts) != 1 || byHost.Hosts[0] != "evil.example" {
		t.Errorf("apply by host params: %+v", byHost)
	}
	var u agentwire.WPDBCleanUndoParams
	if err := json.Unmarshal(calls[2].Params, &u); err != nil {
		t.Fatal(err)
	}
	if u.DBName != "alice_wp" || u.InstallPath != "/home/alice/domains/example.com/public_html/blog" || u.RunID != dbCleanULID {
		t.Errorf("undo params: %+v", u)
	}
}

func TestAppDBClean_Refusals(t *testing.T) {
	for id, wantErr := range map[string]string{
		"I-foreign": "belongs to another account",
		"I-pg":      "not MariaDB",
		"I-nodb":    "no database on record",
		"I-joomla":  "not WordPress",
		"I-none":    "not found",
	} {
		cfg, ag := dbScanFixture()
		_, planErr := api.RunWordPressDBCleanPlan(context.Background(), cfg, dbCleanCerts{}, id)
		_, applyErr := api.RunWordPressDBCleanApply(context.Background(), cfg, id, dbCleanULID, nil, nil, true)
		_, undoErr := api.RunWordPressDBCleanUndo(context.Background(), cfg, id, dbCleanULID)
		for _, err := range []error{planErr, applyErr, undoErr} {
			if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Errorf("%s: err %v, want one holding %q", id, err, wantErr)
			}
		}
		if n := len(ag.Calls()); n != 0 {
			t.Errorf("%s: refused, but the agent was called %d times", id, n)
		}
	}
}

// apply needs exactly one of --items, --host and --all-fixes.
func TestAppDBClean_ItemsOrAllFixes(t *testing.T) {
	if _, _, err := dbCleanSelection("", "", false); err == nil {
		t.Error("no flag: accepted")
	}
	if _, _, err := dbCleanSelection(" , ", " ,", false); err == nil {
		t.Error("an empty --items and --host: accepted")
	}
	for _, c := range [][2]string{{"post:5", ""}, {"", "evil.example"}} {
		if _, _, err := dbCleanSelection(c[0], c[1], true); err == nil {
			t.Errorf("--all-fixes with %v: accepted", c)
		}
	}
	if _, _, err := dbCleanSelection("post:5", "evil.example", false); err == nil {
		t.Error("--items with --host: accepted")
	}
	if ids, hosts, err := dbCleanSelection(" post:5 , option:home,", "", false); err != nil || len(hosts) != 0 || len(ids) != 2 || ids[0] != "post:5" || ids[1] != "option:home" {
		t.Errorf("--items: %v %v %v", ids, hosts, err)
	}
	if ids, hosts, err := dbCleanSelection("", " evil.example, cdn.bad.example ", false); err != nil || len(ids) != 0 || len(hosts) != 2 || hosts[0] != "evil.example" || hosts[1] != "cdn.bad.example" {
		t.Errorf("--host: %v %v %v", ids, hosts, err)
	}
	if ids, hosts, err := dbCleanSelection("", "", true); err != nil || len(ids)+len(hosts) != 0 {
		t.Errorf("--all-fixes: %v %v %v", ids, hosts, err)
	}
	cfg, ag := dbScanFixture()
	for name, c := range map[string]struct {
		items, hosts []string
		all          bool
	}{
		"no selection":        {},
		"items and all":       {items: []string{"post:5"}, all: true},
		"hosts and all":       {hosts: []string{"evil.example"}, all: true},
		"items and hosts":     {items: []string{"post:5"}, hosts: []string{"evil.example"}},
		"all three at a time": {items: []string{"post:5"}, hosts: []string{"evil.example"}, all: true},
	} {
		if _, err := api.RunWordPressDBCleanApply(context.Background(), cfg, "I-wp", dbCleanULID, c.items, c.hosts, c.all); err == nil {
			t.Errorf("an apply with %s reached the agent", name)
		}
	}
	if n := len(ag.Calls()); n != 0 {
		t.Errorf("the agent was called %d times", n)
	}
	// The command refuses before it opens the database.
	cmd := newAppDBCleanApplyCmd()
	if err := cmd.PreRunE(cmd, []string{"I-wp", dbCleanULID}); err == nil || !strings.Contains(err.Error(), "--all-fixes") {
		t.Errorf("apply with no flag: %v", err)
	}
}

func TestAppDBCleanCmd_Registered(t *testing.T) {
	app := newAppCmd()
	clean, _, err := app.Find([]string{"db-clean"})
	if err != nil || clean.Name() != "db-clean" {
		t.Fatalf("jabali app db-clean: %v", err)
	}
	for _, sub := range []string{"plan", "apply", "undo"} {
		if c, _, err := clean.Find([]string{sub}); err != nil || c.Name() != sub {
			t.Errorf("jabali app db-clean %s is not registered", sub)
		}
	}
}

// Everything from the site is escaped before it reaches the terminal.
func TestPrintDBClean_TerminalEscaping(t *testing.T) {
	esc := "\x1b[2J"
	var b bytes.Buffer
	printDBCleanPlan(&b, "I-wp", &agentwire.WPDBCleanPlan{PlanID: dbCleanULID, Truncated: true, Items: []agentwire.WPDBCleanItem{
		{ID: "post:5", Kind: "post", Table: "wp_posts", RowID: "5", Column: "post_content", Action: "fix", Host: "bad.example" + esc,
			Reason: "removes 1 external script or iframe element(s)", OldExcerpt: "Hello" + esc + "<script src=https://bad.example/a.js></script>", NewExcerpt: "Hello" + esc},
		{ID: "mu:x" + esc + ".php", Kind: "mu_plugin", Action: "manual", Reason: "must-use" + esc, OldExcerpt: "x\u009b.php"},
		{ID: "option:9", Kind: "option", Table: "wp_options" + esc, RowID: "9" + esc, Column: "option_value", Action: "manual", Reason: "the value is PHP-serialized"},
	}})
	printDBCleanApply(&b, "I-wp", &agentwire.WPDBCleanApplyResult{RunID: dbCleanULID, Applied: []string{"post:5" + esc}, Skipped: []string{"post:7"},
		SkipReasons: map[string]string{"post:7": "changed" + esc}})
	printDBCleanUndo(&b, &agentwire.WPDBCleanUndoResult{Restored: []string{"post:5" + esc}, Skipped: []string{"mu:a.php"},
		SkipReasons: map[string]string{"mu:a.php": "there now\x07"}})
	printDBCleanCacheSteps(&b, []api.WPDBCleanCacheStep{{Step: "object_cache", Detail: api.WPDBCleanFlushManually + esc}, {Step: "page_cache", OK: true, Detail: "purged"}})
	out := b.String()
	for _, r := range out {
		if r != '\n' && (r < 0x20 || (r >= 0x7f && r <= 0x9f)) {
			t.Fatalf("a control character reached the terminal: %q", out)
		}
	}
	for _, want := range []string{
		"plan " + dbCleanULID + ": 3 items, 1 can be fixed, 2 are for you to look at\n",
		"  fix    post:5  wp_posts 5 post_content\n         removes 1 external script or iframe element(s)\n",
		`- "Hello\x1b[2J<script src=https://bad.example/a.js></script>"`,
		`+ "Hello\x1b[2J"`,
		`"mu:x\x1b[2J.php"`,
		"jabali app db-clean apply I-wp " + dbCleanULID + " --all-fixes\n",
		"jabali app db-clean apply I-wp " + dbCleanULID + " --host <host,host,...>\n",
		"--all-fixes sets siteurl and home only.",
		`       1  "bad.example\x1b[2J"` + "\n",
		"Every PHP file in mu-plugins is listed",
		"there is more than this plan holds",
		"applied 1 items, skipped 1\n",
		"jabali app db-clean undo I-wp " + dbCleanULID,
		"restored 1 items, skipped 1\n",
		"object_cache FAILED: ",
		"page_cache ok: purged\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// The plan shows which hosts the removable elements are on, the largest
// group first, and says what --all-fixes does not do.
func TestPrintDBCleanPlan_HostsWithCounts(t *testing.T) {
	item := func(id, host, action string) agentwire.WPDBCleanItem {
		return agentwire.WPDBCleanItem{ID: id, Kind: "post", Table: "wp_posts", RowID: "1", Column: "post_content", Action: action, Host: host}
	}
	var b bytes.Buffer
	printDBCleanPlan(&b, "I-wp", &agentwire.WPDBCleanPlan{PlanID: dbCleanULID, Items: []agentwire.WPDBCleanItem{
		item("post:5@youtube.com", "youtube.com", "fix"), item("post:5@evil.example", "evil.example", "fix"),
		item("post:7", "evil.example", "fix"), item("post:8", "joined.example", "manual"),
		{ID: "option:home", Kind: "site_url", Action: "fix"},
	}})
	out := b.String()
	want := "by host (items):\n       2  evil.example\n       1  youtube.com\n\n"
	if !strings.Contains(out, want) || strings.Contains(out, "  joined.example\n") {
		t.Errorf("the host list is not %q:\n%s", want, out)
	}
	if strings.Contains(out, "mu-plugins") {
		t.Errorf("a plan with no must-use plugin file talks about them:\n%s", out)
	}
	b.Reset()
	printDBCleanPlan(&b, "I-wp", &agentwire.WPDBCleanPlan{PlanID: dbCleanULID, Items: []agentwire.WPDBCleanItem{{ID: "option:home", Kind: "site_url", Action: "fix"}}})
	if strings.Contains(b.String(), "by host") {
		t.Errorf("a plan with no element to remove lists hosts:\n%s", b.String())
	}
}

// The audit log gets ids and counts: no excerpt, no reason.
func TestDBCleanAudit_NoContent(t *testing.T) {
	plan := &agentwire.WPDBCleanPlan{PlanID: dbCleanULID, Items: []agentwire.WPDBCleanItem{
		{ID: "post:5", Action: "fix", Reason: "REASON-TEXT", OldExcerpt: "OLD-CONTENT", NewExcerpt: "NEW-CONTENT", Table: "wp_posts"},
		{ID: "option:9", Action: "manual", Reason: "REASON-TEXT", OldExcerpt: "OLD-CONTENT"},
	}}
	b, err := json.Marshal(dbCleanPlanAudit(plan))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), `{"fix_count":1,"fix_ids":["post:5"],"items":2,"manual_count":1,"manual_ids":["option:9"],"plan_id":"`+dbCleanULID+`","truncated":false}`; got != want {
		t.Errorf("plan audit:\n got %s\nwant %s", got, want)
	}
	b, err = json.Marshal(dbCleanResultAudit(map[string]any{"run_id": dbCleanULID}, "applied", []string{"post:5"}, []string{"post:7"}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), `{"applied_count":1,"applied_ids":["post:5"],"run_id":"`+dbCleanULID+`","skipped_count":1,"skipped_ids":["post:7"]}`; got != want {
		t.Errorf("result audit:\n got %s\nwant %s", got, want)
	}
}

// After an apply the page cache of the domain is purged; an object cache the
// panel can't flush is reported and makes the command fail.
func TestAppDBClean_CacheSteps(t *testing.T) {
	cfg, ag := dbScanFixture()
	ag.On("nginx.cache.purge", map[string]any{})
	steps, err := api.FlushWordPressCachesAfterDBClean(context.Background(), cfg, "I-wp", false)
	if err != nil || len(steps) != 1 || steps[0].Step != "page_cache" || !steps[0].OK || dbCleanCacheError(steps) != nil {
		t.Fatalf("no object cache: %+v %v", steps, err)
	}
	calls := ag.Calls()
	if len(calls) != 1 || calls[0].Command != "nginx.cache.purge" || string(calls[0].Params) != `{"domain":"example.com"}` {
		t.Errorf("purge call: %+v", calls)
	}
	steps, err = api.FlushWordPressCachesAfterDBClean(context.Background(), cfg, "I-wp", true)
	if err != nil || len(steps) != 2 || steps[0].Step != "object_cache" || steps[0].OK || steps[0].Detail != "object cache present: flush it" || !steps[1].OK {
		t.Fatalf("an object cache the panel does not manage: %+v %v", steps, err)
	}
	if dbCleanCacheError(steps) == nil {
		t.Error("a failed cache step must make the command fail")
	}
}
