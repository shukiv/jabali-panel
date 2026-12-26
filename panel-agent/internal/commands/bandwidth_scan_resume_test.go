package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// resumeEnv points the scan at a temp log dir and state, with small budgets
// and a fake goaccess. fake builds the command for one log.
func resumeEnv(t *testing.T, fake func(ctx context.Context, args []string) *exec.Cmd) (dir string) {
	t.Helper()
	dir = t.TempDir()
	prevState, prevNow, prevExec := bandwidthScanStatePath, bandwidthNow, execCommandContext
	prevTO, prevSlack, prevGeo := bandwidthFileTimeout, bandwidthDeadlineSlack, geoIPCityDB
	bandwidthScanStatePath = filepath.Join(t.TempDir(), "state.json")
	bandwidthNow = func() time.Time { return time.Date(2026, 12, 25, 0, 30, 0, 0, time.UTC) }
	bandwidthFileTimeout, bandwidthDeadlineSlack = 200*time.Millisecond, 100*time.Millisecond
	geoIPCityDB = filepath.Join(t.TempDir(), "none.mmdb")
	execCommandContext = func(ctx context.Context, _ string, args ...string) *exec.Cmd { return fake(ctx, args) }
	t.Cleanup(func() {
		bandwidthScanStatePath, bandwidthNow, execCommandContext = prevState, prevNow, prevExec
		bandwidthFileTimeout, bandwidthDeadlineSlack, geoIPCityDB = prevTO, prevSlack, prevGeo
	})
	return dir
}

func scanDir(t *testing.T, ctx context.Context, dir string) bandwidthScanDayResponse {
	t.Helper()
	params, _ := json.Marshal(bandwidthScanDayParams{LogDir: dir})
	out, err := bandwidthScanDayHandler(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	return out.(bandwidthScanDayResponse)
}

const okJSON = `{"general": {"total_requests": 9, "bandwidth": 900}}`

// A goaccess that takes 100 ms, 50 logs and a 1 s deadline: the reply carries
// the logs finished before the deadline and lists the rest as pending; a
// second call returns those from the cache plus the rest.
func TestBandwidthScanDay_PartialThenResume(t *testing.T) {
	dir := resumeEnv(t, func(ctx context.Context, _ []string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "sleep 0.1; printf '%s' '"+okJSON+"'")
	})
	for i := 0; i < 50; i++ {
		mustWriteFile(t, filepath.Join(dir, fmt.Sprintf("d%02d.example-access.log.1", i)), []byte("x\n"))
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	first := scanDir(t, ctx, dir)
	if len(first.Stats) == 0 || len(first.Pending) == 0 {
		t.Fatalf("first call: %d stats, %d pending; want both non-empty", len(first.Stats), len(first.Pending))
	}
	if len(first.Stats)+len(first.Pending) != 50 {
		t.Fatalf("first call: %d stats + %d pending != 50", len(first.Stats), len(first.Pending))
	}
	if len(first.Skipped) != 0 {
		t.Fatalf("skipped = %v", first.Skipped)
	}

	// Calls with a fresh deadline until nothing is pending; every call must
	// return at least what the one before returned.
	prev := len(first.Stats)
	var last bandwidthScanDayResponse
	for i := 0; i < 10; i++ {
		ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
		last = scanDir(t, ctx2, dir)
		cancel2()
		if len(last.Stats) < prev {
			t.Fatalf("call %d returned %d stats after %d: cached results were lost", i+2, len(last.Stats), prev)
		}
		prev = len(last.Stats)
		if len(last.Pending) == 0 {
			break
		}
	}
	if len(last.Pending) != 0 || len(last.Stats) != 50 {
		t.Fatalf("after resuming: %d stats, pending %v; want 50 and none", len(last.Stats), last.Pending)
	}
	for _, s := range last.Stats {
		if s.Day != "2026-12-24" || s.BytesTotal != 900 {
			t.Fatalf("stat %+v", s)
		}
	}
}

// A second call that finds everything cached runs no goaccess at all.
func TestBandwidthScanDay_CachedResultsNeedNoGoaccess(t *testing.T) {
	calls := 0
	dir := resumeEnv(t, func(ctx context.Context, _ []string) *exec.Cmd {
		calls++
		return exec.CommandContext(ctx, "printf", "%s", okJSON)
	})
	mustWriteFile(t, filepath.Join(dir, "a.example-access.log.1"), []byte("x\n"))
	scanDir(t, context.Background(), dir)
	got := scanDir(t, context.Background(), dir)
	if calls != 1 || len(got.Stats) != 1 {
		t.Fatalf("goaccess ran %d times, %d stats; want 1 and 1", calls, len(got.Stats))
	}
}

// A goaccess that times out is not run again without GeoIP; the log is
// counted by the streaming pass (combined format, request and body bytes).
func TestBandwidthScanDay_TimeoutIsCountedInGo(t *testing.T) {
	runs := 0
	dir := resumeEnv(t, func(ctx context.Context, _ []string) *exec.Cmd {
		runs++
		return exec.CommandContext(ctx, "sleep", "5")
	})
	geoIPCityDB = filepath.Join(t.TempDir(), "GeoLite2-City.mmdb")
	mustWriteFile(t, geoIPCityDB, []byte("db"))
	logText := strings.Join([]string{
		`1.2.3.4 - - [24/Dec/2026:10:00:00 +0000] "GET / HTTP/1.1" 200 1000 "-" "ua \x22q\x22 x"`,
		`1.2.3.4 - - [24/Dec/2026:10:00:01 +0000] "GET /a \x22b\x22 HTTP/1.1" 304 0 "http://r/" "ua"`,
		`5.6.7.8 - - [24/Dec/2026:10:00:02 +0000] "POST /x HTTP/1.1" 200 234 "-" "ua"`,
		`garbage line`,
		``,
	}, "\n")
	mustWriteFile(t, filepath.Join(dir, "big.example-access.log.1"), []byte(logText))

	got := scanDir(t, context.Background(), dir)
	if runs != 1 {
		t.Fatalf("goaccess ran %d times, want 1 (no retry without GeoIP after a timeout)", runs)
	}
	if len(got.Skipped) != 0 || len(got.Pending) != 0 || len(got.Stats) != 1 {
		t.Fatalf("response %+v", got)
	}
	st := got.Stats[0]
	if st.RequestsTotal != 3 || st.BytesTotal != 1234 || len(st.Countries) != 0 || st.Domain != "big.example" {
		t.Fatalf("stat %+v, want 3 requests, 1234 bytes, no countries", st)
	}
}

// An error that is not a timeout still retries once without GeoIP.
func TestBandwidthScanDay_ErrorRetriesWithoutGeoIP(t *testing.T) {
	var withGeo []bool
	dir := resumeEnv(t, func(ctx context.Context, args []string) *exec.Cmd {
		geo := false
		for _, a := range args {
			geo = geo || strings.HasPrefix(a, "--geoip-database=")
		}
		withGeo = append(withGeo, geo)
		if geo {
			return exec.CommandContext(ctx, "false")
		}
		return exec.CommandContext(ctx, "printf", "%s", okJSON)
	})
	geoIPCityDB = filepath.Join(t.TempDir(), "GeoLite2-City.mmdb")
	mustWriteFile(t, geoIPCityDB, []byte("db"))
	mustWriteFile(t, filepath.Join(dir, "a.example-access.log.1"), []byte("x\n"))
	got := scanDir(t, context.Background(), dir)
	if len(got.Stats) != 1 || len(withGeo) != 2 || !withGeo[0] || withGeo[1] {
		t.Fatalf("stats %d, geo flags %v; want one stat from a second run without GeoIP", len(got.Stats), withGeo)
	}
}

// At most two goaccess run at once.
func TestBandwidthScanDay_AtMostTwoAtOnce(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "marks")
	dir := resumeEnv(t, func(ctx context.Context, _ []string) *exec.Cmd {
		script := fmt.Sprintf("printf + >> %s; sleep 0.05; printf - >> %s; printf '%%s' '%s'", mark, mark, okJSON)
		return exec.CommandContext(ctx, "sh", "-c", script)
	})
	for i := 0; i < 8; i++ {
		mustWriteFile(t, filepath.Join(dir, fmt.Sprintf("d%d.example-access.log.1", i)), []byte("x\n"))
	}
	got := scanDir(t, context.Background(), dir)
	if len(got.Stats) != 8 {
		t.Fatalf("%d stats, want 8 (skipped %v)", len(got.Stats), got.Skipped)
	}
	raw, err := os.ReadFile(mark)
	if err != nil {
		t.Fatal(err)
	}
	cur, peak := 0, 0
	for _, c := range string(raw) {
		if c == '+' {
			cur++
		} else {
			cur--
		}
		peak = max(peak, cur)
	}
	if peak != 2 {
		t.Fatalf("peak concurrency %d, want 2", peak)
	}
}
