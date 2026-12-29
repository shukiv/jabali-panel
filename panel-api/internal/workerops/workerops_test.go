package workerops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/execspec"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/ssokey"
)

// secretValue is planted in every env the tests build; no error may carry it.
const secretValue = "s3cr3t-VALUE-do-not-leak"

func strp(s string) *string { return &s }
func intp(i int) *int       { return &i }

func goodInput() Input {
	return Input{Name: "queue", Command: "php artisan queue:work --tries=3"}
}

func TestValidate_Accepts(t *testing.T) {
	c, err := Validate(goodInput(), "alice", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"php", "artisan", "queue:work", "--tries=3"}, c.Argv)
	require.Equal(t, "/home/alice", c.Workdir)
	require.Equal(t, "on-failure", c.Restart)
	require.Equal(t, 5, c.RestartSec)
	require.Nil(t, c.Env)

	in := goodInput()
	in.Command = `/usr/bin/node "my app.js" 'a b'`
	in.Workdir = "/home/alice/app/sub"
	c, err = Validate(in, "alice", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"/usr/bin/node", "my app.js", "a b"}, c.Argv)
	require.Equal(t, "/home/alice/app/sub", c.Workdir)

	in.Workdir = "/home/alice"
	_, err = Validate(in, "alice", nil)
	require.NoError(t, err)
}

func TestValidate_Refusals(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	manyArgs := func(n int) string { return strings.TrimSpace(strings.Repeat("x ", n)) }
	env := func(n int) map[string]string {
		m := map[string]string{}
		for i := 0; i < n; i++ {
			m["V"+strings.Repeat("A", 3)+string(rune('a'+i/26))+string(rune('a'+i%26))] = "1"
		}
		return m
	}
	tests := []struct {
		name string
		mut  func(*Input)
		want error
	}{
		{"empty name", func(i *Input) { i.Name = "" }, ErrNameInvalid},
		{"name control char", func(i *Input) { i.Name = "a\x01b" }, ErrNameInvalid},
		{"name 101 chars", func(i *Input) { i.Name = long(101) }, ErrNameInvalid},
		{"empty command", func(i *Input) { i.Command = "  " }, ErrCommandInvalid},
		{"NUL", func(i *Input) { i.Command = "php a\x00b" }, ErrCommandInvalid},
		{"CR", func(i *Input) { i.Command = "php a\rb" }, ErrCommandInvalid},
		{"LF", func(i *Input) { i.Command = "php a\nb" }, ErrCommandInvalid},
		{"unbalanced quote", func(i *Input) { i.Command = `php "abc` }, ErrCommandInvalid},
		{"65 args", func(i *Input) { i.Command = manyArgs(65) }, ErrCommandInvalid},
		{"arg 4097 bytes", func(i *Input) { i.Command = "php " + long(4097) }, ErrCommandInvalid},
		{"hash drops the rest", func(i *Input) { i.Command = "php a # b" }, ErrCommandInvalid},
		{"hash inside a quote", func(i *Input) { i.Command = `php "a#b"` }, ErrCommandInvalid},
		{"relative program", func(i *Input) { i.Command = "./run" }, ErrCommandInvalid},
		{"relative dir program", func(i *Input) { i.Command = "bin/run" }, ErrCommandInvalid},
		{"empty quoted arg", func(i *Input) { i.Command = `php ""` }, ErrSpecInvalid},
		{"workdir relative", func(i *Input) { i.Workdir = "app" }, ErrWorkdirInvalid},
		{"workdir other home", func(i *Input) { i.Workdir = "/home/bob" }, ErrWorkdirInvalid},
		{"workdir prefix of home", func(i *Input) { i.Workdir = "/home/alicex" }, ErrWorkdirInvalid},
		{"workdir dotdot", func(i *Input) { i.Workdir = "/home/alice/../bob" }, ErrWorkdirInvalid},
		{"workdir trailing slash", func(i *Input) { i.Workdir = "/home/alice/" }, ErrWorkdirInvalid},
		{"workdir NUL", func(i *Input) { i.Workdir = "/home/alice/a\x00" }, ErrWorkdirInvalid},
		{"workdir LF", func(i *Input) { i.Workdir = "/home/alice/a\nb" }, ErrWorkdirInvalid},
		{"workdir 1025 bytes", func(i *Input) { i.Workdir = "/home/alice/" + long(1025-len("/home/alice/")) }, ErrWorkdirInvalid},
		{"65 env", func(i *Input) { i.Env = env(65) }, ErrEnvInvalid},
		{"env bad name", func(i *Input) { i.Env = map[string]string{"1BAD": "x"} }, ErrEnvInvalid},
		{"env HOME", func(i *Input) { i.Env = map[string]string{"HOME": "x"} }, ErrEnvInvalid},
		{"env USER", func(i *Input) { i.Env = map[string]string{"USER": "x"} }, ErrEnvInvalid},
		{"env LOGNAME", func(i *Input) { i.Env = map[string]string{"LOGNAME": "x"} }, ErrEnvInvalid},
		{"env SHELL", func(i *Input) { i.Env = map[string]string{"SHELL": "x"} }, ErrEnvInvalid},
		{"env NUL", func(i *Input) { i.Env = map[string]string{"A": "x\x00" + secretValue} }, ErrEnvInvalid},
		{"env 8193 bytes", func(i *Input) { i.Env = map[string]string{"A": long(8193)} }, ErrEnvInvalid},
		{"restart enum", func(i *Input) { i.Restart = "sometimes" }, ErrRestartInvalid},
		{"restart_sec negative", func(i *Input) { i.RestartSec = -1 }, ErrRestartSecInvalid},
		{"restart_sec 3601", func(i *Input) { i.RestartSec = 3601 }, ErrRestartSecInvalid},
		{"memory 15", func(i *Input) { i.MemoryMaxMB = intp(15) }, ErrMemoryInvalid},
		{"memory 1048577", func(i *Input) { i.MemoryMaxMB = intp(1048577) }, ErrMemoryInvalid},
		{"cpu 0", func(i *Input) { i.CPUQuotaPct = intp(0) }, ErrCPUInvalid},
		{"cpu 6401", func(i *Input) { i.CPUQuotaPct = intp(6401) }, ErrCPUInvalid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := goodInput()
			if in.Env == nil {
				in.Env = map[string]string{"TOKEN": secretValue}
			}
			tc.mut(&in)
			_, err := Validate(in, "alice", nil)
			require.ErrorIs(t, err, tc.want)
			require.NotContains(t, err.Error(), secretValue)
		})
	}
}

func TestValidate_LimitEdges(t *testing.T) {
	ok := func(mut func(*Input)) {
		t.Helper()
		in := goodInput()
		mut(&in)
		_, err := Validate(in, "alice", nil)
		require.NoError(t, err)
	}
	ok(func(i *Input) { i.Command = strings.TrimSpace(strings.Repeat("x ", 64)) })
	ok(func(i *Input) { i.Command = "php " + strings.Repeat("a", 4096) })
	ok(func(i *Input) { i.Workdir = "/home/alice/" + strings.Repeat("a", 1024-len("/home/alice/")) })
	ok(func(i *Input) {
		i.Env = map[string]string{}
		for n := 0; n < 64; n++ {
			i.Env["V"+strings.Repeat("A", n)] = "1"
		}
	})
	ok(func(i *Input) { i.Env = map[string]string{"A": strings.Repeat("v", 8192)} })
	ok(func(i *Input) { i.MemoryMaxMB, i.CPUQuotaPct = intp(16), intp(1) })
	ok(func(i *Input) { i.MemoryMaxMB, i.CPUQuotaPct = intp(1048576), intp(6400) })
	ok(func(i *Input) { i.Restart, i.RestartSec = "no", 3600 })
	ok(func(i *Input) { i.Restart, i.RestartSec = "always", 1 })
}

// specAt builds an input whose encoded spec is exactly size bytes of JSON,
// by padding the args (each under MaxArgBytes, so only the total can refuse).
func specAt(t *testing.T, size int) Input {
	t.Helper()
	var args []string
	args = append(args, "php")
	for i := 0; i < 16; i++ {
		args = append(args, strings.Repeat("a", 4000))
	}
	spec := func() int {
		b, err := json.Marshal(execspec.Spec{V: execspec.Version, Argv: args, Workdir: "/home/alice"})
		require.NoError(t, err)
		return len(b)
	}
	args = append(args, "p")
	need := size - spec()
	require.GreaterOrEqual(t, need, 0)
	args[len(args)-1] = strings.Repeat("b", need+1)
	require.Equal(t, size, spec())
	return Input{Name: "big", Command: strings.Join(args, " ")}
}

func TestValidate_SpecSizeEdge(t *testing.T) {
	_, err := Validate(specAt(t, execspec.MaxDecoded), "alice", nil)
	require.NoError(t, err, "a spec of exactly the limit is accepted")
	_, err = Validate(specAt(t, execspec.MaxDecoded+1), "alice", nil)
	require.ErrorIs(t, err, ErrSpecInvalid)
}

func TestValidate_PackageCaps(t *testing.T) {
	pkg := &models.HostingPackage{MemoryLimitMB: 512, CPUQuotaPercent: 200}
	in := goodInput()
	in.MemoryMaxMB, in.CPUQuotaPct = intp(512), intp(200)
	_, err := Validate(in, "alice", pkg)
	require.NoError(t, err)
	in.MemoryMaxMB = intp(513)
	_, err = Validate(in, "alice", pkg)
	require.ErrorIs(t, err, ErrMemoryInvalid)
	in.MemoryMaxMB, in.CPUQuotaPct = intp(16), intp(201)
	_, err = Validate(in, "alice", pkg)
	require.ErrorIs(t, err, ErrCPUInvalid)
	// A package limit of 0 means unlimited; no package bounds nothing.
	in.CPUQuotaPct = intp(6400)
	_, err = Validate(in, "alice", &models.HostingPackage{})
	require.NoError(t, err)
	_, err = Validate(in, "alice", nil)
	require.NoError(t, err)
}

// ---- seams ----

type fakeUsers struct{ u *models.User }

func (f fakeUsers) FindByID(context.Context, string) (*models.User, error) {
	if f.u == nil {
		return nil, repository.ErrNotFound
	}
	return f.u, nil
}

type fakePkgs struct{ p *models.HostingPackage }

func (f fakePkgs) FindByID(context.Context, string) (*models.HostingPackage, error) {
	if f.p == nil {
		return nil, repository.ErrNotFound
	}
	return f.p, nil
}

func owner(pkgID *string) *models.User {
	return &models.User{ID: "u1", Username: strp("alice"), PackageID: pkgID}
}

func TestRequireShell(t *testing.T) {
	ctx := context.Background()
	withSSH := fakePkgs{&models.HostingPackage{SSHEnabled: true, MaxBackgroundWorkers: 10}}
	noSSH := fakePkgs{&models.HostingPackage{SSHEnabled: false}}
	require.NoError(t, RequireShell(ctx, fakeUsers{owner(strp("p1"))}, withSSH, "u1"))
	require.ErrorIs(t, RequireShell(ctx, fakeUsers{owner(strp("p1"))}, noSSH, "u1"), ErrShellNotAllowed)
	// NULL package denies (GH #282).
	require.ErrorIs(t, RequireShell(ctx, fakeUsers{owner(nil)}, withSSH, "u1"), ErrShellNotAllowed)
	require.ErrorIs(t, RequireShell(ctx, fakeUsers{owner(strp(""))}, withSSH, "u1"), ErrShellNotAllowed)
	require.ErrorIs(t, RequireShell(ctx, fakeUsers{nil}, withSSH, "u1"), ErrShellNotAllowed)
	require.ErrorIs(t, RequireShell(ctx, fakeUsers{owner(strp("p1"))}, nil, "u1"), ErrShellNotAllowed)
}

func testKey() *ssokey.Key {
	var k ssokey.Key
	for i := range k {
		k[i] = byte(i + 1)
	}
	return &k
}

func TestSealEnv(t *testing.T) {
	env := map[string]string{"TOKEN": secretValue, "A": "b"}
	enc, err := SealEnv(testKey(), env)
	require.NoError(t, err)
	require.NotEmpty(t, enc)
	require.NotContains(t, string(enc), secretValue)
	got, err := OpenEnv(testKey(), enc)
	require.NoError(t, err)
	require.Equal(t, env, got)

	// A wrong key is an error that holds no env value.
	other := testKey()
	other[0] ^= 0xff
	_, err = OpenEnv(other, enc)
	require.Error(t, err)
	require.NotContains(t, err.Error(), secretValue)

	// No key and an env: refuse, never store plaintext.
	enc, err = SealEnv(nil, env)
	require.ErrorIs(t, err, ErrNoSecretKey)
	require.Nil(t, enc)
	_, err = OpenEnv(nil, []byte{1})
	require.ErrorIs(t, err, ErrNoSecretKey)

	// No key and no env: fine, and nothing is stored.
	for _, empty := range []map[string]string{nil, {}} {
		enc, err = SealEnv(nil, empty)
		require.NoError(t, err)
		require.Nil(t, enc)
	}
	got, err = OpenEnv(nil, nil)
	require.NoError(t, err)
	require.Nil(t, got)
}

func TestApplyParams_Golden(t *testing.T) {
	w := &models.BackgroundWorker{
		ID: "01HZZZZZZZZZZZZZZZZZZZZZZ2", Argv: []string{"php", "artisan", "queue:work"},
		Workdir: "/home/alice/app", Restart: "always", RestartSec: 7,
		MemoryMaxMB: intp(256), CPUQuotaPct: intp(150), Enabled: true,
	}
	b, err := json.Marshal(ApplyParams(w, "alice", map[string]string{"TOKEN": "t"}, true))
	require.NoError(t, err)
	require.JSONEq(t, `{
		"job_id":"01HZZZZZZZZZZZZZZZZZZZZZZ2","username":"alice","argv":["php","artisan","queue:work"],
		"env":{"TOKEN":"t"},"workdir":"/home/alice/app","restart":"always","restart_sec":7,
		"memory_max_mb":256,"cpu_quota_pct":150,"enabled":true,"allow_shell_scripts":true}`, string(b))

	// No env sends null (the size Validate measured); no caps send null.
	w.MemoryMaxMB, w.CPUQuotaPct, w.Enabled = nil, nil, false
	b, err = json.Marshal(ApplyParams(w, "alice", map[string]string{}, false))
	require.NoError(t, err)
	require.JSONEq(t, `{
		"job_id":"01HZZZZZZZZZZZZZZZZZZZZZZ2","username":"alice","argv":["php","artisan","queue:work"],
		"env":null,"workdir":"/home/alice/app","restart":"always","restart_sec":7,
		"memory_max_mb":null,"cpu_quota_pct":null,"enabled":false,"allow_shell_scripts":false}`, string(b))
}

// ---- Create over sqlmock ----

func mockRepo(t *testing.T) (repository.BackgroundWorkerRepository, sqlmock.Sqlmock, *sql.DB) {
	t.Helper()
	raw, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT VERSION()")).
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("10.11.6-MariaDB"))
	gdb, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: raw}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	return repository.NewBackgroundWorkerRepository(gdb), mock, raw
}

var (
	lockQ   = regexp.QuoteMeta("SELECT id FROM users WHERE id = ? FOR UPDATE")
	countQ  = regexp.QuoteMeta("SELECT count(*) FROM `background_workers` WHERE user_id = ?")
	insertQ = regexp.QuoteMeta("INSERT INTO `background_workers`")
)

func createDeps(repo repository.BackgroundWorkerRepository, key *ssokey.Key) Deps {
	return Deps{
		Users:    fakeUsers{owner(strp("p1"))},
		Packages: fakePkgs{&models.HostingPackage{SSHEnabled: true, MaxBackgroundWorkers: 10}},
		Workers:  repo, SSOKey: key,
		Agent: &fakeAgent{}, Containments: fakeContain{},
	}
}

func expectLockCount(mock sqlmock.Sqlmock, existing int) {
	mock.ExpectBegin()
	mock.ExpectQuery(lockQ).WithArgs("u1").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("u1"))
	mock.ExpectQuery(countQ).WithArgs("u1").WillReturnRows(sqlmock.NewRows([]string{"count(*)"}).AddRow(existing))
}

func TestCreate_CapAndLock(t *testing.T) {
	repo, mock, raw := mockRepo(t)
	defer raw.Close()

	// 9 existing: the 10th create is allowed. The owner's row is locked
	// BEFORE the count, and the count and insert share the transaction.
	expectLockCount(mock, MaxWorkersPerAccount-1)
	mock.ExpectQuery(insertQ).WillReturnRows(sqlmock.NewRows([]string{"created_at", "updated_at"}).AddRow(nil, nil))
	mock.ExpectCommit()
	w, err := Create(context.Background(), createDeps(repo, nil), "u1", goodInput(), true)
	require.NoError(t, err)
	require.Equal(t, "u1", w.UserID)
	require.Len(t, w.ID, 26)
	require.Nil(t, w.EnvEnc, "no env: env_enc stays NULL")
	require.True(t, w.Enabled)

	// 10 existing: the 11th is refused and nothing is inserted.
	expectLockCount(mock, MaxWorkersPerAccount)
	mock.ExpectRollback()
	_, err = Create(context.Background(), createDeps(repo, nil), "u1", goodInput(), true)
	require.ErrorIs(t, err, ErrTooManyWorkers)
	require.NoError(t, mock.ExpectationsWereMet())
}

// The cap is the package's max_background_workers, not a fixed number.
func TestCreate_PackageCap(t *testing.T) {
	cases := []struct {
		name     string
		limit    uint32
		existing int
		refused  bool
		msg      string
	}{
		{"3 allows the 3rd", 3, 2, false, ""},
		{"3 refuses the 4th", 3, 3, true, ""},
		{"0 refuses the first", 0, 0, true, "includes no background workers"},
		{"12 allows the 11th", 12, 10, false, ""},
		{"12 refuses the 13th", 12, 12, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, mock, raw := mockRepo(t)
			defer raw.Close()
			expectLockCount(mock, tc.existing)
			if tc.refused {
				mock.ExpectRollback()
			} else {
				mock.ExpectQuery(insertQ).WillReturnRows(sqlmock.NewRows([]string{"created_at", "updated_at"}).AddRow(nil, nil))
				mock.ExpectCommit()
			}
			d := createDeps(repo, nil)
			d.Packages = fakePkgs{&models.HostingPackage{SSHEnabled: true, MaxBackgroundWorkers: tc.limit}}
			_, err := Create(context.Background(), d, "u1", goodInput(), true)
			if !tc.refused {
				require.NoError(t, err)
				require.NoError(t, mock.ExpectationsWereMet())
				return
			}
			require.ErrorIs(t, err, ErrTooManyWorkers)
			if tc.msg != "" {
				require.ErrorContains(t, err, tc.msg)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Without a package the default 10 applies. Create cannot reach this (a
// package with SSH is needed first), so the cap helper is checked directly.
func TestWorkerCap_NilPackageIsDefault(t *testing.T) {
	require.Equal(t, 10, workerCap(nil))
	require.Equal(t, 0, workerCap(&models.HostingPackage{}))
	require.Equal(t, 1000, int(MaxWorkersLimit))
}

func TestCreate_DuplicateName(t *testing.T) {
	repo, mock, raw := mockRepo(t)
	defer raw.Close()
	expectLockCount(mock, 0)
	mock.ExpectQuery(insertQ).WillReturnError(errors.New("Error 1062 (23000): Duplicate entry"))
	mock.ExpectRollback()
	_, err := Create(context.Background(), createDeps(repo, nil), "u1", goodInput(), false)
	require.ErrorIs(t, err, ErrNameTaken)
}

func TestCreate_Gate(t *testing.T) {
	repo, mock, raw := mockRepo(t)
	defer raw.Close()
	d := createDeps(repo, nil)
	// No SSH, or a NULL package: refused before any transaction opens.
	d.Packages = fakePkgs{&models.HostingPackage{SSHEnabled: false}}
	_, err := Create(context.Background(), d, "u1", goodInput(), false)
	require.ErrorIs(t, err, ErrShellNotAllowed)
	d = createDeps(repo, nil)
	d.Users = fakeUsers{owner(nil)}
	_, err = Create(context.Background(), d, "u1", goodInput(), false)
	require.ErrorIs(t, err, ErrShellNotAllowed)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreate_EnvSealing(t *testing.T) {
	repo, mock, raw := mockRepo(t)
	defer raw.Close()
	in := goodInput()
	in.Env = map[string]string{"TOKEN": secretValue}

	// A nil key with env is refused before any transaction.
	_, err := Create(context.Background(), createDeps(repo, nil), "u1", in, true)
	require.ErrorIs(t, err, ErrNoSecretKey)
	require.NotContains(t, err.Error(), secretValue)

	expectLockCount(mock, 0)
	mock.ExpectQuery(insertQ).WillReturnRows(sqlmock.NewRows([]string{"created_at", "updated_at"}).AddRow(nil, nil))
	mock.ExpectCommit()
	w, err := Create(context.Background(), createDeps(repo, testKey()), "u1", in, true)
	require.NoError(t, err)
	require.NotEmpty(t, w.EnvEnc)
	require.NotContains(t, string(w.EnvEnc), secretValue)
	env, err := OpenEnv(testKey(), w.EnvEnc)
	require.NoError(t, err)
	require.Equal(t, in.Env, env)

	// The row never serialises the sealed env.
	b, err := json.Marshal(w)
	require.NoError(t, err)
	require.NotContains(t, string(b), "env_enc")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCreate_Refusals(t *testing.T) {
	repo, _, raw := mockRepo(t)
	defer raw.Close()
	d := createDeps(repo, testKey())
	in := goodInput()
	in.Command = "php a #b"
	_, err := Create(context.Background(), d, "u1", in, true)
	require.ErrorIs(t, err, ErrCommandInvalid)

	d.Users = fakeUsers{nil}
	_, err = Create(context.Background(), d, "u1", goodInput(), true)
	require.ErrorIs(t, err, ErrUserNotFound)

	d.Users = fakeUsers{&models.User{ID: "u1"}}
	_, err = Create(context.Background(), d, "u1", goodInput(), true)
	require.ErrorIs(t, err, ErrNoAccount)
}

// ---- 2a fixes: lookups fail closed ----

var errLookupDown = errors.New("lookup backend down")

type errPkgs struct{}

func (errPkgs) FindByID(context.Context, string) (*models.HostingPackage, error) {
	return nil, errLookupDown
}

type errUsers struct{}

func (errUsers) FindByID(context.Context, string) (*models.User, error) { return nil, errLookupDown }

func TestCreate_PackageReadErrorStoresNothing(t *testing.T) {
	repo, mock, raw := mockRepo(t)
	defer raw.Close()
	d := createDeps(repo, nil)
	d.Packages = errPkgs{}
	_, err := Create(context.Background(), d, "u1", goodInput(), true)
	require.ErrorIs(t, err, errLookupDown, "a package read error is an internal error, not a gate answer")
	require.NotErrorIs(t, err, ErrShellNotAllowed)
	require.NoError(t, mock.ExpectationsWereMet(), "no transaction opened, no row stored")
}

func TestCreate_UserLookupErrorIsInternal(t *testing.T) {
	repo, mock, raw := mockRepo(t)
	defer raw.Close()
	d := createDeps(repo, nil)
	d.Users = errUsers{}
	_, err := Create(context.Background(), d, "u1", goodInput(), true)
	require.ErrorIs(t, err, errLookupDown)
	require.NotErrorIs(t, err, ErrUserNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}
