// Package reconciler — daily bandwidth scan ticker (M13.1).
//
// Calls the agent's bandwidth.scan_day at 00:30 UTC daily, parses the
// per-domain {bytes, requests, day} stats, looks each domain name up in
// the panel DB, and upserts a row into bw_daily keyed by (domain_id,
// day). Non-existent domains in the agent response (e.g. logs left
// behind by a recently-deleted domain whose nginx site hasn't been
// pruned yet) are skipped silently. When the agent also reports the
// day's traffic per country (hosts with the GeoIP database), those
// rows replace the day's rows in bw_daily_country.
package reconciler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/agent"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/models"
	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/repository"
)

// bwTickerLogger is the slog-shaped subset the ticker uses; matches
// SSL ticker's pattern so we don't fight a `*slog.Logger` direct
// dep import in tests.
type bwTickerLogger interface {
	Info(string, ...interface{})
	Warn(string, ...interface{})
	Error(string, ...interface{})
}

// StartBandwidthTicker runs the daily goaccess-driven bandwidth scan.
// Tick interval is 24h; we don't try to align to wall-clock 00:30 here
// because the ticker fires N hours after panel-api's last boot — close
// enough for a per-day metric whose precision is "yesterday".
//
// The ticker runs in its own goroutine and stops when ctx is cancelled.
func StartBandwidthTicker(ctx context.Context, ag agent.AgentInterface, domainRepo repository.DomainRepository, bwRepo repository.BWDailyRepository, log bwTickerLogger) {
	if ag == nil || domainRepo == nil || bwRepo == nil {
		return
	}
	const interval = 24 * time.Hour
	t := time.NewTicker(interval)
	defer t.Stop()
	log.Info("bw_ticker starting", "interval", interval.String())

	// Run once 60s after boot so an admin watching a fresh install sees
	// data populate without waiting a day. The agent's scan handler is
	// idempotent.
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(60 * time.Second):
			scanBandwidth(ctx, ag, domainRepo, bwRepo, log)
		}
	}()

	for {
		select {
		case <-ctx.Done():
			log.Info("bw_ticker stopping")
			return
		case <-t.C:
			scanBandwidth(ctx, ag, domainRepo, bwRepo, log)
		}
	}
}

// bwScanResponse is the bandwidth.scan_day reply. The agent's handler
// (panel-agent bandwidth_scan_day.go) decodes the same fixture,
// internal/agent/testdata/bandwidth_scan_day_response.json, so a field
// renamed on either side fails a test.
type bwScanResponse struct {
	Stats []struct {
		Domain        string `json:"domain"`
		BytesTotal    uint64 `json:"bytes_total"`
		RequestsTotal uint64 `json:"requests_total"`
		Day           string `json:"day"` // YYYY-MM-DD
		// Countries is absent from an older agent and on hosts without
		// the GeoIP database.
		Countries []struct {
			Code          string `json:"code"`
			RequestsTotal uint64 `json:"requests_total"`
			BytesTotal    uint64 `json:"bytes_total"`
		} `json:"countries,omitempty"`
	} `json:"stats"`
	Skipped []string `json:"skipped"`
	// Pending names the domains the agent ran out of time for; the panel
	// asks again. Absent from an older agent.
	Pending []string `json:"pending"`
}

// Timeouts of the daily scan. Each agent call and each reply's database writes
// get their own, so a slow scan never leaves the writes without time.
const (
	bwScanCallTimeout  = 2 * time.Minute
	bwScanStoreTimeout = 30 * time.Second
	bwScanMaxCalls     = 10
)

// bwScanErrorPause is the wait after a failed call before the next one; a var
// so tests can set it to 0.
var bwScanErrorPause = 5 * time.Second

// scanBandwidth asks the agent for yesterday's totals and stores them. While
// the agent reports pending domains it asks again (at most bwScanMaxCalls
// calls); the agent hands back what it finished, so a call only costs the
// time of the logs it still has to scan.
func scanBandwidth(ctx context.Context, ag agent.AgentInterface, domainRepo repository.DomainRepository, bwRepo repository.BWDailyRepository, log bwTickerLogger) {
	stored, pending := 0, 0
	for call := 1; call <= bwScanMaxCalls; call++ {
		if ctx.Err() != nil {
			return
		}
		resp, err := bwScanCall(ctx, ag, log)
		if err != nil {
			// A parse error will not get better; an agent error (a slow call
			// that hit its deadline, say) may, and the agent keeps what it
			// finished, so the next call goes on.
			if errors.Is(err, errBWParse) || ctx.Err() != nil || call == bwScanMaxCalls {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(bwScanErrorPause):
			}
			continue
		}
		if len(resp.Skipped) > 0 {
			log.Info("bw_ticker: agent skipped some logs", "count", len(resp.Skipped), "first", resp.Skipped[0])
		}
		// Upserts are idempotent, so a stat the agent sends again is harmless.
		stored = bwStoreStats(ctx, resp, domainRepo, bwRepo, log)
		pending = len(resp.Pending)
		log.Info("bw_ticker: scan call", "call", call, "stored", stored, "pending", pending)
		if pending == 0 {
			return
		}
	}
	log.Warn("bw_ticker: logs still pending after the last call; they wait for the next run", "calls", bwScanMaxCalls, "pending", pending)
}

// bwScanCall makes one agent call under its own deadline.
// errBWParse marks a reply that could not be parsed.
var errBWParse = errors.New("bandwidth.scan_day reply is not valid")

func bwScanCall(ctx context.Context, ag agent.AgentInterface, log bwTickerLogger) (bwScanResponse, error) {
	callCtx, cancel := context.WithTimeout(ctx, bwScanCallTimeout)
	defer cancel()
	var resp bwScanResponse
	raw, err := ag.Call(callCtx, "bandwidth.scan_day", map[string]any{})
	if err != nil {
		log.Warn("bw_ticker: agent bandwidth.scan_day failed", "err", err)
		return resp, err
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		log.Error("bw_ticker: parse agent response failed", "err", err)
		return resp, fmt.Errorf("%w: %v", errBWParse, err)
	}
	return resp, nil
}

// bwStoreStats writes one reply's stats under a fresh deadline, not the
// call's, and returns how many rows it wrote.
func bwStoreStats(ctx context.Context, resp bwScanResponse, domainRepo repository.DomainRepository, bwRepo repository.BWDailyRepository, log bwTickerLogger) int {
	storeCtx, cancel := context.WithTimeout(ctx, bwScanStoreTimeout)
	defer cancel()

	written := 0
	for _, s := range resp.Stats {
		day, err := time.Parse("2006-01-02", s.Day)
		if err != nil {
			log.Warn("bw_ticker: invalid day from agent", "domain", s.Domain, "day", s.Day, "err", err)
			continue
		}
		// Look up domain by name; skip if no DB row (orphan log).
		dom, err := domainRepo.FindByName(storeCtx, s.Domain)
		if err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				continue
			}
			log.Warn("bw_ticker: domain lookup failed", "domain", s.Domain, "err", err)
			continue
		}
		row := &models.BWDaily{
			DomainID:      dom.ID,
			Day:           day,
			BytesTotal:    s.BytesTotal,
			RequestsTotal: s.RequestsTotal,
		}
		if err := bwRepo.Upsert(storeCtx, row); err != nil {
			log.Warn("bw_ticker: upsert failed", "domain", s.Domain, "err", err)
			continue
		}
		written++

		// No countries means the scan had no GeoIP data, not that the day
		// had no visitors, so the day's rows from an earlier scan stay.
		countries := make([]models.BWDailyCountry, 0, len(s.Countries))
		for _, c := range s.Countries {
			if !isCountryCode(c.Code) {
				continue
			}
			countries = append(countries, models.BWDailyCountry{
				CountryCode:   c.Code,
				BytesTotal:    c.BytesTotal,
				RequestsTotal: c.RequestsTotal,
			})
		}
		if len(countries) > 0 {
			if err := bwRepo.ReplaceCountriesForDay(storeCtx, dom.ID, day, countries); err != nil {
				log.Warn("bw_ticker: country rows failed", "domain", s.Domain, "err", err)
			}
		}
	}
	return written
}

// isCountryCode accepts the agent's two-letter upper-case country codes
// (ISO 3166-1 alpha-2, or ZZ). Anything else is dropped rather than stored.
func isCountryCode(c string) bool {
	return len(c) == 2 && c[0] >= 'A' && c[0] <= 'Z' && c[1] >= 'A' && c[1] <= 'Z'
}
