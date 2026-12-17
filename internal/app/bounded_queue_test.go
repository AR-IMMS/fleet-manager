package app

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoundedEventQueueDrainsOnStopAndBoundsOverflow(t *testing.T) {
	var processed atomic.Int64
	q := newBoundedEventQueue("test-drain", 4096, 8, time.Second, nil, func(_ context.Context, _ int) {
		time.Sleep(time.Millisecond)
		processed.Add(1)
	})

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(base int) {
			defer wg.Done()
			for i := 0; i < 125; i++ {
				q.Enqueue(base*125 + i)
			}
		}(g)
	}
	wg.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := q.Stop(ctx); err != nil {
		t.Fatalf("Stop() failed: %v", err)
	}
	if got := processed.Load(); got != 2000 {
		t.Fatalf("expected all 2000 queued items drained, got %d (dropped=%d)", got, q.dropped.Load())
	}

	// Verify backpressure drops cleanly when capacity is small instead of blocking or growing unbounded.
	gate := make(chan struct{})
	qSmall := newBoundedEventQueue("test-small", 4, 1, time.Second, nil, func(_ context.Context, _ int) {
		<-gate
	})
	for i := 0; i < 50; i++ {
		qSmall.Enqueue(i)
	}
	if qSmall.dropped.Load() == 0 {
		t.Fatal("expected overflow drops when queue capacity is exceeded")
	}
	close(gate)
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	if err := qSmall.Stop(stopCtx); err != nil {
		t.Fatalf("qSmall Stop() failed: %v", err)
	}
}
