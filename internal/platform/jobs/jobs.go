// Package jobs runs the small periodic jobs of the service.
package jobs

import (
	"context"
	"time"

	sharedcache "github.com/Bengo-Hub/cache"
)

// Every runs a job once after first and then at every interval, until ctx ends. Of several pods one
// does each run. The name must stay the same over releases.
func Every(ctx context.Context, name string, first, interval time.Duration, run func()) {
	once := func() {
		if sharedcache.ClaimPeriod(ctx, "erp:"+name, interval) {
			run()
		}
	}
	go func() {
		start := time.NewTimer(first)
		defer start.Stop()
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-start.C:
				once()
			case <-tick.C:
				once()
			}
		}
	}()
}
