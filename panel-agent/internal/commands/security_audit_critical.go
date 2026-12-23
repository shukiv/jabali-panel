// security_audit_critical — `jabali-agent --audit-critical-filter`, an auditd
// plugin (ADR-0085, "2026-12 lean"). auditd writes every audit record to its
// stdin; the filter copies the events of the critical keys to a root-only
// file, with rate limits, so a tenant that floods audit.log cannot rotate the
// evidence of a real root change away. Only successful changes are copied:
// failed attempts are free for a tenant and stay in audit.log only.
//
// Records are read with parseAuditRecord only. Everything in a record except
// the leading type=/msg=audit(...) tokens and the SYSCALL record's own
// key/uid/exe tokens is tenant-controlled, so the key and the uid come only
// from the SYSCALL record, and later records join an event only by the id in
// their leading msg=audit(...) token.
package commands

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	auditCriticalProbeOutput = "audit-critical-filter ok"
	auditCriticalLogPath     = "/var/log/jabali/audit-critical.log"

	auditCriticalMaxBytes     = 8 << 20 // per file
	auditCriticalKeepRotated  = 4       // .1 .. .4
	auditCriticalWindow       = 60 * time.Second
	auditCriticalUserLimit    = 5  // events per window per non-root uid and program
	auditCriticalRootLimit    = 60 // events per window per root program and key
	auditCriticalMaxBuckets   = 4096
	auditCriticalMaxOpenIDs   = 1024
	auditCriticalReopenPeriod = 60 * time.Second
)

// auditCriticalKeys is the closed set of keys the filter keeps. The scanner
// (security.audit.watch) reads the output file only for these keys.
var auditCriticalKeys = map[string]bool{
	"jabali_identity": true, "jabali_privilege": true, "jabali_login_config": true,
	"jabali_preload": true, "jabali_units": true, "jabali_modules": true,
}

// Overridable in tests.
var (
	auditCriticalPath                = auditCriticalLogPath
	auditCriticalMaxFileBytes        = int64(auditCriticalMaxBytes)
	auditCriticalNow                 = time.Now
	auditCriticalOwnerUID     uint32 = 0
)

type auditCriticalBucket struct {
	uid, exe   string
	key        string // first critical key; root buckets only
	root       bool
	overflow   bool
	count      int
	suppressed int
}

type auditCriticalFilter struct {
	path     string
	maxBytes int64
	ownerUID uint32
	now      func() time.Time
	stderr   io.Writer

	f            *os.File
	size         int64
	lastFailAt   time.Time // last failed open or write, for the retry pause
	failed       bool
	lastCheck    time.Time // last time the open file was compared with the path
	windowEnd    time.Time
	rootBuckets  map[string]*auditCriticalBucket
	userBuckets  map[string]*auditCriticalBucket
	rootOverflow *auditCriticalBucket
	userOverflow *auditCriticalBucket
	open         map[string]bool
	openOrder    []string
}

func newAuditCriticalFilter() *auditCriticalFilter {
	return &auditCriticalFilter{
		path:        auditCriticalPath,
		maxBytes:    auditCriticalMaxFileBytes,
		ownerUID:    auditCriticalOwnerUID,
		now:         auditCriticalNow,
		stderr:      os.Stderr,
		rootBuckets: map[string]*auditCriticalBucket{},
		userBuckets: map[string]*auditCriticalBucket{},
		open:        map[string]bool{},
	}
}

// RunAuditCriticalFilter is `jabali-agent --audit-critical-filter [--probe]`.
// It returns the process exit code.
func RunAuditCriticalFilter(args []string) int {
	if len(args) == 1 && args[0] == "--probe" {
		fmt.Println(auditCriticalProbeOutput)
		return 0
	}
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "usage: jabali-agent --audit-critical-filter [--probe]")
		return 2
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	return newAuditCriticalFilter().run(os.Stdin, sigs)
}

type auditCriticalLine struct {
	text string
	err  error
}

// run reads stdin to EOF (or until SIGTERM/SIGINT) and always returns 0:
// the filter must never be the reason auditd sees a failing plugin.
func (a *auditCriticalFilter) run(in io.Reader, sigs <-chan os.Signal) int {
	lines := make(chan auditCriticalLine, 256)
	go func() {
		br := bufio.NewReaderSize(in, 256<<10)
		for {
			line, err := readAuditLine(br)
			lines <- auditCriticalLine{line, err}
			if err != nil {
				return
			}
		}
	}()
	defer a.close()
	for {
		select {
		case l := <-lines:
			if l.text != "" {
				a.handle(l.text)
			}
			if l.err != nil {
				a.flushSummaries()
				return 0
			}
		case s := <-sigs:
			if s == syscall.SIGHUP {
				a.close()
				continue
			}
			a.flushSummaries()
			return 0
		}
	}
}

func (a *auditCriticalFilter) handle(line string) {
	a.rollWindow()
	typ, id, _, toks, ok := parseAuditRecord(line)
	if !ok {
		return
	}
	if typ == "SYSCALL" {
		if a.open[id] || !a.forwardSyscall(toks) {
			return
		}
		a.markOpen(id)
		a.write(line)
		return
	}
	if !a.open[id] {
		return
	}
	a.write(line)
	if typ == "EOE" {
		a.dropOpen(id)
	}
}

// forwardSyscall: the SYSCALL record succeeded, its key is one of the critical
// keys and the event's bucket still has room in this window.
//
// A failed call (success is not exactly "yes") is neither forwarded nor
// counted: a tenant makes those for free, and they must not use up the
// bucket of a successful change (a setuid helper run by the tenant shows
// uid=tenant, euid=0, success=yes) or create root buckets (a container's root
// without a user namespace fails with EPERM under a tenant-chosen exe).
//
// Successful events are bucketed apart. Root: per program and critical key,
// so one chatty program or area cannot hide another. Any other uid: per uid
// and program; a successful write to these root-owned paths needs a
// privileged binary, so the exe is not tenant-chosen, and the map cap bounds
// the buckets anyway. Each map has its own cap and overflow bucket, so
// non-root keys can never silence root.
func (a *auditCriticalFilter) forwardSyscall(toks []auditTok) bool {
	if auditTokRaw(toks, "success") != "yes" {
		return false
	}
	var key string
	for _, k := range strings.Split(auditTokString(toks, "key"), "\x1f") {
		if auditCriticalKeys[k] {
			key = k
			break
		}
	}
	if key == "" {
		return false
	}
	uid, uidOK := parseAuditUint(auditTokRaw(toks, "uid"))
	exe := auditTokString(toks, "exe")
	var b *auditCriticalBucket
	limit := auditCriticalUserLimit
	if uidOK && uid == 0 {
		limit = auditCriticalRootLimit
		b = bucketIn(&a.rootBuckets, &a.rootOverflow, exe+"\x00"+key,
			&auditCriticalBucket{uid: "0", exe: exe, key: key, root: true},
			&auditCriticalBucket{uid: "overflow-root", root: true, overflow: true})
	} else {
		name := "?"
		if uidOK {
			name = strconv.FormatInt(uid, 10)
		}
		b = bucketIn(&a.userBuckets, &a.userOverflow, name+"\x00"+exe,
			&auditCriticalBucket{uid: name}, &auditCriticalBucket{uid: "overflow", overflow: true})
	}
	b.count++
	if b.count > limit {
		b.suppressed++
		return false
	}
	return true
}

// bucketIn returns the counter for key in m; past auditCriticalMaxBuckets new
// keys share one overflow bucket (created on first use), which has the same
// limit as the buckets of its map.
func bucketIn(m *map[string]*auditCriticalBucket, overflow **auditCriticalBucket, key string, fresh, over *auditCriticalBucket) *auditCriticalBucket {
	if b, ok := (*m)[key]; ok {
		return b
	}
	if len(*m) >= auditCriticalMaxBuckets {
		if *overflow == nil {
			*overflow = over
		}
		return *overflow
	}
	(*m)[key] = fresh
	return fresh
}

func (a *auditCriticalFilter) markOpen(id string) {
	a.open[id] = true
	a.openOrder = append(a.openOrder, id)
	for len(a.openOrder) > auditCriticalMaxOpenIDs {
		delete(a.open, a.openOrder[0])
		a.openOrder = a.openOrder[1:]
	}
}

func (a *auditCriticalFilter) dropOpen(id string) {
	delete(a.open, id)
	for i, v := range a.openOrder {
		if v == id {
			a.openOrder = append(a.openOrder[:i], a.openOrder[i+1:]...)
			break
		}
	}
}

// rollWindow ends the current window when its minute is over, writing one
// summary line per bucket that suppressed anything.
func (a *auditCriticalFilter) rollWindow() {
	now := a.now()
	if a.windowEnd.IsZero() {
		a.windowEnd = now.Add(auditCriticalWindow)
		return
	}
	if now.Before(a.windowEnd) {
		return
	}
	a.flushSummaries()
	a.windowEnd = now.Add(auditCriticalWindow)
}

func (a *auditCriticalFilter) flushSummaries() {
	all := make([]*auditCriticalBucket, 0, len(a.rootBuckets)+len(a.userBuckets)+2)
	for _, m := range []map[string]*auditCriticalBucket{a.rootBuckets, a.userBuckets} {
		for _, b := range m {
			all = append(all, b)
		}
	}
	for _, b := range []*auditCriticalBucket{a.rootOverflow, a.userOverflow} {
		if b != nil {
			all = append(all, b)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].uid != all[j].uid {
			return all[i].uid < all[j].uid
		}
		if all[i].exe != all[j].exe {
			return all[i].exe < all[j].exe
		}
		return all[i].key < all[j].key
	})
	ts := a.now().Unix()
	for _, b := range all {
		if b.suppressed == 0 {
			continue
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "jabali_critical_summary time=%d uid=%s", ts, b.uid)
		if b.root {
			sb.WriteString(" exe=" + strconv.Quote(clampAuditField(b.exe)))
			if b.key != "" {
				sb.WriteString(" key=" + b.key)
			}
		}
		fmt.Fprintf(&sb, " suppressed=%d window=%d", b.suppressed, int(auditCriticalWindow/time.Second))
		a.write(sb.String())
	}
	a.rootBuckets = map[string]*auditCriticalBucket{}
	a.userBuckets = map[string]*auditCriticalBucket{}
	a.rootOverflow, a.userOverflow = nil, nil
}

func (a *auditCriticalFilter) close() {
	if a.f != nil {
		_ = a.f.Close()
		a.f = nil
	}
}

// write appends one line (plus newline) with a single write. When the file
// cannot be opened or written the line is dropped; the open is retried at
// most once per auditCriticalReopenPeriod and the problem is reported once.
func (a *auditCriticalFilter) write(line string) {
	a.dropIfReplaced()
	if a.f == nil {
		if !a.lastFailAt.IsZero() && a.now().Sub(a.lastFailAt) < auditCriticalReopenPeriod {
			return
		}
		if err := a.openFile(); err != nil {
			a.fail("open %s: %v", a.path, err)
			return
		}
	}
	data := []byte(line + "\n")
	if a.size > 0 && a.size+int64(len(data)) > a.maxBytes {
		if err := a.rotate(); err != nil {
			a.fail("rotate %s: %v", a.path, err)
			return
		}
	}
	n, err := a.f.Write(data)
	a.size += int64(n)
	if err != nil {
		a.close()
		a.fail("write %s: %v", a.path, err)
	}
}

// dropIfReplaced closes the open file when the path no longer names it (the
// file was removed, renamed or replaced), so the next step reopens the path
// instead of appending to a dead inode. Checked at most once a minute.
func (a *auditCriticalFilter) dropIfReplaced() {
	if a.f == nil || a.now().Sub(a.lastCheck) < auditCriticalReopenPeriod {
		return
	}
	a.lastCheck = a.now()
	cur, err := os.Lstat(a.path)
	open, err2 := a.f.Stat()
	if err != nil || err2 != nil || !os.SameFile(cur, open) {
		a.close()
	}
}

func (a *auditCriticalFilter) fail(format string, args ...any) {
	a.lastFailAt = a.now()
	if !a.failed {
		a.failed = true
		fmt.Fprintf(a.stderr, "jabali-audit-critical: "+format+"\n", args...)
	}
}

func (a *auditCriticalFilter) openFile() error {
	f, err := os.OpenFile(a.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !st.Mode().IsRegular() || !ok || sys.Uid != a.ownerUID {
		f.Close()
		return errors.New("not a regular file owned by root")
	}
	if st.Mode().Perm()&^0o600 != 0 {
		if err := f.Chmod(0o600); err != nil {
			f.Close()
			return err
		}
	}
	a.f, a.size, a.failed, a.lastCheck = f, st.Size(), false, a.now()
	return nil
}

// rotate shifts audit-critical.log -> .1 -> .2 ... and drops the oldest.
func (a *auditCriticalFilter) rotate() error {
	a.close()
	if err := os.Remove(fmt.Sprintf("%s.%d", a.path, auditCriticalKeepRotated)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for i := auditCriticalKeepRotated - 1; i >= 1; i-- {
		err := os.Rename(fmt.Sprintf("%s.%d", a.path, i), fmt.Sprintf("%s.%d", a.path, i+1))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(a.path, a.path+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return a.openFile()
}
