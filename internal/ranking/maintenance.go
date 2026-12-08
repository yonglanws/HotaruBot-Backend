package ranking

import (
	"context"
	"log/slog"
	"time"
)

// PruneLoop deletes raw samples and poll log rows past their retention. It runs
// every six hours; the first tick is deliberately delayed so a restart does not
// issue a large delete before the sampler settles.
func PruneLoop(ctx context.Context, store *Store, rawRetention, pollRetention time.Duration, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now().Unix()
			if rawRetention > 0 {
				deleted, err := store.PruneSamples(ctx, now-int64(rawRetention/time.Second))
				if err != nil {
					logger.Error("ranking: prune samples", "error", err)
				} else if deleted > 0 {
					logger.Info("ranking: pruned samples", "rows", deleted)
				}
			}
			if pollRetention > 0 {
				deleted, err := store.PrunePollLog(ctx, now-int64(pollRetention/time.Second))
				if err != nil {
					logger.Error("ranking: prune poll log", "error", err)
				} else if deleted > 0 {
					logger.Info("ranking: pruned poll log", "rows", deleted)
				}
			}
		}
	}
}
