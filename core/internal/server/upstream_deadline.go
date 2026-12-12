package server

import (
	"context"
	"sync/atomic"
	"time"
)

const maxUpstreamRequestTime = 90 * time.Second

type upstreamProgressKey struct{}

type upstreamProgressMark struct {
	last   atomic.Int64
	parent context.Context
}

// upstreamIdleContext gives slow TV routes time to finish while bytes or
// connection phases are still progressing. The idle limit is separate from
// the hard request ceiling, so a stalled socket cannot hold a request forever.
func upstreamIdleContext(parent context.Context, idle, max time.Duration) (context.Context, context.CancelFunc) {
	if idle <= 0 {
		idle = 8 * time.Second
	}
	if max <= 0 {
		max = maxUpstreamRequestTime
	}
	base, hardCancel := context.WithTimeout(parent, max)
	ctx, idleCancel := context.WithCancelCause(base)
	mark := &upstreamProgressMark{parent: parent}
	mark.last.Store(time.Now().UnixNano())
	ctx = context.WithValue(ctx, upstreamProgressKey{}, mark)

	interval := idle / 8
	if interval <= 0 {
		interval = time.Millisecond
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				last := time.Unix(0, mark.last.Load())
				if time.Since(last) >= idle {
					idleCancel(context.DeadlineExceeded)
					return
				}
			}
		}
	}()
	return ctx, func() {
		idleCancel(context.Canceled)
		hardCancel()
	}
}

// markUpstreamProgress refreshes every enclosing upstream request budget.
func markUpstreamProgress(ctx context.Context) {
	now := time.Now().UnixNano()
	for ctx != nil {
		mark, ok := ctx.Value(upstreamProgressKey{}).(*upstreamProgressMark)
		if !ok {
			return
		}
		mark.last.Store(now)
		ctx = mark.parent
	}
}
