package main

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Stop funds before parallel cleanup can close its control-plane dependencies.
// A join timeout keeps those dependencies alive rather than racing a worker.
func stopRegionalFunds(ctx context.Context, funds *service.RegionalMetering) error {
	if funds == nil || funds.Stop == nil {
		return nil
	}
	return stopRegionalWorker(ctx, funds.Stop)
}

// A timed-out join is not permission to close resources under the worker.
func stopRegionalWorker(ctx context.Context, stop func()) error {
	done := make(chan struct{})
	go func() { defer close(done); stop() }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
