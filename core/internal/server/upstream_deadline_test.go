package server

import (
	"context"
	"testing"
	"time"
)

func TestUpstreamIdleDeadlineRefreshesOnProgressAndHasHardCeiling(t *testing.T) {
	ctx, cancel := upstreamIdleContext(context.Background(), 45*time.Millisecond, 180*time.Millisecond)
	defer cancel()
	started := time.Now()
	for time.Since(started) < 110*time.Millisecond {
		markUpstreamProgress(ctx)
		time.Sleep(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Fatal("request was canceled while making progress")
		default:
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(120 * time.Millisecond):
		t.Fatal("hard request ceiling did not cancel the request")
	}
	if elapsed := time.Since(started); elapsed < 150*time.Millisecond || elapsed > 300*time.Millisecond {
		t.Fatalf("hard ceiling elapsed=%s", elapsed)
	}
}

func TestUpstreamIdleDeadlineCancelsStalledRequest(t *testing.T) {
	ctx, cancel := upstreamIdleContext(context.Background(), 40*time.Millisecond, time.Second)
	defer cancel()
	started := time.Now()
	select {
	case <-ctx.Done():
	case <-time.After(200 * time.Millisecond):
		t.Fatal("stalled request exceeded its idle deadline")
	}
	if elapsed := time.Since(started); elapsed < 35*time.Millisecond || elapsed > 160*time.Millisecond {
		t.Fatalf("idle cancellation elapsed=%s", elapsed)
	}
}
