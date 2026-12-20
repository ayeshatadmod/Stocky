// Package jobs holds background workers.
package jobs

import (
	"context"
	"time"

	"github.com/sirupsen/logrus"

	"Stocky/internal/pricing"
)

// RunPriceRefresher refreshes prices at once, then every `interval`, until ctx ends.
// A failed refresh never stops the loop.
func RunPriceRefresher(ctx context.Context, svc *pricing.Service, interval time.Duration, log *logrus.Logger) {
	log.Infof("price refresher started (every %s)", interval)
	svc.RefreshAll(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Info("price refresher stopped")
			return
		case <-t.C:
			svc.RefreshAll(ctx)
		}
	}
}
