package healthz

import (
	"context"
	"errors"
	"time"
)

// WaitForStartup probes a dependency immediately and retries for up to a
// minute, or until the caller cancels. Each probe receives a three-second deadline.
func WaitForStartup(ctx context.Context, probe Probe) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	var lastErr error
	for ctx.Err() == nil {
		probeCtx, stopProbe := context.WithTimeout(ctx, 3*time.Second)
		lastErr = probe(probeCtx)
		stopProbe()
		if lastErr == nil {
			return ctx.Err()
		}

		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return errors.Join(ctx.Err(), lastErr)
}
