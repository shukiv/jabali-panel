// security_audit_watch — read-only view of the keyed auditd watches installed
// by install.sh (jabali-watch.rules, ADR-0085 "2026-12 lean").
//
//	security.audit.watch  — events whose SYSCALL record carries one of the
//	                        requested keys, newest first.
//
// Everything in audit.log about a path, program name or working directory is
// tenant-controlled, so records are split with a field tokenizer. key, uid,
// euid, auid, exe and success are read ONLY from the SYSCALL record's own
// tokens, and the event id only from the record's leading msg=audit(...)
// token; a substring match anywhere in the line is never used.
package commands

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

const (
	auditWatchDefaultLimit         = 100
	auditWatchMaxLimit             = 500
	auditWatchMaxWindow            = 7 * 24 * time.Hour
	auditWatchScanCapBytes         = 64 << 20
	auditWatchCriticalScanCapBytes = 48 << 20
	auditWatchMaxFields            = 512 // bytes per returned string
	auditWatchMaxLine              = 64 << 10
	auditWatchMaxPaths             = 20
	auditWatchRotated              = 8 // audit.log.1 .. audit.log.8
)

// auditWatchKeys is the closed set of keys the verb will answer for.
var auditWatchKeys = []string{
	"jabali_identity", "jabali_privilege", "jabali_login_config", "jabali_preload",
	"jabali_cron", "jabali_units", "jabali_modules", "jabali_tmp_exec", "jabali_php_bypass",
}

// Overridable in tests.
var (
	auditWatchLogPath       = auditLogPath
	auditWatchScanCap int64 = auditWatchScanCapBytes
	// audit-critical.log (see security_audit_critical.go) and its own cap.
	auditWatchCriticalPath          = auditCriticalLogPath
	auditWatchCriticalScanCap int64 = auditWatchCriticalScanCapBytes
	auditWatchNow                   = time.Now
	auditWatchLookupUserID          = func(uid string) (string, bool) {
		u, err := user.LookupId(uid)
		if err != nil {
			return "", false
		}
		return u.Username, true
	}
)

// auditWatchExpectedExe maps an exe to the reason it is routine when run by
// root outside a login session.
var auditWatchExpectedExe = map[string]string{
	"/usr/local/bin/jabali-agent": "panel agent",
	"/usr/sbin/useradd":           "account tool",
	"/usr/sbin/usermod":           "account tool",
	"/usr/sbin/userdel":           "account tool",
	"/usr/sbin/groupadd":          "account tool",
	"/usr/sbin/groupdel":          "account tool",
	"/usr/sbin/chpasswd":          "account tool",
	"/usr/bin/systemctl":          "service manager",
	"/usr/lib/systemd/systemd":    "service manager",
	"/usr/sbin/augenrules":        "audit tooling",
	"/usr/bin/dpkg":               "package manager",
	"/usr/bin/apt-get":            "package manager",
}

type auditWatchRequest struct {
	Keys  []string `json:"keys"`
	Since string   `json:"since"`
	Limit *int     `json:"limit"`
}

type auditWatchEvent struct {
	Time           string   `json:"time"`
	Key            string   `json:"key"`
	User           string   `json:"user"`
	UID            int64    `json:"uid"`
	Auid           int64    `json:"auid"`
	Exe            string   `json:"exe"`
	Comm           string   `json:"comm"`
	Paths          []string `json:"paths"`
	Success        bool     `json:"success"`
	Expected       bool     `json:"expected"`
	ExpectedReason string   `json:"expected_reason,omitempty"`

	at     time.Time
	serial int64
}

type auditWatchResponse struct {
	Events    []auditWatchEvent `json:"events"`
	Truncated bool              `json:"truncated"`
	// Limited: more events matched than limit allowed, so the oldest were
	// dropped. A flood of one key (e.g. jabali_tmp_exec) can push other keys
	// out of an all-keys view; narrow the keys to see them.
	Limited bool `json:"limited"`
}

func auditWatchInvalid(msg string) error {
	return &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: msg}
}

func mwAuditWatchHandler(ctx context.Context, raw json.RawMessage) (any, error) {
	var req auditWatchRequest
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, auditWatchInvalid("malformed JSON body")
		}
	}
	now := auditWatchNow().UTC()

	keys := map[string]bool{}
	if len(req.Keys) == 0 {
		for _, k := range auditWatchKeys {
			keys[k] = true
		}
	}
	for _, k := range req.Keys {
		ok := false
		for _, allowed := range auditWatchKeys {
			if k == allowed {
				ok = true
				break
			}
		}
		if !ok {
			return nil, auditWatchInvalid("unknown audit key")
		}
		keys[k] = true
	}

	since := now.Add(-24 * time.Hour)
	if req.Since != "" {
		t, err := time.Parse(time.RFC3339, req.Since)
		if err != nil {
			return nil, auditWatchInvalid("since must be RFC3339")
		}
		since = t.UTC()
	}
	if since.Before(now.Add(-auditWatchMaxWindow)) {
		return nil, auditWatchInvalid("since is older than 7 days")
	}

	limit := auditWatchDefaultLimit
	if req.Limit != nil {
		limit = *req.Limit
		if limit < 1 || limit > auditWatchMaxLimit {
			return nil, auditWatchInvalid("limit must be 1..500")
		}
	}

	events, truncated, limited, err := scanAuditWatch(ctx, keys, since, limit)
	if err != nil {
		return nil, fmt.Errorf("security.audit.watch: %w", err)
	}
	if events == nil {
		events = []auditWatchEvent{}
	}
	return auditWatchResponse{Events: events, Truncated: truncated, Limited: limited}, nil
}

// scanAuditWatch reads audit.log then audit.log.1..8 (newest first) while
// their records can still be inside the window, within the scan cap. For the
// keys the auditd plugin keeps (auditCriticalKeys) it then reads
// audit-critical.log and .1..4, which still hold an event after audit.log has
// rotated it away; an event found in both is returned once.
func scanAuditWatch(ctx context.Context, keys map[string]bool, since time.Time, limit int) ([]auditWatchEvent, bool, bool, error) {
	var all []auditWatchEvent
	truncated, limited := false, false
	cache := map[string]string{}
	seen := map[string]bool{}
	add := func(evs []auditWatchEvent, evicted, dedupe bool) {
		if evicted {
			limited = true
		}
		for _, e := range evs {
			id := fmt.Sprintf("%d:%d", e.at.UnixNano(), e.serial)
			if dedupe && seen[id] {
				continue
			}
			seen[id] = true
			all = append(all, e)
		}
		sort.SliceStable(all, func(a, b int) bool {
			if !all[a].at.Equal(all[b].at) {
				return all[a].at.After(all[b].at)
			}
			return all[a].serial > all[b].serial
		})
		if len(all) > limit {
			all = all[:limit]
			limited = true
		}
	}

	paths := make([]string, 0, auditWatchRotated+1)
	for i := 0; i <= auditWatchRotated; i++ {
		p := auditWatchLogPath
		if i > 0 {
			p = fmt.Sprintf("%s.%d", auditWatchLogPath, i)
		}
		paths = append(paths, p)
	}
	truncated, err := scanAuditWatchFiles(ctx, paths, auditWatchScanCap, keys, since, limit, cache, func(evs []auditWatchEvent, evicted bool) {
		add(evs, evicted, false)
	})
	if err != nil {
		return nil, false, false, err
	}

	critical := false
	for k := range keys {
		if auditCriticalKeys[k] {
			critical = true
			break
		}
	}
	if critical {
		paths = paths[:0]
		for i := 0; i <= auditCriticalKeepRotated; i++ {
			p := auditWatchCriticalPath
			if i > 0 {
				p = fmt.Sprintf("%s.%d", auditWatchCriticalPath, i)
			}
			paths = append(paths, p)
		}
		// Its own cap: hitting it is not the audit.log "truncated" case.
		_, err := scanAuditWatchFiles(ctx, paths, auditWatchCriticalScanCap, keys, since, limit, cache, func(evs []auditWatchEvent, evicted bool) {
			add(evs, evicted, true)
		})
		if err != nil {
			return nil, false, false, err
		}
	}
	return all, truncated, limited, nil
}

// scanAuditWatchFiles scans paths (newest first) within capBytes, handing each
// file's events to add. A missing file is skipped. A rotated file's mtime is
// its newest record: older than the window means this and every older file is
// outside it. It reports whether the cap cut a file short.
func scanAuditWatchFiles(ctx context.Context, paths []string, capBytes int64, keys map[string]bool, since time.Time, limit int, cache map[string]string, add func([]auditWatchEvent, bool)) (bool, error) {
	truncated := false
	remaining := capBytes
	for i, p := range paths {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		f, err := os.Open(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return false, fmt.Errorf("open %s: %w", p, err)
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return false, fmt.Errorf("stat %s: %w", p, err)
		}
		if i > 0 && st.ModTime().Before(since) {
			f.Close()
			break
		}
		size := st.Size()
		skipPartial := false
		if size > remaining {
			// Cap hit: read only the newest part of this file.
			if _, err := f.Seek(size-remaining, io.SeekStart); err != nil {
				f.Close()
				return false, fmt.Errorf("seek %s: %w", p, err)
			}
			size = remaining
			truncated = true
			skipPartial = true
		}
		remaining -= size
		evs, evicted, err := scanAuditWatchFile(ctx, io.LimitReader(f, size), skipPartial, keys, since, cache, limit)
		f.Close()
		if err != nil {
			return false, err
		}
		add(evs, evicted)
		if remaining <= 0 {
			break
		}
	}
	return truncated, nil
}

type auditWatchGroup struct {
	ev    auditWatchEvent
	cwd   string
	paths []auditWatchPath
}

type auditWatchPath struct{ name, nametype string }

// scanAuditWatchFile returns the matched events of one file. Records are
// chronological, so only the newest 2*limit groups are kept (a flood of one
// key cannot grow memory without bound); evicted reports that older ones were
// dropped.
func scanAuditWatchFile(ctx context.Context, r io.Reader, skipPartial bool, keys map[string]bool, since time.Time, cache map[string]string, limit int) ([]auditWatchEvent, bool, error) {
	br := bufio.NewReaderSize(r, 256<<10)
	groups := map[string]*auditWatchGroup{}
	var order []string // group ids, oldest first
	evicted := false
	first := true
	n := 0
	for {
		line, err := readAuditLine(br)
		// After a mid-file seek the first line is a fragment: drop it.
		if line != "" && !(first && skipPartial) {
			if id := handleAuditWatchLine(line, groups, keys, since, cache); id != "" {
				order = append(order, id)
				if len(order) > 2*limit {
					delete(groups, order[0])
					order = order[1:]
					evicted = true
				}
			}
		}
		first = false
		if n++; n%4096 == 0 {
			if cerr := ctx.Err(); cerr != nil {
				return nil, false, cerr
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, false, fmt.Errorf("read audit log: %w", err)
		}
	}
	out := make([]auditWatchEvent, 0, len(groups))
	for _, g := range groups {
		out = append(out, finishAuditWatchGroup(g))
	}
	return out, evicted, nil
}

// readAuditLine returns one line (without newline), dropping bytes beyond
// auditWatchMaxLine. It returns io.EOF together with the final partial line.
func readAuditLine(br *bufio.Reader) (string, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(buf) < auditWatchMaxLine {
			buf = append(buf, chunk...)
		}
		if err != nil {
			return string(buf), err
		}
		if !isPrefix {
			return string(buf), nil
		}
	}
}

// handleAuditWatchLine folds one record into groups. It returns the id of a
// group it just created, else "".
func handleAuditWatchLine(line string, groups map[string]*auditWatchGroup, keys map[string]bool, since time.Time, cache map[string]string) string {
	typ, id, ts, toks, ok := parseAuditRecord(line)
	if !ok {
		return ""
	}
	switch typ {
	case "SYSCALL":
		if _, dup := groups[id]; dup || ts.Before(since) {
			return ""
		}
		matched := ""
		for _, k := range strings.Split(auditTokString(toks, "key"), "\x1f") {
			if keys[k] {
				matched = k
				break
			}
		}
		if matched == "" {
			return ""
		}
		groups[id] = &auditWatchGroup{ev: buildAuditWatchEvent(toks, matched, ts, id, cache)}
		return id
	case "CWD":
		if g := groups[id]; g != nil {
			g.cwd = auditTokString(toks, "cwd")
		}
	case "PATH":
		if g := groups[id]; g != nil && len(g.paths) < 4*auditWatchMaxPaths {
			g.paths = append(g.paths, auditWatchPath{
				name:     auditTokString(toks, "name"),
				nametype: auditTokString(toks, "nametype"),
			})
		}
	}
	return ""
}

func buildAuditWatchEvent(toks []auditTok, key string, ts time.Time, id string, cache map[string]string) auditWatchEvent {
	ev := auditWatchEvent{
		Time: ts.UTC().Format(time.RFC3339),
		Key:  clampAuditField(key),
		at:   ts,
	}
	if i := strings.LastIndexByte(id, ':'); i >= 0 {
		ev.serial, _ = strconv.ParseInt(id[i+1:], 10, 64)
	}
	uid, uidOK := parseAuditUint(auditTokRaw(toks, "uid"))
	auid, auidOK := parseAuditUint(auditTokRaw(toks, "auid"))
	euid, euidOK := parseAuditUint(auditTokRaw(toks, "euid"))
	ev.UID, ev.Auid = uid, auid
	ev.Exe = clampAuditField(auditTokString(toks, "exe"))
	ev.Comm = clampAuditField(auditTokString(toks, "comm"))
	ev.Success = auditTokRaw(toks, "success") == "yes"

	// User: ENRICHED UID="name" when present, else resolve the numeric uid.
	name := auditTokString(toks, "UID")
	if name == "" || name == "unset" {
		name = ""
		if uidOK {
			s := strconv.FormatInt(uid, 10)
			if c, ok := cache[s]; ok {
				name = c
			} else if u, ok := auditWatchLookupUserID(s); ok {
				name, cache[s] = u, u
			} else {
				name, cache[s] = s, s
			}
		}
	}
	ev.User = clampAuditField(name)

	// expected: root (uid and euid) outside a login session running a known
	// system tool. A missing field proves nothing, so it is never expected.
	euidFine := !hasAuditTok(toks, "euid") || (euidOK && euid == 0)
	if uidOK && auidOK && uid == 0 && auid == auditUnsetAuid && euidFine {
		if reason, ok := auditWatchExpectedExe[auditTokString(toks, "exe")]; ok {
			ev.Expected = true
			ev.ExpectedReason = reason
		}
	}
	return ev
}

func finishAuditWatchGroup(g *auditWatchGroup) auditWatchEvent {
	ev := g.ev
	var main, parents []string
	seen := map[string]bool{}
	for _, p := range g.paths {
		name := p.name
		if name == "" || name == "(null)" {
			continue
		}
		if !strings.HasPrefix(name, "/") && g.cwd != "" {
			name = path.Join(g.cwd, name)
		}
		name = clampAuditField(name)
		if seen[name] {
			continue
		}
		seen[name] = true
		if p.nametype == "PARENT" {
			parents = append(parents, name)
		} else {
			main = append(main, name)
		}
	}
	paths := main
	if len(paths) == 0 {
		paths = parents
	}
	if len(paths) > auditWatchMaxPaths {
		paths = paths[:auditWatchMaxPaths]
	}
	if paths == nil {
		paths = []string{}
	}
	ev.Paths = paths
	return ev
}

type auditTok struct {
	key, val string
	quoted   bool
}

// tokenizeAuditRecord splits a record into key=value tokens. Separators are
// space, tab and the ENRICHED 0x1d; a value starting with " runs to the next
// ". A token without "=" is dropped.
func tokenizeAuditRecord(line string) []auditTok {
	var toks []auditTok
	isSep := func(c byte) bool { return c == ' ' || c == '\t' || c == 0x1d }
	i, n := 0, len(line)
	for i < n {
		for i < n && isSep(line[i]) {
			i++
		}
		start := i
		for i < n && !isSep(line[i]) && line[i] != '=' {
			i++
		}
		if i >= n || line[i] != '=' {
			continue
		}
		key := line[start:i]
		i++
		if i < n && line[i] == '"' {
			rest := line[i+1:]
			if j := strings.IndexByte(rest, '"'); j >= 0 {
				toks = append(toks, auditTok{key, rest[:j], true})
				i += 1 + j + 1
			} else {
				toks = append(toks, auditTok{key, rest, true})
				i = n
			}
			for i < n && !isSep(line[i]) {
				i++
			}
			continue
		}
		s := i
		for i < n && !isSep(line[i]) {
			i++
		}
		toks = append(toks, auditTok{key, line[s:i], false})
	}
	return toks
}

// parseAuditRecord accepts only `[node=X] type=T msg=audit(SEC.MS:SERIAL):`
// at the start of the line; the id never comes from anywhere else.
func parseAuditRecord(line string) (typ, id string, ts time.Time, toks []auditTok, ok bool) {
	toks = tokenizeAuditRecord(line)
	if len(toks) > 0 && toks[0].key == "node" {
		toks = toks[1:]
	}
	if len(toks) < 2 || toks[0].key != "type" || toks[1].key != "msg" || toks[0].quoted || toks[1].quoted {
		return "", "", time.Time{}, nil, false
	}
	v := toks[1].val
	if !strings.HasPrefix(v, "audit(") || !strings.HasSuffix(v, "):") {
		return "", "", time.Time{}, nil, false
	}
	id = v[len("audit(") : len(v)-2]
	stamp, serial, found := strings.Cut(id, ":")
	if !found {
		return "", "", time.Time{}, nil, false
	}
	secs, frac, _ := strings.Cut(stamp, ".")
	sec, err := strconv.ParseInt(secs, 10, 64)
	if err != nil {
		return "", "", time.Time{}, nil, false
	}
	if _, err := strconv.ParseInt(serial, 10, 64); err != nil {
		return "", "", time.Time{}, nil, false
	}
	var nsec int64
	if frac != "" {
		if len(frac) > 9 {
			frac = frac[:9]
		}
		f, err := strconv.ParseInt(frac, 10, 64)
		if err != nil {
			return "", "", time.Time{}, nil, false
		}
		for k := len(frac); k < 9; k++ {
			f *= 10
		}
		nsec = f
	}
	return toks[0].val, id, time.Unix(sec, nsec).UTC(), toks[2:], true
}

func hasAuditTok(toks []auditTok, key string) bool {
	for _, t := range toks {
		if t.key == key {
			return true
		}
	}
	return false
}

// auditTokRaw returns the first token's value as logged.
func auditTokRaw(toks []auditTok, key string) string {
	for _, t := range toks {
		if t.key == key {
			return t.val
		}
	}
	return ""
}

// auditTokString returns the first token's value decoded: quoted values are
// plain, unquoted all-hex values (how auditd logs anything with spaces,
// quotes or control bytes) are hex-decoded.
func auditTokString(toks []auditTok, key string) string {
	for _, t := range toks {
		if t.key != key {
			continue
		}
		if t.quoted {
			return t.val
		}
		if len(t.val) >= 2 && len(t.val)%2 == 0 {
			if b, err := hex.DecodeString(t.val); err == nil {
				return string(b)
			}
		}
		return t.val
	}
	return ""
}

func parseAuditUint(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, false
	}
	return int64(v), true
}

// clampAuditField makes s printable, valid UTF-8 and at most 512 bytes.
func clampAuditField(s string) string {
	s = strings.ToValidUTF8(s, "?")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
	if len(s) <= auditWatchMaxFields {
		return s
	}
	cut := auditWatchMaxFields
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func init() {
	Default.Register("security.audit.watch", mwAuditWatchHandler)
}
