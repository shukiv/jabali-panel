package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	_ "modernc.org/sqlite"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
)

var testAliasMove = AliasMove{From: "/home/alice/domains/example.com", To: "/home/bob/domains/example.com", NewHome: "/home/bob/"}

// rulesArg matches the nginx_rules value the update writes.
type rulesArg struct{ want models.NginxRules }

func (a rulesArg) Match(v driver.Value) bool {
	b, ok := v.([]byte)
	if !ok {
		return false
	}
	var got models.NginxRules
	if err := json.Unmarshal(b, &got); err != nil {
		return false
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(a.want)
	return string(gotJSON) == string(wantJSON)
}

// GH #2289: a domain that changes owner loses its Python apps, which run as
// the old owner, and the nginx rules that send it to them, in the same
// transaction as the owner change. Other aliases must fit the new home.
func TestDomain_TransferOwnerDeletesThePythonApps(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := NewDomainRepository(db)

	const domainID = "01DOMAIN0000000000000000AB"
	ws := true
	kept := models.NginxRules{
		{Type: "proxy_pass", Path: "/other", Target: "http://127.0.0.1:20001", Websocket: &ws},
		{Type: "deny_paths", Path: "/", Extensions: []string{"sql"}},
	}
	all := append(models.NginxRules{
		{Type: "proxy_pass", Path: "/", Target: "http://127.0.0.1:20000", Websocket: &ws},
		{Type: "static_alias", Path: "/static/", Target: "/home/alice/apps/shop/static/"},
		{Type: "media_alias", Path: "/media/", Target: "/home/alice/apps/shop/media/"},
		{Type: "static_alias", Path: "/assets/", Target: "/home/alice/apps/shopping/assets/"},
	}, kept...)
	allJSON, err := json.Marshal(all)
	require.NoError(t, err)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT `nginx_rules`,`docker_app_id` FROM `domains` WHERE id = .+ FOR UPDATE").
		WillReturnRows(sqlmock.NewRows([]string{"nginx_rules"}).AddRow(allJSON))
	mock.ExpectQuery("SELECT \\* FROM `python_apps` WHERE domain_id = .+ FOR UPDATE").
		WithArgs(domainID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "domain_id", "app_root", "loopback_port"}).
			AddRow("01APPAAA0000000000000000AB", domainID, "/home/alice/apps/shop", 20000))
	expectDomainPythonAppsDeleted(mock, domainID)
	expectUnclaimedProxyPort(mock)
	mock.ExpectExec("UPDATE `domains` SET .+ WHERE id = ").
		WithArgs("/home/bob/domains/example.com/public_html", rulesArg{want: kept}, "01NEWUSR0000000000000000AB", sqlmock.AnyArg(), domainID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	expectTransferOwnerTail(mock, domainID)

	removed, err := repo.TransferOwner(context.Background(), domainID, "01NEWUSR0000000000000000AB", "/home/bob/domains/example.com/public_html", testAliasMove)
	require.NoError(t, err)
	require.Equal(t, models.NginxRules{all[3]}, removed)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A domain row that is gone by the time of the owner change leaves the apps
// and the rules alone.
func TestDomain_TransferOwnerRowGoneKeepsTheApps(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := NewDomainRepository(db)

	const domainID = "01DOMAIN0000000000000000AB"
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT `nginx_rules`,`docker_app_id` FROM `domains` WHERE id = .+ FOR UPDATE").
		WillReturnRows(sqlmock.NewRows([]string{"nginx_rules"}))
	mock.ExpectRollback()

	_, err := repo.TransferOwner(context.Background(), domainID, "01NEWUSR0000000000000000AB", "/home/bob/domains/example.com/public_html", testAliasMove)
	require.True(t, errors.Is(err, ErrNotFound), "err = %v", err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func expectUnclaimedProxyPort(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("SELECT a.port FROM port_allocations .+ UNION ALL .+ docker_app_published_ports .+ UNION ALL .+ python_apps").
		WillReturnRows(sqlmock.NewRows([]string{"port"}))
}

// expectTransferOwnerTail expects the deletes that follow the domain update
// of an owner change, and the commit.
func expectTransferOwnerTail(mock sqlmock.Sqlmock, domainID string) {
	mock.ExpectExec("DELETE FROM `domain_git_repos` WHERE domain_id = ").
		WithArgs(domainID).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("DELETE FROM `domain_composer_settings` WHERE domain_id = ").
		WithArgs(domainID).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
}

// GH #2289: a Docker app of another account, linked onto a domain that
// changes owner, is unlinked: the link goes, and so do the proxy_pass rules
// to its ports. The domain's other rules stay.
func TestDomain_TransferOwnerUnlinksAnotherAccountsDockerApp(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := NewDomainRepository(db)

	const domainID, appID = "01DOMAIN0000000000000000AB", "01DOCKER0000000000000000AB"
	ws := true
	kept := models.NginxRules{
		{Type: "proxy_pass", Path: "/api", Target: "http://127.0.0.1:30002", Websocket: &ws},
		{Type: "deny_paths", Path: "/", Extensions: []string{"sql"}},
	}
	all := append(models.NginxRules{
		{Type: "proxy_pass", Path: "/", Target: "http://127.0.0.1:30001", Websocket: &ws},
	}, kept...)
	allJSON, err := json.Marshal(all)
	require.NoError(t, err)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT `nginx_rules`,`docker_app_id` FROM `domains` WHERE id = .+ FOR UPDATE").
		WillReturnRows(sqlmock.NewRows([]string{"nginx_rules", "docker_app_id"}).AddRow(allJSON, appID))
	mock.ExpectQuery("SELECT \\* FROM `python_apps` WHERE domain_id = .+ FOR UPDATE").
		WithArgs(domainID).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery("SELECT `id`,`user_id` FROM `docker_apps` WHERE id = ").
		WithArgs(appID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id"}).AddRow(appID, "01OLDUSR0000000000000000AB"))
	mock.ExpectQuery("SELECT \\* FROM `docker_app_published_ports` WHERE app_id = ").
		WithArgs(appID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "app_id", "host_port"}).AddRow("01PORTAA0000000000000000AB", appID, 30001))
	expectDomainPythonAppsDeleted(mock, domainID)
	expectUnclaimedProxyPort(mock)
	mock.ExpectExec("UPDATE `domains` SET .+ WHERE id = ").
		WithArgs("/home/bob/domains/example.com/public_html", nil, rulesArg{want: kept}, "01NEWUSR0000000000000000AB", sqlmock.AnyArg(), domainID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	expectTransferOwnerTail(mock, domainID)

	_, err = repo.TransferOwner(context.Background(), domainID, "01NEWUSR0000000000000000AB", "/home/bob/domains/example.com/public_html", testAliasMove)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A server-level Docker app (no owner) and the new owner's own app stay
// linked, with their rules.
func TestDomain_TransferOwnerKeepsServerAndNewOwnerDockerApps(t *testing.T) {
	const domainID, appID, newUser = "01DOMAIN0000000000000000AB", "01DOCKER0000000000000000AB", "01NEWUSR0000000000000000AB"
	for name, owner := range map[string]any{"server-level": nil, "new owner's": newUser} {
		t.Run(name, func(t *testing.T) {
			db, mock, raw := newMockDB(t)
			defer raw.Close()
			repo := NewDomainRepository(db)

			mock.ExpectBegin()
			mock.ExpectQuery("SELECT `nginx_rules`,`docker_app_id` FROM `domains` WHERE id = .+ FOR UPDATE").
				WillReturnRows(sqlmock.NewRows([]string{"nginx_rules", "docker_app_id"}).
					AddRow(`[{"type":"proxy_pass","path":"/","target":"http://127.0.0.1:30001"}]`, appID))
			mock.ExpectQuery("SELECT \\* FROM `python_apps` WHERE domain_id = .+ FOR UPDATE").
				WithArgs(domainID).
				WillReturnRows(sqlmock.NewRows([]string{"id"}))
			mock.ExpectQuery("SELECT `id`,`user_id` FROM `docker_apps` WHERE id = ").
				WithArgs(appID, 1).
				WillReturnRows(sqlmock.NewRows([]string{"id", "user_id"}).AddRow(appID, owner))
			// Only the owner and the docroot change.
			expectDomainPythonAppsDeleted(mock, domainID)
			expectUnclaimedProxyPort(mock)
			mock.ExpectExec("UPDATE `domains` SET .+ WHERE id = ").
				WithArgs("/home/bob/domains/example.com/public_html", newUser, sqlmock.AnyArg(), domainID).
				WillReturnResult(sqlmock.NewResult(0, 1))
			expectTransferOwnerTail(mock, domainID)

			_, err := repo.TransferOwner(context.Background(), domainID, newUser, "/home/bob/domains/example.com/public_html", testAliasMove)
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// A link to a Docker app that is gone goes too.
func TestDomain_TransferOwnerDropsALinkToAGoneDockerApp(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()
	repo := NewDomainRepository(db)

	const domainID, appID = "01DOMAIN0000000000000000AB", "01DOCKER0000000000000000AB"
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT `nginx_rules`,`docker_app_id` FROM `domains` WHERE id = .+ FOR UPDATE").
		WillReturnRows(sqlmock.NewRows([]string{"nginx_rules", "docker_app_id"}).AddRow(nil, appID))
	mock.ExpectQuery("SELECT \\* FROM `python_apps` WHERE domain_id = .+ FOR UPDATE").
		WithArgs(domainID).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery("SELECT `id`,`user_id` FROM `docker_apps` WHERE id = ").
		WithArgs(appID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id"}))
	mock.ExpectQuery("SELECT \\* FROM `docker_app_published_ports` WHERE app_id = ").
		WithArgs(appID).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	expectDomainPythonAppsDeleted(mock, domainID)
	mock.ExpectExec("UPDATE `domains` SET .+ WHERE id = ").
		WithArgs("/home/bob/domains/example.com/public_html", nil, sqlmock.AnyArg(), "01NEWUSR0000000000000000AB", sqlmock.AnyArg(), domainID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	expectTransferOwnerTail(mock, domainID)

	_, err := repo.TransferOwner(context.Background(), domainID, "01NEWUSR0000000000000000AB", "/home/bob/domains/example.com/public_html", testAliasMove)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Exercise all ownership sources together. SQLite runs the same queries
// apart from FOR UPDATE, which the transaction tests above check separately.
func TestDomain_TransferOwnerAliasAndProxyRules(t *testing.T) {
	raw, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: raw, SkipInitializeWithVersion: true}), &gorm.Config{})
	require.NoError(t, err)
	db.ClauseBuilders["FOR"] = func(clause.Clause, clause.Builder) {}
	_, err = raw.Exec(`
CREATE TABLE domains(id TEXT PRIMARY KEY,user_id TEXT,doc_root TEXT,nginx_rules BLOB,docker_app_id TEXT,updated_at DATETIME);
CREATE TABLE python_apps(id TEXT,user_id TEXT,domain_id TEXT,loopback_port INTEGER);
CREATE TABLE python_app_env(app_id TEXT);
CREATE TABLE domain_git_repos(domain_id TEXT);
CREATE TABLE domain_composer_settings(domain_id TEXT);
CREATE TABLE port_allocations(port INTEGER,protocol TEXT,bind_interface TEXT,owner_kind TEXT,owner_id TEXT);
CREATE TABLE docker_apps(id TEXT,user_id TEXT);
CREATE TABLE docker_app_published_ports(app_id TEXT,host_port INTEGER,protocol TEXT,bind_interface TEXT);
INSERT INTO domains(id,user_id) VALUES ('site','alice'),('other','alice'),('new','bob');
INSERT INTO docker_apps VALUES ('docker','alice'),('server',NULL),('mine','bob');
INSERT INTO python_apps VALUES ('python','alice','other',30003),('own','bob','new',30012);
INSERT INTO docker_app_published_ports VALUES
 ('docker',30002,'tcp','loopback'),('docker',30004,'tcp','public'),
 ('server',30005,'tcp','loopback'),('mine',30006,'tcp','public'),
 ('docker',30007,'tcp','public'),('docker',30008,'udp','public');
INSERT INTO port_allocations VALUES
 (30001,'tcp','public','docker_app','docker'),
 (30007,'tcp','loopback','reverse_proxy','site'),
 (30008,'tcp','loopback','reverse_proxy','site'),
 (30009,'tcp','loopback','reverse_proxy','other'),
 (30010,'tcp','loopback','reverse_proxy','new'),
 (30011,'tcp','loopback','python_app','python'),
 (30012,'tcp','loopback','python_app','own'),
 (30013,'tcp','public','docker_app','server'),
 (30014,'tcp','public','docker_app','mine'),
 (30015,'udp','public','docker_app','docker'),
 (30016,'tcp','public','docker_app','mine'),
 (30016,'tcp','loopback','docker_app','docker');`)
	require.NoError(t, err)
	rules := models.NginxRules{
		{Type: "static_alias", Path: "/static/", Target: "/home/alice/domains/example.com/static/"},
		{Type: "media_alias", Path: "/media/", Target: "/home/bob2/media/"},
	}
	kept := models.NginxRules{{Type: "static_alias", Path: "/static/", Target: "/home/bob/domains/example.com/static/"}}
	removed := models.NginxRules{rules[1]}
	for _, tc := range []struct {
		target string
		keep   bool
	}{
		{"http://127.0.0.1:30001", false},
		{"http://LOCALHOST.:30001", false},
		{"http://[::ffff:127.0.0.1]:30001", false},
		{"http://127.0.0.2:30002", false},
		{"https://localhost:30003/app", false},
		{"http://[::1]:30004", false},
		{"http://127.0.0.1:30004", false},
		{"http://localhost:30005", true},
		{"http://localhost:30006", true},
		{"http://localhost:30007", false}, // This domain and another account both have the port.
		{"http://localhost:30008", true},
		{"http://localhost:30009", false},
		{"http://app.localhost:30009", false},
		{"http://localhost:30010", true},
		{"http://localhost:30011", false},
		{"http://localhost:30012", true},
		{"http://localhost:30013", true},
		{"http://localhost:30014", true},
		{"http://localhost:30015", true},
		{"http://localhost:30016", false}, // Two allocations with different owners.
		{"http://localhost:31000", true},
		{"http://localhost", true},
		{"http://example.com:30001", true},
		{"ftp://localhost:30001", true},
	} {
		rule := models.NginxRule{Type: "proxy_pass", Path: "/", Target: tc.target}
		rules = append(rules, rule)
		if tc.keep {
			kept = append(kept, rule)
		} else {
			removed = append(removed, rule)
		}
	}
	_, err = raw.Exec("UPDATE domains SET nginx_rules=? WHERE id='site'", rules)
	require.NoError(t, err)
	repo := NewDomainRepository(db)
	gotRemoved, err := repo.TransferOwner(context.Background(), "site", "bob", "/home/bob/domains/example.com/public_html", testAliasMove)
	require.NoError(t, err)
	var got models.NginxRules
	require.NoError(t, raw.QueryRow("SELECT nginx_rules FROM domains WHERE id='site'").Scan(&got))
	require.Equal(t, kept, got)
	require.Equal(t, removed, gotRemoved)
}

func TestDomain_RewriteAliasPrefix(t *testing.T) {
	db, mock, raw := newMockDB(t)
	defer raw.Close()
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT .* FROM `domains` WHERE user_id = .+ AND nginx_rules IS NOT NULL FOR UPDATE").WithArgs("u1").WillReturnRows(sqlmock.NewRows([]string{"id", "nginx_rules"}).
		AddRow("a", `[{"type":"media_alias","target":"/home/alice/media/"},{"type":"static_alias","target":"/home/bob2/"}]`).
		AddRow("b", `[{"type":"static_alias","target":"/home/bob/assets/"}]`).
		AddRow("c", `[{"type":"static_alias","target":"/home/alice2/"}]`))
	mock.ExpectExec("UPDATE `domains` SET .+ WHERE id = ").WithArgs(rulesArg{want: models.NginxRules{{Type: "media_alias", Target: "/home/bob/media/"}}}, sqlmock.AnyArg(), "a").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE `domains` SET .+ WHERE id = ").WithArgs(nil, sqlmock.AnyArg(), "c").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	count, err := NewDomainRepository(db).RewriteAliasPrefix(context.Background(), "u1", "/home/alice/", "/home/bob/")
	require.NoError(t, err)
	require.EqualValues(t, 2, count)
	require.NoError(t, mock.ExpectationsWereMet())
}
