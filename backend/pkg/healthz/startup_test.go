package healthz_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"gotest.tools/v3/assert"

	"github.com/vbncursed/rosneft/backend/pkg/healthz"
)

func (s *HandlerSuite) TestStartupWaitsForDependency() {
	synctest.Test(s.T(), func(t *testing.T) {
		calls := 0
		err := healthz.WaitForStartup(t.Context(), func(ctx context.Context) error {
			calls++
			if calls == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		})
		assert.NilError(t, err)
		assert.Equal(t, calls, 2)
	})
}

func (s *HandlerSuite) TestStartupDeadlineKeepsLastError() {
	synctest.Test(s.T(), func(t *testing.T) {
		unavailable := errors.New("dependency unavailable")
		start := time.Now()
		err := healthz.WaitForStartup(t.Context(), func(context.Context) error { return unavailable })
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.ErrorIs(t, err, unavailable)
		assert.Equal(t, time.Since(start), time.Minute)
	})
}

func (s *HandlerSuite) TestStartupCancellationStopsRetries() {
	synctest.Test(s.T(), func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := 0
		err := healthz.WaitForStartup(ctx, func(ctx context.Context) error {
			calls++
			cancel()
			return ctx.Err()
		})
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, calls, 1)
	})
}
