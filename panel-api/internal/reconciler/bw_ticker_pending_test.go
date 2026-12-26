package reconciler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// bwSeqAgent answers bandwidth.scan_day with the next reply in the list; the
// last one repeats.
type bwSeqAgent struct {
	mu      sync.Mutex
	replies []string
	calls   int
	// callDeadlines is how long each call's context had left.
	callDeadlines []time.Duration
}

func (a *bwSeqAgent) Call(ctx context.Context, _ string, _ any) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if dl, ok := ctx.Deadline(); ok {
		a.callDeadlines = append(a.callDeadlines, time.Until(dl))
	}
	i := min(a.calls, len(a.replies)-1)
	a.calls++
	return json.RawMessage(a.replies[i]), nil
}

func bwReply(pending []string, domains ...string) string {
	stats := []map[string]any{}
	for _, d := range domains {
		stats = append(stats, map[string]any{"domain": d, "bytes_total": 10, "requests_total": 1, "day": "2026-12-24"})
	}
	raw, _ := json.Marshal(map[string]any{"stats": stats, "pending": pending})
	return string(raw)
}

// bwStrictRepo fails the test when a write comes with an expired context, or
// with the agent call's 2-minute context instead of a store context of its own.
type bwStrictRepo struct {
	repository.BWDailyRepository
	t       *testing.T
	mu      sync.Mutex
	upserts []models.BWDaily
}

func (r *bwStrictRepo) check(ctx context.Context) {
	r.t.Helper()
	if err := ctx.Err(); err != nil {
		r.t.Errorf("repo called with an expired context: %v", err)
	}
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > bwScanStoreTimeout+time.Second {
		r.t.Errorf("repo context has deadline %v (ok=%v), want its own %v", time.Until(dl), ok, bwScanStoreTimeout)
	}
}

func (r *bwStrictRepo) Upsert(ctx context.Context, row *models.BWDaily) error {
	r.check(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upserts = append(r.upserts, *row)
	return nil
}

func (r *bwStrictRepo) ReplaceCountriesForDay(ctx context.Context, _ string, _ time.Time, _ []models.BWDailyCountry) error {
	r.check(ctx)
	return nil
}

type bwStrictDomains struct {
	repository.DomainRepository
	t *testing.T
}

func (d *bwStrictDomains) FindByName(ctx context.Context, name string) (*models.Domain, error) {
	if err := ctx.Err(); err != nil {
		d.t.Errorf("domain lookup with an expired context: %v", err)
	}
	return &models.Domain{ID: "id-" + name, Name: name}, nil
}

// pending=[b,c] then pending=[]: two calls, every returned stat stored.
func TestScanBandwidth_CallsAgainWhilePending(t *testing.T) {
	ag := &bwSeqAgent{replies: []string{bwReply([]string{"b", "c"}, "a"), bwReply(nil, "a", "b", "c")}}
	bw := &bwStrictRepo{t: t}
	scanBandwidth(context.Background(), ag, &bwStrictDomains{t: t}, bw, slog.Default())

	if ag.calls != 2 {
		t.Fatalf("agent called %d times, want 2", ag.calls)
	}
	seen := map[string]bool{}
	for _, u := range bw.upserts {
		seen[u.DomainID] = true
	}
	for _, d := range []string{"id-a", "id-b", "id-c"} {
		if !seen[d] {
			t.Errorf("no row stored for %s; stored %v", d, seen)
		}
	}
	// Each call has a full 2-minute budget of its own.
	for i, d := range ag.callDeadlines {
		if d < bwScanCallTimeout-5*time.Second {
			t.Errorf("call %d had only %v left", i+1, d)
		}
	}
}

// A first reply that is partial is stored even when the next call fails.
func TestScanBandwidth_PartialReplyStoredWhenNextCallFails(t *testing.T) {
	prev := bwScanErrorPause
	bwScanErrorPause = 0
	t.Cleanup(func() { bwScanErrorPause = prev })
	ag := &failSecondAgent{first: bwReply([]string{"b"}, "a")}
	bw := &bwStrictRepo{t: t}
	scanBandwidth(context.Background(), ag, &bwStrictDomains{t: t}, bw, slog.Default())
	if len(bw.upserts) != 1 || bw.upserts[0].DomainID != "id-a" {
		t.Fatalf("upserts = %+v, want the first reply's domain", bw.upserts)
	}
}

type failSecondAgent struct {
	first string
	n     int
}

func (a *failSecondAgent) Call(context.Context, string, any) (json.RawMessage, error) {
	a.n++
	if a.n == 1 {
		return json.RawMessage(a.first), nil
	}
	return nil, fmt.Errorf("agent down")
}

// An agent that always has something pending is asked at most 10 times.
func TestScanBandwidth_StopsAfterTenCalls(t *testing.T) {
	ag := &bwSeqAgent{replies: []string{bwReply([]string{"x"}, "a")}}
	bw := &bwStrictRepo{t: t}
	scanBandwidth(context.Background(), ag, &bwStrictDomains{t: t}, bw, slog.Default())
	if ag.calls != 10 {
		t.Fatalf("agent called %d times, want 10", ag.calls)
	}
}

// bwErrFirstAgent fails the first call and answers the next ones.
type bwErrFirstAgent struct {
	calls int
	reply string
}

func (a *bwErrFirstAgent) Call(context.Context, string, any) (json.RawMessage, error) {
	a.calls++
	if a.calls == 1 {
		return nil, context.DeadlineExceeded
	}
	return json.RawMessage(a.reply), nil
}

// A failed call does not end the run: the next call goes on and its stats are stored.
func TestScanBandwidth_FailedCallDoesNotEndRun(t *testing.T) {
	prev := bwScanErrorPause
	bwScanErrorPause = 0
	t.Cleanup(func() { bwScanErrorPause = prev })

	ag := &bwErrFirstAgent{reply: bwReply(nil, "a")}
	bw := &bwStrictRepo{t: t}
	scanBandwidth(context.Background(), ag, &bwStrictDomains{t: t}, bw, slog.Default())
	if ag.calls != 2 {
		t.Fatalf("agent called %d times, want 2", ag.calls)
	}
	if len(bw.upserts) != 1 || bw.upserts[0].DomainID != "id-a" {
		t.Fatalf("upserts = %+v, want the second call's domain", bw.upserts)
	}
}
