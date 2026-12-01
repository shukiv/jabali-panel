package domainops

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// SyncAppSec is the best-effort lifecycle fast path. The reconciler retries
// any failure, so an unavailable WAF never fails a domain action.
func SyncAppSec(ctx context.Context, sync func(context.Context, string) error, log *slog.Logger, action, name string) {
	if sync == nil {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := sync(cctx, name); err != nil {
		log.Warn(fmt.Sprintf("appsec: re-rendering WAF host modes after %s of %s failed; the reconciler retries", action, name), "err", err)
	}
}
