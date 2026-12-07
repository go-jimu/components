package inmem_test

import (
	"context"
	"testing"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/inmem"
	"github.com/stretchr/testify/require"
)

// Intent: a follow-up skips the capacity check only while the handler that
// received its ctx runs, which is what avoids the deadlock. A goroutine the
// handler left behind dispatches as an outside caller: it waits for queue
// space and fails with ErrAdmissionTimeout, so it cannot grow the queue
// without bound.
func TestFollowUpBypassEndsWithItsHandler(t *testing.T) {
	d := newStartedDispatcher(t,
		inmem.WithWorkers(1),
		inmem.WithBufferSize(1),
		inmem.WithAdmissionTimeout(50*time.Millisecond))
	t.Cleanup(func() { _ = d.Shutdown(context.Background()) })

	leftCtx := make(chan context.Context, 1)
	inHandler := make(chan error, 1)
	blocking, release := make(chan struct{}), make(chan struct{})
	require.NoError(t, d.Subscribe(handlerFunc{kinds: []event.Kind{"first"}, handle: func(ctx context.Context, _ event.Event) {
		leftCtx <- ctx
	}}))
	require.NoError(t, d.Subscribe(handlerFunc{kinds: []event.Kind{"block"}, handle: func(ctx context.Context, _ event.Event) {
		close(blocking)
		// A follow-up from a running handler goes in even when the queue is
		// full.
		err := d.DispatchAll(ctx, []event.Event{testEvent{kind: "noop"}})
		if err == nil {
			err = d.DispatchAll(ctx, []event.Event{testEvent{kind: "noop"}})
		}
		inHandler <- err
		<-release
	}}))

	require.NoError(t, d.DispatchAll(context.Background(), []event.Event{testEvent{kind: "first"}}))
	handlerCtx := <-leftCtx
	require.NoError(t, d.DispatchAll(context.Background(), []event.Event{testEvent{kind: "block"}}))
	<-blocking                      // one worker: "first" has returned
	require.NoError(t, <-inHandler) // the queue is now over full

	err := d.DispatchAll(handlerCtx, []event.Event{testEvent{kind: "noop"}})
	close(release)
	require.ErrorIs(t, err, inmem.ErrAdmissionTimeout)
}
