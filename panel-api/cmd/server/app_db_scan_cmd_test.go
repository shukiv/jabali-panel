package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/api"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// The fakes embed the repository interface and answer FindByID only: any
// other call is a nil-pointer panic, which is what the test should see.
type dbScanInstalls struct {
	repository.ApplicationInstallRepository
	rows map[string]*models.ApplicationInstall
}

func (f dbScanInstalls) FindByID(_ context.Context, id string) (*models.ApplicationInstall, error) {
	if r, ok := f.rows[id]; ok {
		return r, nil
	}
	return nil, repository.ErrNotFound
}

type dbScanDatabases struct {
	repository.DatabaseRepository
	rows map[string]*models.Database
}

func (f dbScanDatabases) FindByID(_ context.Context, id string) (*models.Database, error) {
	if r, ok := f.rows[id]; ok {
		return r, nil
	}
	return nil, repository.ErrNotFound
}

type dbScanDomains struct {
	repository.DomainRepository
	rows map[string]*models.Domain
}

func (f dbScanDomains) FindByID(_ context.Context, id string) (*models.Domain, error) {
	if r, ok := f.rows[id]; ok {
		return r, nil
	}
	return nil, repository.ErrNotFound
}

type dbScanUsers struct {
	repository.UserRepository
	rows map[string]*models.User
}

func (f dbScanUsers) FindByID(_ context.Context, id string) (*models.User, error) {
	if r, ok := f.rows[id]; ok {
		return r, nil
	}
	return nil, repository.ErrNotFound
}

func dbScanFixture() (api.ApplicationHandlerConfig, *agent.MockClient) {
	alice := "alice"
	ag := agent.NewMockClient().On(agentwire.WPDBScanCmd, agentwire.WPDBScanResult{
		Findings: []agentwire.WPDBFinding{{Check: "admins", Table: "wp_users", RowID: "1", Column: "user_login",
			Excerpt: "admin <a@example.com> registered 2020-01-01 00:00:00", Reason: "administrator"}},
		Checked: agentwire.WPDBScanChecked{Options: 10, Posts: 2, Users: 1},
	})
	return api.ApplicationHandlerConfig{
		Agent: ag,
		ApplicationInstalls: dbScanInstalls{rows: map[string]*models.ApplicationInstall{
			"I-wp":      {ID: "I-wp", UserID: "U1", DomainID: "D1", DBID: models.DBIDPtr("DB1"), AppType: "wordpress", UseWWW: true, Subdirectory: "blog"},
			"I-foreign": {ID: "I-foreign", UserID: "U1", DomainID: "D1", DBID: models.DBIDPtr("DB2"), AppType: "wordpress"},
			"I-pg":      {ID: "I-pg", UserID: "U1", DomainID: "D1", DBID: models.DBIDPtr("DB3"), AppType: "wordpress"},
			"I-nodb":    {ID: "I-nodb", UserID: "U1", DomainID: "D1", AppType: "wordpress"},
			"I-joomla":  {ID: "I-joomla", UserID: "U1", DomainID: "D1", DBID: models.DBIDPtr("DB1"), AppType: "joomla"},
		}},
		Databases: dbScanDatabases{rows: map[string]*models.Database{
			"DB1": {ID: "DB1", UserID: "U1", Name: "alice_wp", Engine: "mariadb"},
			"DB2": {ID: "DB2", UserID: "U2", Name: "bob_shop", Engine: "mariadb"},
			"DB3": {ID: "DB3", UserID: "U1", Name: "alice_pg", Engine: "postgres"},
		}},
		Domains: dbScanDomains{rows: map[string]*models.Domain{
			"D1": {ID: "D1", UserID: "U1", Name: "example.com", DocRoot: "/home/alice/domains/example.com/public_html"},
		}},
		Users: dbScanUsers{rows: map[string]*models.User{"U1": {ID: "U1", Username: &alice}}},
	}, ag
}

// The database the agent is told to scan is the one on the panel's record.
func TestAppDBScan_DatabaseFromPanelRecord(t *testing.T) {
	cfg, ag := dbScanFixture()
	res, err := api.RunWordPressDBScan(context.Background(), cfg, "I-wp")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 1 || res.Checked.Options != 10 {
		t.Errorf("result: %+v", res)
	}
	calls := ag.Calls()
	if len(calls) != 1 || calls[0].Command != "wordpress.db_scan" {
		t.Fatalf("agent calls: %+v", calls)
	}
	var p agentwire.WPDBScanParams
	if err := json.Unmarshal(calls[0].Params, &p); err != nil {
		t.Fatal(err)
	}
	want := agentwire.WPDBScanParams{OSUser: "alice", DBName: "alice_wp",
		InstallPath: "/home/alice/domains/example.com/public_html/blog", Domain: "example.com", AlsoWWW: true}
	if p != want {
		t.Errorf("agent params %+v, want %+v", p, want)
	}
}

func TestAppDBScan_Refusals(t *testing.T) {
	for id, wantErr := range map[string]string{
		"I-foreign": "belongs to another account",
		"I-pg":      "not MariaDB",
		"I-nodb":    "no database on record",
		"I-joomla":  "not WordPress",
		"I-none":    "not found",
	} {
		cfg, ag := dbScanFixture()
		_, err := api.RunWordPressDBScan(context.Background(), cfg, id)
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("%s: err %v, want one holding %q", id, err, wantErr)
		}
		if n := len(ag.Calls()); n != 0 {
			t.Errorf("%s: refused, but the agent was called %d times", id, n)
		}
	}
}

func TestPrintWPDBScan(t *testing.T) {
	var b bytes.Buffer
	printWPDBScan(&b, &agentwire.WPDBScanResult{
		Checked: agentwire.WPDBScanChecked{Options: 120, Posts: 34, Users: 3},
		Findings: []agentwire.WPDBFinding{
			{Check: "site_url", Table: "wp_options", RowID: "2", Column: "option_value", Excerpt: "home = https://evil.example", Reason: "points at evil.example"},
			{Check: "admins", Table: "wp_users", RowID: "1", Column: "user_login", Excerpt: "alice <a@example.com>", Reason: "administrator"},
			{Check: "site_url", Table: "wp_options", RowID: "1", Column: "option_value", Excerpt: "siteurl = x\x1b[2J", Reason: "has no host name"},
			{Check: "mu_plugin", Excerpt: "loader.php", Reason: "must-use plugin file"},
		},
		Truncated: true,
	})
	out := b.String()
	for _, want := range []string{
		"checked 120 options, 34 posts, 3 users\n",
		"\nsite_url (2)\n  wp_options 2 option_value: points at evil.example\n      home = https://evil.example\n  wp_options 1 option_value: has no host name\n",
		"\nadmins (1)\n  wp_users 1 user_login: administrator\n",
		"\nmu_plugin (1)\n  must-use plugin file\n      loader.php\n",
		"row limit",
		"not proof of an infection",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") || !strings.Contains(out, `"siteurl = x\x1b[2J"`) {
		t.Errorf("an escape sequence reached the terminal: %q", out)
	}
}

func TestAppDBScanCmd_Registered(t *testing.T) {
	c, _, err := newRootCmd().Find([]string{"app", "db-scan"})
	if err != nil || c.Name() != "db-scan" {
		t.Fatalf("jabali app db-scan is not registered: %v", err)
	}
}
