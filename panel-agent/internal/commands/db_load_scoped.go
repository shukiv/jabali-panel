package commands

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbreserve"
	"git.jabali-panel.com/shukivaknin/jabali2/internal/dbshadow"
)

// JAB-239: tenant SQL restores used to pipe the dump straight into the
// mariadb client running as ROOT — every statement in a tenant-supplied
// dump executed with full privileges on both the database (cross-DB
// reads/writes, CREATE USER, GRANT) and the host (the client's \!
// shell escape gives a root shell). This file loads dumps through a
// db-scoped MariaDB account running as an unprivileged OS user instead:
//
//   - a per-database shadow account jb_s_<db>@localhost is (re)created
//     and UNLOCKED with a fresh random password, GRANTed ALL PRIVILEGES
//     on exactly the target database (no GRANT OPTION, no SUPER/
//     SET_USER_ID), and the load runs as that account. After every
//     load, success or failure, the account is LOCKED again with a new
//     random password, so it can log in only while a load runs. A
//     per-database lock holds from provision to re-lock; the agent also
//     locks every existing jb_s_ account once at start;
//   - the account is durable (not dropped after the load): panel dumps
//     carry --routines --triggers --events, and those objects execute
//     with their DEFINER's privileges — pointing them at a dropped
//     account would break the app at runtime (error 1449). A locked
//     DEFINER still runs them. db.drop removes the shadow alongside
//     the database;
//   - DEFINER=`u`@`h` clauses in the stream are rewritten to the
//     shadow account. The shadow has privileges on this database only,
//     so a SQL SECURITY DEFINER object can't exceed tenant scope, and
//     cross-database views die at execution time — exactly what a
//     tenant-scoped restore should do. (cPanel-style restores rewrite
//     DEFINER for the same reason.)
//   - the client runs with the target OS user's UID/GID set directly
//     on the child process (SysProcAttr.Credential — no sudo, which
//     would scrub MYSQL_PWD under env_reset), with only PATH and the
//     password in its environment, in its own process group that is
//     killed when the load ends (see scopedClientCmd);
//   - the client runs with --sandbox, so its own commands (\!, source,
//     tee, ...) are refused, and --local-infile=0, so LOAD DATA LOCAL
//     cannot make it read a file. A dump that uses them fails.

// scopedRestoreOSUser is the OS account the mariadb client runs as.
const scopedRestoreOSUser = "nobody"

// definerClauseRegex matches ` DEFINER=`user`@`host“ including the
// versioned-comment form mysqldump/mariadb-dump emit for triggers
// (/*!50017 DEFINER=... */). Case-insensitive: dumps write it
// upper-case, hand-made dumps may not.
var definerClauseRegex = regexp.MustCompile("(?i)[ \\t]+DEFINER[ \\t]*=[ \\t]*`[^`]*`@`[^`]*`")

// scopedShadowUser derives the durable per-database shadow account
// name. 5 + 64 chars max — comfortably under MariaDB's 80-char limit.
func scopedShadowUser(dbName string) string {
	return "jb_s_" + dbName
}

// definerRewritingReader wraps a dump stream and rewrites DEFINER
// clauses to the shadow account line by line. Dump files are
// line-oriented and mariadb-dump never splits a DEFINER clause across
// lines, so a line filter is exact for real-world dumps.
type definerRewritingReader struct {
	r    *bufio.Reader
	repl []byte
	buf  []byte // pending output of the current chunk
	err  error  // sticky terminal error (io.EOF included)
}

func newDefinerRewritingReader(r io.Reader, shadowUser string) *definerRewritingReader {
	return &definerRewritingReader{
		r:    bufio.NewReaderSize(r, 1<<20),
		repl: []byte(" DEFINER=`" + shadowUser + "`@`localhost`"),
	}
}

// Read memory is bounded: the stream is read in chunks of at most 1 MiB, one
// line or one piece of a longer line. The regex runs on each chunk. A DEFINER
// clause split across a chunk edge (only possible in a line over 1 MiB) stays
// unrewritten. That is not a boundary: the jb_s_ account cannot create an
// object with another DEFINER, so the server refuses the statement and the
// load fails.
func (s *definerRewritingReader) Read(p []byte) (int, error) {
	for len(s.buf) == 0 && s.err == nil {
		chunk, err := s.r.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull {
			s.err = err
		}
		if len(chunk) > 0 {
			if definerClauseRegex.Match(chunk) {
				s.buf = definerClauseRegex.ReplaceAll(chunk, s.repl)
			} else {
				// Valid until the next read; Read copies it out before then.
				s.buf = chunk
			}
		}
	}
	if len(s.buf) == 0 {
		return 0, s.err
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

// provisionScopedShadow creates (or re-keys) the db-scoped restore account
// and grants it the one database.
func provisionScopedShadow(ctx context.Context, dbName, shadow, pwd string) error {
	if dbreserve.Database(dbName) {
		return fmt.Errorf("refusing to load %q: it is one of this server's own databases", dbName)
	}
	// Hex-only password, regex-validated db name — the interpolated
	// statements can't break out of their quoting. ALTER re-randomizes
	// the password on every restore, so even a captured credential is
	// single-use. A concurrent restore of the same database only
	// re-randomizes the password again — already-established sessions
	// are unaffected, so concurrent loads don't kill each other.
	//
	// The grant names the database with its GRANT wildcards escaped: the
	// dump is tenant content and runs as this account, so an unescaped
	// alice_shop (which also matches aliceXshop) would let it write into a
	// sibling tenant's database.
	prov := fmt.Sprintf(
		"CREATE USER IF NOT EXISTS '%s'@'localhost' IDENTIFIED BY '%s' WITH MAX_USER_CONNECTIONS 4; "+
			"ALTER USER '%s'@'localhost' IDENTIFIED BY '%s' WITH MAX_USER_CONNECTIONS 4 ACCOUNT UNLOCK; "+
			"GRANT ALL PRIVILEGES ON `%s`.* TO '%s'@'localhost';",
		shadow, pwd, shadow, pwd, mariaDBGrantPattern(dbName), shadow)
	if err := mariadbRoot(ctx, prov); err != nil {
		return fmt.Errorf("provision scoped restore account: %w", err)
	}
	// The account outlives each restore, so an earlier restore may have
	// left the unescaped grant behind. Remove it before the dump runs.
	legacy := fmt.Sprintf("REVOKE ALL PRIVILEGES ON `%s`.* FROM '%s'@'localhost'", dbName, shadow)
	if err := mariadbRoot(ctx, legacy); err != nil && !isNoSuchGrant(err.Error()) {
		return fmt.Errorf("remove wildcard grant of scoped restore account: %w", err)
	}
	return nil
}

// mariadbRoot runs a statement as root over the unix socket. Only used
// for the static, operator-side provisioning statements — dump content
// never passes through here. The statement goes on stdin: provisioning
// carries the account's password.
func mariadbRoot(ctx context.Context, stmt string) error {
	cmd := sqlOnStdin(ctx, stmt, "mariadb",
		"--protocol=socket", "--socket=/run/mysqld/mysqld.sock")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Tests inspect the prepared client before running a stub as the test user.
var runScopedMariaDB = (*exec.Cmd).CombinedOutput

// scopedShadowLocks serialises loads of one database, from provision to
// re-lock.
var scopedShadowLocks sync.Map // db name -> chan struct{} (capacity 1)

func lockScopedShadow(ctx context.Context, dbName string) (func(), error) {
	v, _ := scopedShadowLocks.LoadOrStore(dbName, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// lockScopedShadowAccount locks the shadow account again with a fresh random
// password. It runs after every load, whatever the outcome, and must not
// depend on the load's context.
func lockScopedShadowAccount(ctx context.Context, shadow string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	pb := make([]byte, 18)
	if _, err := rand.Read(pb); err != nil {
		return fmt.Errorf("mint lock password: %w", err)
	}
	stmt := fmt.Sprintf("ALTER USER '%s'@'localhost' IDENTIFIED BY '%s' ACCOUNT LOCK",
		shadow, hex.EncodeToString(pb))
	if err := mariadbRoot(ctx, stmt); err != nil {
		return fmt.Errorf("lock scoped restore account: %w", err)
	}
	return nil
}

// LockScopedShadowAccounts locks every existing jb_s_ account once at agent
// start: earlier versions left them unlocked. Best effort; a MariaDB that is
// down does not stop the agent.
func LockScopedShadowAccounts(ctx context.Context, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	list := sqlOnStdin(ctx,
		`SELECT user FROM mysql.user WHERE user LIKE 'jb\_s\_%' AND host='localhost'`,
		"mariadb", "--protocol=socket", "--socket=/run/mysqld/mysqld.sock", "-N", "-B")
	out, err := list.Output()
	if err != nil {
		log.Warn("scoped restore accounts: list failed", "err", err)
		return
	}
	for _, name := range strings.Fields(string(out)) {
		if !dbshadow.ScopedLoadName.MatchString(name) {
			log.Warn("scoped restore accounts: skipping unexpected name")
			continue
		}
		unlock, lerr := lockScopedShadow(ctx, strings.TrimPrefix(name, "jb_s_"))
		if lerr != nil {
			log.Warn("scoped restore accounts: busy", "err", lerr)
			continue
		}
		if err := lockScopedShadowAccount(ctx, name); err != nil {
			log.Warn("scoped restore accounts: lock failed", "account", name, "err", err)
		}
		unlock()
	}
}

// loadMariaDBDumpScoped streams dump into dbName through the db-scoped
// shadow account as an unprivileged OS user. The caller must validate
// dbName with dbRestoreNameRegex or refreshDBNameRE before it is
// interpolated into the GRANT statement and the shadow account name.
// The target database must exist; the callers' reset/create preludes
// handle that.
func loadMariaDBDumpScoped(ctx context.Context, dbName string, dump io.Reader) (retErr error) {
	if dbreserve.Database(dbName) {
		return fmt.Errorf("refusing to load %q: it is one of this server's own databases", dbName)
	}
	shadow := scopedShadowUser(dbName)
	unlock, err := lockScopedShadow(ctx, dbName)
	if err != nil {
		return fmt.Errorf("wait for scoped restore of %s: %w", dbName, err)
	}
	defer unlock()
	pb := make([]byte, 18)
	if _, err := rand.Read(pb); err != nil {
		return fmt.Errorf("mint scoped restore password: %w", err)
	}
	pwd := hex.EncodeToString(pb)
	// Lock the account again whatever happens from here on. A failure is
	// logged and never replaces the load's own error.
	defer func() {
		if err := lockScopedShadowAccount(ctx, shadow); err != nil {
			slog.Error("scoped restore account stays unlocked", "account", shadow, "err", err)
		}
	}()
	if err := provisionScopedShadow(ctx, dbName, shadow, pwd); err != nil {
		return err
	}

	// Resolve the unprivileged OS account the client runs as.
	osUser, err := user.Lookup(scopedRestoreOSUser)
	if err != nil {
		return fmt.Errorf("lookup %s: %w", scopedRestoreOSUser, err)
	}
	uid, err := strconv.ParseUint(osUser.Uid, 10, 32)
	if err != nil {
		return fmt.Errorf("parse %s uid: %w", scopedRestoreOSUser, err)
	}
	gid, err := strconv.ParseUint(osUser.Gid, 10, 32)
	if err != nil {
		return fmt.Errorf("parse %s gid: %w", scopedRestoreOSUser, err)
	}

	// Drop to the unprivileged OS user directly on the child — sudo is
	// deliberately NOT used: env_reset would scrub MYSQL_PWD off the
	// environment (found live during the JAB-239 box verification:
	// "Access denied ... (using password: NO)"). MYSQL_PWD keeps the
	// password off argv (visible in ps to every tenant on the box).
	cmd := scopedClientCmd(ctx,
		&syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}},
		"MYSQL_PWD", pwd, "mariadb",
		"--sandbox", "--local-infile=0",
		"--protocol=socket", "--socket=/run/mysqld/mysqld.sock",
		"--user="+shadow,
		"--database="+dbName)
	cmd.Stdin = newDefinerRewritingReader(dump, shadow)

	unpin := lockForkThread() // see lockForkThread: Pdeathsig needs the forking thread alive
	out, err := runScopedMariaDB(cmd)
	unpin()
	scopedClientDone(cmd)
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
