// bandwidth.scan_day — runs goaccess against /var/log/nginx/<domain>-access.log.1
// (yesterday's rotated nginx log; logrotate's delaycompress keeps it
// uncompressed) and emits per-domain {bytes_total, requests_total}.
//
// Why .log.1 specifically: rotation runs daily ~00:00 UTC, so a
// scheduled run at ~00:30 UTC sees the prior-day file fully written.
// Scanning the live access.log instead would either double-count
// today (running totals + tomorrow's rerun) or miss the last hour of
// activity (if scanned before midnight).
//
// goaccess output: `-o json` yields a structured object
// whose `general.bandwidth` (total bytes) and `general.total_requests`
// (incl. failed) are what we need. We don't need the full hosts/urls
// breakdown for this M13.1 scope; agent returns just the totals so the
// panel can build per-user / per-month aggregations from cheap rows.
//
// When the GeoLite2 City database CrowdSec downloads is present, the scan
// also returns the day's requests and bytes per country, from goaccess's
// geolocation panel, for the domain Statistics tab.
package commands

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/internal/textcut"

	"git.jabali-panel.com/shukivaknin/jabali2/agentwire"
)

type bandwidthScanDayParams struct {
	// LogDir overrides the default /var/log/nginx for tests. Empty =
	// production default.
	LogDir string `json:"log_dir,omitempty"`
}

// geoIPCityDB is the MaxMind GeoLite2 City database that CrowdSec's
// geoip-enrich parser keeps up to date. The agent runs as root, so it reads
// the root-only file in place. Without it the country list is empty.
var geoIPCityDB = "/var/lib/crowdsec/data/GeoLite2-City.mmdb"

// Seams for tests: the clock that picks "yesterday", and where the scan
// remembers which rotated log it counted for which day.
var (
	bandwidthNow           = time.Now
	bandwidthScanStatePath = "/var/lib/jabali/bandwidth-scan-state.json"
)

// A call scans at most bandwidthScanWorkers logs at once. A log gets
// bandwidthFileTimeout of goaccess time; before it starts the next log, the
// handler stops when less than one such budget plus bandwidthDeadlineSlack is
// left of its own deadline, and reports the rest as pending so the panel calls
// again. Vars so tests can shrink them.
var (
	bandwidthScanWorkers   = 2
	bandwidthFileTimeout   = 90 * time.Second
	bandwidthDeadlineSlack = 5 * time.Second
)

// maxScanCountries caps the countries kept per domain and day. The rest are
// added to "ZZ" with the addresses that have no country, so a busy site does
// not write a row for every country there is.
const maxScanCountries = 30

// unknownCountry is the code for requests whose country is unknown (private
// and unlisted addresses) or that fell outside maxScanCountries.
const unknownCountry = "ZZ"

type bandwidthDomainStats struct {
	Domain        string `json:"domain"`
	BytesTotal    uint64 `json:"bytes_total"`
	RequestsTotal uint64 `json:"requests_total"`
	// Day is the date the traffic occurred (YYYY-MM-DD UTC). Computed
	// as `now-1d` since logrotate runs at 00:00 UTC and we scan .log.1.
	Day string `json:"day"`
	// Countries is the day's traffic per country, most requests first.
	// Empty without the GeoIP database. Its requests are the requests
	// goaccess counts as valid, so they can sum to less than RequestsTotal.
	Countries []bandwidthCountryStats `json:"countries,omitempty"`
}

type bandwidthCountryStats struct {
	// Code is the ISO 3166-1 alpha-2 country code, or unknownCountry.
	Code          string `json:"code"`
	RequestsTotal uint64 `json:"requests_total"`
	BytesTotal    uint64 `json:"bytes_total"`
}

type bandwidthScanDayResponse struct {
	Stats   []bandwidthDomainStats `json:"stats"`
	Skipped []string               `json:"skipped,omitempty"`
	// Pending lists the domains whose log was not scanned because the call
	// ran short of time. The panel calls again; the next call returns the
	// finished ones from its cache and continues with these.
	Pending []string `json:"pending,omitempty"`
}

// goaccessGeneral mirrors the slice of goaccess `-o json`
// output we care about. goaccess ships a stable schema for this
// section across 1.5+; the rest of the JSON document is hosts/urls
// breakdowns we don't need.
type goaccessJSON struct {
	General struct {
		// Some goaccess versions emit numbers as strings inside the
		// JSON; tolerate both via json.Number.
		Bandwidth     json.Number `json:"bandwidth"`
		TotalRequests json.Number `json:"total_requests"`
	} `json:"general"`
	// Geolocation is present only when goaccess ran with a GeoIP
	// database: continents, each with its countries as items.
	Geolocation struct {
		Data []struct {
			Items []goaccessGeoItem `json:"items"`
		} `json:"data"`
	} `json:"geolocation"`
}

type goaccessGeoItem struct {
	// Data is "<code> <name>", e.g. "DE Germany", or "Unknown".
	Data string `json:"data"`
	Hits struct {
		Count json.Number `json:"count"`
	} `json:"hits"`
	Bytes struct {
		Count json.Number `json:"count"`
	} `json:"bytes"`
}

func bandwidthScanDayHandler(ctx context.Context, params json.RawMessage) (any, error) {
	var p bandwidthScanDayParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &agentwire.AgentError{Code: agentwire.CodeInvalidArgument, Message: err.Error()}
		}
	}
	logDir := p.LogDir
	if logDir == "" {
		logDir = "/var/log/nginx"
	}

	// Yesterday in UTC. logrotate's `daily` rotates on calendar day
	// transition; a scan at 00:30 UTC sees yesterday's full file.
	yesterday := bandwidthNow().UTC().AddDate(0, 0, -1).Format("2006-01-02")

	// Rotated logs are <domain>-access.log.1 thanks to delaycompress.
	pattern := filepath.Join(logDir, "*-access.log.1")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, &agentwire.AgentError{
			Code:    agentwire.CodeInternal,
			Message: fmt.Sprintf("glob %s: %v", pattern, err),
		}
	}

	stats := make([]bandwidthDomainStats, 0, len(matches))
	skipped := []string{}
	pending := []string{}

	geoDB := ""
	if fi, err := os.Stat(geoIPCityDB); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
		geoDB = geoIPCityDB
	}

	type job struct {
		file, base, name, id string
		// skipGoaccess: goaccess already timed out on this file today.
		skipGoaccess bool
	}
	var jobs []job

	counted := readScanState()
	cache := readScanCache(yesterday)
	nextState := map[string]scannedLog{}
	nextCache := bandwidthScanCache{Day: yesterday, Files: map[string]cachedScan{}}
	for _, file := range matches {
		base := filepath.Base(file)
		// "<domain>-access.log.1" → "<domain>"
		name := strings.TrimSuffix(base, "-access.log.1")
		if name == "" || name == base {
			skipped = append(skipped, base)
			continue
		}

		// nginx's logrotate has notifempty: after a day without requests
		// the log is not rotated and .log.1 is still the last day that had
		// traffic. A file already counted for an earlier day is not
		// yesterday's; counting it again would add that day's traffic once
		// more every quiet day.
		id := logFileID(file)
		if prev, ok := counted[name]; ok && id != "" && prev.ID == id && prev.Day != yesterday {
			nextState[name] = prev
			continue
		}

		// Counted by an earlier call today (this one ran out of time): hand
		// the result back instead of running goaccess again.
		skip := false
		if c, ok := cache.Files[name]; ok && id != "" && c.ID == id {
			if !c.GoaccessTimedOut {
				stats = append(stats, c.Stats)
				nextCache.Files[name] = c
				nextState[name] = scannedLog{ID: id, Day: yesterday}
				continue
			}
			// goaccess timed out on it earlier: go straight to the
			// streaming pass, and keep the flag if this call does not get
			// to it either.
			skip = true
			nextCache.Files[name] = c
		}
		jobs = append(jobs, job{file, base, name, id, skip})
	}

	var (
		mu   sync.Mutex
		next int
		stop bool
		wg   sync.WaitGroup
	)
	// The reply must reach the panel before the panel's own deadline: work
	// stops bandwidthDeadlineSlack earlier, and workers still running
	// goaccess or the streaming pass are cancelled by this context.
	deadline, hasDeadline := ctx.Deadline()
	if hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-bandwidthDeadlineSlack))
		defer cancel()
	}
	worker := func() {
		defer wg.Done()
		for {
			mu.Lock()
			if stop || next >= len(jobs) {
				mu.Unlock()
				return
			}
			if ctx.Err() != nil || (hasDeadline && time.Until(deadline) < bandwidthFileTimeout+bandwidthDeadlineSlack) {
				stop = true
				mu.Unlock()
				return
			}
			j := jobs[next]
			next++
			mu.Unlock()

			st, timedOut, err := scanLogFile(ctx, j.file, geoDB, j.skipGoaccess)

			mu.Lock()
			switch {
			case err != nil && ctx.Err() != nil:
				// Cut short by the call's own deadline, not a bad log.
				pending = append(pending, j.name)
				stop = true
				if timedOut && j.id != "" {
					nextCache.Files[j.name] = cachedScan{ID: j.id, GoaccessTimedOut: true}
				}
			case err != nil:
				skipped = append(skipped, fmt.Sprintf("%s (err: %v)", j.base, err))
			default:
				st.Domain = j.name
				st.Day = yesterday
				stats = append(stats, st)
				if j.id != "" {
					nextState[j.name] = scannedLog{ID: j.id, Day: yesterday}
					nextCache.Files[j.name] = cachedScan{ID: j.id, Stats: st}
				}
			}
			mu.Unlock()
		}
	}
	for i := 0; i < bandwidthScanWorkers; i++ {
		wg.Add(1)
		go worker()
	}
	wg.Wait()
	for _, j := range jobs[next:] {
		pending = append(pending, j.name)
	}
	sort.Strings(pending)
	sort.Slice(stats, func(i, j int) bool { return stats[i].Domain < stats[j].Domain })

	writeScanState(nextState)
	writeScanCache(nextCache)

	return bandwidthScanDayResponse{Stats: stats, Skipped: skipped, Pending: pending}, nil
}

// bandwidthScanCache holds the results of the day's scanned logs, next to the
// scan state file, so a call that ran out of time is continued, not redone.
type bandwidthScanCache struct {
	Day   string                `json:"day"`
	Files map[string]cachedScan `json:"files"`
}

type cachedScan struct {
	ID    string               `json:"id"`
	Stats bandwidthDomainStats `json:"stats"`
	// GoaccessTimedOut: goaccess timed out on this file and the streaming
	// pass did not finish; Stats is empty. The next call skips goaccess.
	GoaccessTimedOut bool `json:"goaccess_timed_out,omitempty"`
}

func bandwidthScanCachePath() string {
	return strings.TrimSuffix(bandwidthScanStatePath, ".json") + "-results.json"
}

// readScanCache returns the cached results when they are for day, else an
// empty cache.
func readScanCache(day string) bandwidthScanCache {
	var c bandwidthScanCache
	if raw, err := os.ReadFile(bandwidthScanCachePath()); err == nil {
		_ = json.Unmarshal(raw, &c)
	}
	if c.Day != day || c.Files == nil {
		return bandwidthScanCache{Day: day, Files: map[string]cachedScan{}}
	}
	return c
}

// writeScanCache is best effort, like writeScanState: without it the next
// call scans the logs again.
func writeScanCache(c bandwidthScanCache) {
	raw, err := json.Marshal(c)
	if err != nil {
		return
	}
	path := bandwidthScanCachePath()
	tmp := path + ".new"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// scannedLog is the rotated log a scan counted for a domain, and the day it
// was counted for.
type scannedLog struct {
	ID  string `json:"id"`
	Day string `json:"day"`
}

// logFileID identifies one rotated log: device, inode, size and mtime. A
// rotation puts a new file at .log.1, so the ID changes; a day without
// rotation leaves it as it was. "" when the file cannot be read.
func logFileID(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%d", st.Dev, st.Ino, fi.Size(), fi.ModTime().UnixNano())
}

// readScanState returns what the last scans counted; empty when there is no
// state yet (a missing or unreadable file only means the next quiet day may
// be counted once more, as before this check existed).
func readScanState() map[string]scannedLog {
	out := map[string]scannedLog{}
	raw, err := os.ReadFile(bandwidthScanStatePath)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

// writeScanState replaces the state with this scan's domains, so a removed
// domain drops out. Best effort: a failed write is the same as no state.
func writeScanState(state map[string]scannedLog) {
	raw, err := json.Marshal(state)
	if err != nil {
		return
	}
	tmp := bandwidthScanStatePath + ".new"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, bandwidthScanStatePath)
}

// goaccessScanArgs builds the goaccess CLI args for a single access log.
// Extracted so the flag set is unit-testable without the binary present.
//
// goaccess has NO --output-format flag; JSON-to-stdout is `-o json` (`-o`
// takes a format keyword or a filename, e.g. `-o csv`, `-o out.json`).
// `--output-format=json` fatals on goaccess 1.9.x ("unknown option") and
// silently broke the M13.1 bandwidth scan on hosts shipping that version.
//
// geoDB, when set, adds the GeoIP database so the output carries the
// geolocation panel.
//
// No --ignore-crawlers: what is sent to search engines and other bots is
// bandwidth the site used, so it counts toward the package's monthly limit
// like any other response. goaccess.conf leaves ignore-crawlers false.
func goaccessScanArgs(path, geoDB string) []string {
	args := []string{
		path,
		"--log-format=COMBINED",
		"-o", "json",
		"--no-progress",
		"--no-html-last-updated",
	}
	if geoDB != "" {
		args = append(args, "--geoip-database="+geoDB)
	}
	return args
}

// errScanTimeout: goaccess used up its per-log budget while the call still had time.
var errScanTimeout = errors.New("goaccess timed out")

// scanLogFile runs goaccess on one log. With geoDB set and goaccess failing
// (not timing out), it runs again without it: a goaccess built without GeoIP
// support refuses the flag, and the day's totals matter more than its
// countries. A timeout is not retried, since a second run is just as slow;
// the log is counted in Go instead, without countries. skipGoaccess goes
// straight there (goaccess timed out on this file before). timedOut tells the
// caller that goaccess timed out, even when the streaming pass then failed.
func scanLogFile(ctx context.Context, path, geoDB string, skipGoaccess bool) (st bandwidthDomainStats, timedOut bool, err error) {
	if !skipGoaccess {
		st, err = runGoaccessScan(ctx, path, geoDB)
		if err != nil && geoDB != "" && !errors.Is(err, errScanTimeout) && ctx.Err() == nil {
			st, err = runGoaccessScan(ctx, path, "")
		}
		if !errors.Is(err, errScanTimeout) {
			return st, false, err
		}
	}
	st, err = streamScanLogFn(ctx, path)
	return st, true, err
}

// streamScanLogFn is the streaming pass; a var so tests can make it slow.
var streamScanLogFn = streamScanLog

func runGoaccessScan(ctx context.Context, path, geoDB string) (bandwidthDomainStats, error) {
	// Bound the goaccess invocation to bandwidthFileTimeout to prevent a
	// runaway scan holding the agent socket open across timer ticks.
	scanCtx, cancel := context.WithTimeout(ctx, bandwidthFileTimeout)
	defer cancel()

	cmd := execCommandContext(scanCtx, "goaccess", goaccessScanArgs(path, geoDB)...)
	out, err := cmd.Output()
	if err != nil {
		if scanCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			return bandwidthDomainStats{}, errScanTimeout
		}
		// goaccess exits non-zero on parse errors; emit the file basename
		// + truncated stderr so the operator can spot which log is bad.
		var msg string
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			s := string(ee.Stderr)
			if len(s) > 200 {
				s = textcut.Bytes(s, 200)
			}
			msg = fmt.Sprintf("goaccess exit: %v stderr=%s", err, s)
		} else {
			msg = fmt.Sprintf("goaccess: %v", err)
		}
		return bandwidthDomainStats{}, fmt.Errorf("%s", msg)
	}
	return parseGoaccessScan(out)
}

// maxStreamLine bounds how much of one log line the streaming pass keeps.
const maxStreamLine = 64 << 10

// streamScanLog counts a log in one pass: requests, and the sum of
// $body_bytes_sent. The vhosts write nginx's built-in "combined" format (no
// log_format is defined for them, and goaccess is run with COMBINED):
//
//	$remote_addr - $remote_user [$time_local] "$request" $status $body_bytes_sent "$http_referer" "$http_user_agent"
//
// nginx escapes quotes inside the request as \x22, so the first two quotes
// bound the request and the two fields after it are the status and the bytes.
// Lines that do not fit are ignored, as goaccess ignores them. No countries.
// Bounded by ctx.
func streamScanLog(ctx context.Context, path string) (bandwidthDomainStats, error) {
	f, err := os.Open(path)
	if err != nil {
		return bandwidthDomainStats{}, err
	}
	defer f.Close()

	var st bandwidthDomainStats
	r := bufio.NewReaderSize(f, 256<<10)
	var line []byte
	for n := 0; ; n++ {
		if n&0xfff == 0 {
			if err := ctx.Err(); err != nil {
				return bandwidthDomainStats{}, err
			}
		}
		chunk, prefix, err := r.ReadLine()
		if err != nil {
			if err == io.EOF {
				return st, nil
			}
			return bandwidthDomainStats{}, err
		}
		if len(line) < maxStreamLine {
			line = append(line, chunk...)
		}
		if prefix {
			n--
			continue
		}
		if bytes, ok := combinedLineBytes(string(line)); ok {
			st.RequestsTotal++
			st.BytesTotal += bytes
		}
		line = line[:0]
	}
}

// combinedLineBytes returns $body_bytes_sent of one combined-format line.
func combinedLineBytes(line string) (uint64, bool) {
	q1 := strings.IndexByte(line, '"')
	if q1 < 0 {
		return 0, false
	}
	q2 := strings.IndexByte(line[q1+1:], '"')
	if q2 < 0 {
		return 0, false
	}
	f := strings.Fields(line[q1+1+q2+1:])
	if len(f) < 2 {
		return 0, false
	}
	if _, err := strconv.Atoi(f[0]); err != nil {
		return 0, false
	}
	if f[1] == "-" {
		return 0, true
	}
	b, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return b, true
}

// parseGoaccessScan reads the totals, and the countries when present, from
// goaccess's JSON output.
func parseGoaccessScan(out []byte) (bandwidthDomainStats, error) {
	var doc goaccessJSON
	if err := json.Unmarshal(out, &doc); err != nil {
		return bandwidthDomainStats{}, fmt.Errorf("parse goaccess json: %w", err)
	}
	var items []goaccessGeoItem
	for _, c := range doc.Geolocation.Data {
		items = append(items, c.Items...)
	}
	return bandwidthDomainStats{
		BytesTotal:    nonNegative(doc.General.Bandwidth),
		RequestsTotal: nonNegative(doc.General.TotalRequests),
		Countries:     countryStats(items),
	}, nil
}

func nonNegative(n json.Number) uint64 {
	v, _ := n.Int64()
	if v < 0 {
		return 0
	}
	return uint64(v)
}

// countryStats merges goaccess's country items by code, most requests first,
// keeping at most maxScanCountries entries; the rest count as unknownCountry.
func countryStats(items []goaccessGeoItem) []bandwidthCountryStats {
	if len(items) == 0 {
		return nil
	}
	byCode := map[string]*bandwidthCountryStats{}
	for _, it := range items {
		code := geoCountryCode(it.Data)
		c := byCode[code]
		if c == nil {
			c = &bandwidthCountryStats{Code: code}
			byCode[code] = c
		}
		c.RequestsTotal += nonNegative(it.Hits.Count)
		c.BytesTotal += nonNegative(it.Bytes.Count)
	}
	other := byCode[unknownCountry]
	delete(byCode, unknownCountry)
	if other == nil {
		other = &bandwidthCountryStats{Code: unknownCountry}
	}
	list := make([]bandwidthCountryStats, 0, len(byCode)+1)
	for _, c := range byCode {
		list = append(list, *c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].RequestsTotal != list[j].RequestsTotal {
			return list[i].RequestsTotal > list[j].RequestsTotal
		}
		return list[i].Code < list[j].Code
	})
	if len(list) > maxScanCountries-1 {
		for _, c := range list[maxScanCountries-1:] {
			other.RequestsTotal += c.RequestsTotal
			other.BytesTotal += c.BytesTotal
		}
		list = list[:maxScanCountries-1]
	}
	if other.RequestsTotal > 0 || other.BytesTotal > 0 {
		list = append(list, *other)
	}
	return list
}

// geoCountryCode returns the country code that starts a goaccess
// geolocation label ("DE Germany"), or unknownCountry ("Unknown").
func geoCountryCode(label string) string {
	if len(label) >= 3 && label[2] == ' ' && isUpperASCII(label[0]) && isUpperASCII(label[1]) {
		return label[:2]
	}
	return unknownCountry
}

func isUpperASCII(b byte) bool { return b >= 'A' && b <= 'Z' }

func init() {
	Default.Register("bandwidth.scan_day", bandwidthScanDayHandler)
}
