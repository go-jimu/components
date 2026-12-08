package inmem_test

import (
	"context"
	"sync"
	"testing"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/inmem"
	"github.com/go-jimu/components/observe"
	"github.com/stretchr/testify/require"
)

type propTraceKey struct{}

type orderPaidEvent struct {
	OrderID string
}

func (orderPaidEvent) Kind() event.Kind { return "order.paid" }

func TestDispatcherPropagatorAndObserver(t *testing.T) {
	prop := observe.NewPropagator(
		func(ctx context.Context, c observe.Carrier) {
			if id, ok := ctx.Value(propTraceKey{}).(string); ok {
				c.Set("traceparent", id)
			}
		},
		func(ctx context.Context, c observe.Carrier) context.Context {
			if id := c.Get("traceparent"); id != "" {
				return context.WithValue(ctx, propTraceKey{}, id)
			}
			return ctx
		},
	)

	var mu sync.Mutex
	var outcomes []observe.Outcome
	var ops []observe.Operation
	obs := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		mu.Lock()
		ops = append(ops, op)
		mu.Unlock()
		return ctx, func(res observe.Result) {
			mu.Lock()
			outcomes = append(outcomes, res.Outcome)
			mu.Unlock()
		}
	})

	d := inmem.New(
		inmem.WithPropagator(prop),
		inmem.WithObserver(obs),
		inmem.WithPanicHandler(func(inmem.PanicContext) {}),
	)

	gotTrace := make(chan any, 1)
	h, err := event.NewHandler(func(ctx context.Context, _ orderPaidEvent) {
		gotTrace <- ctx.Value(propTraceKey{})
	})
	require.NoError(t, err)
	require.NoError(t, d.Subscribe(h))
	require.NoError(t, d.Subscribe(handlerFunc{
		kinds:  []event.Kind{"order.panic"},
		handle: func(context.Context, event.Event) { panic("boom") },
	}))

	require.NoError(t, d.Start(context.Background()))
	ctx := context.WithValue(context.Background(), propTraceKey{}, "00-trace-42")
	require.NoError(t, d.Dispatch(ctx, orderPaidEvent{OrderID: "o-1"}))
	require.NoError(t, d.Dispatch(ctx, testEvent{kind: "order.panic"}))
	require.NoError(t, d.Shutdown(context.Background()))

	require.Equal(t, "00-trace-42", <-gotTrace)

	// Rejected dispatch after Shutdown reports OutcomeDropped.
	require.ErrorIs(t, d.Dispatch(ctx, testEvent{kind: "order.paid"}), event.ErrDispatcherClosed)

	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, outcomes, observe.OutcomeSuccess)
	require.Contains(t, outcomes, observe.OutcomePanic)
	require.Contains(t, outcomes, observe.OutcomeDropped)
	// The rows of "Observation" in package observe: handlers and rejected
	// dispatches stay in this process.
	for _, op := range ops {
		require.Equal(t, observe.ComponentEventInmem, op.Component)
		require.Contains(t, []string{observe.ActionHandle, observe.ActionDispatch}, op.Action)
		require.Equal(t, observe.RoleInternal, op.Role)
		require.NotEmpty(t, op.Kind)
		require.Empty(t, op.ID)
		if op.Action == observe.ActionHandle {
			require.NotEmpty(t, op.Handler)
		} else {
			require.Empty(t, op.Handler)
		}
	}
}
