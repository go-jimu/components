package inmem_test

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/inmem"
	"github.com/go-jimu/components/lifecycle"
	"github.com/stretchr/testify/require"
)

type testEvent struct {
	kind event.Kind
	name string
	id   int
}

func (e testEvent) Kind() event.Kind { return e.kind }

func newStartedDispatcher(t *testing.T, opts ...inmem.Option) *inmem.Dispatcher {
	t.Helper()
	d := inmem.New(opts...)
	require.NoError(t, d.Start(context.Background()))
	return d
}

type handlerFunc struct {
	kinds  []event.Kind
	handle func(context.Context, event.Event)
}

func (h handlerFunc) Listening() []event.Kind { return h.kinds }
func (h handlerFunc) Handle(ctx context.Context, ev event.Event) {
	if h.handle != nil {
		h.handle(ctx, ev)
	}
}

type dispatchOnly struct{}

func (dispatchOnly) Dispatch(context.Context, event.Event) error      { return nil }
func (dispatchOnly) DispatchAll(context.Context, []event.Event) error { return nil }

// Intent: producer-only implementations should satisfy Dispatcher without
// supporting subscriptions.
func TestDispatcherInterfaceDoesNotRequireSubscription(_ *testing.T) {
	var _ event.Dispatcher = dispatchOnly{}
}

// Intent: the default constructor should return the concrete in-memory
// component, not a generic bus abstraction.
func TestNewReturnsConcreteDispatcher(t *testing.T) {
	dispatcher := newStartedDispatcher(t)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	var _ *inmem.Dispatcher = dispatcher //nolint:staticcheck // QF1011: the explicit type is the compile-time check
	var _ event.Dispatcher = dispatcher
	var _ event.Subscriber = dispatcher
}

type logRecord struct {
	level   slog.Level
	message string
	attrs   map[string]any
	// trace is the logTraceKey value of the logging ctx, so tests can check
	// that a log carries the ctx a HandleFunc reads attributes from.
	trace any
}

type logTraceKey struct{}

type recordingHandler struct {
	records chan logRecord
}

func (h recordingHandler) Enabled(context.Context, slog.Level) bool {
	return true
}

func (h recordingHandler) Handle(ctx context.Context, record slog.Record) error {
	attrs := make(map[string]any)
	record.Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = attr.Value.Any()
		return true
	})
	h.records <- logRecord{
		level:   record.Level,
		message: record.Message,
		attrs:   attrs,
		trace:   ctx.Value(logTraceKey{}),
	}
	return nil
}

func (h recordingHandler) WithAttrs([]slog.Attr) slog.Handler {
	return h
}

func (h recordingHandler) WithGroup(string) slog.Handler {
	return h
}

func receiveWithin[T any](t *testing.T, name string, ch <-chan T) T {
	t.Helper()

	select {
	case value := <-ch:
		return value
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("timed out waiting for %s", name)
	}

	var zero T
	return zero
}

func receiveLogWithin(t *testing.T, name string, ch <-chan logRecord) logRecord {
	t.Helper()
	return receiveWithin(t, name, ch)
}

// Intent: dispatch reports admission acceptance, not handler success.
func TestDispatcherDispatchAcceptedWhileOpen(t *testing.T) {
	dispatcher := newStartedDispatcher(t)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	called := make(chan event.Event, 1)
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(_ context.Context, ev event.Event) {
			called <- ev
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.paid"}))
	require.Equal(t, event.Kind("order.paid"), (<-called).Kind())
}

// Intent: empty batches have no domain facts to process and should be accepted
// without waking handlers.
func TestDispatcherDispatchAllEmptyBatchAccepted(t *testing.T) {
	dispatcher := newStartedDispatcher(t)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.DispatchAll(context.Background(), nil))
	require.NoError(t, dispatcher.DispatchAll(context.Background(), []event.Event{}))
}

// Intent: once the dispatcher is closed, new event batches are rejected with a
// dispatch error instead of reporting handler errors.
func TestDispatcherRejectsAfterClose(t *testing.T) {
	dispatcher := newStartedDispatcher(t)
	require.NoError(t, dispatcher.Shutdown(context.Background()))

	require.ErrorIs(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.paid"}), event.ErrDispatcherClosed)
	require.ErrorIs(t,
		dispatcher.DispatchAll(context.Background(), []event.Event{testEvent{kind: "order.paid"}}),
		event.ErrDispatcherClosed)
}

// Intent: nothing recovers a rejected dispatch, so each rejected event is
// logged at Error with its kind and key, on the caller's ctx.
func TestDispatcherLogsRejectedDispatch(t *testing.T) {
	records := make(chan logRecord, 4)
	dispatcher := newStartedDispatcher(t,
		inmem.WithLogger(slog.New(recordingHandler{records: records})),
	)
	require.NoError(t, dispatcher.Shutdown(context.Background()))

	traced := context.WithValue(context.Background(), logTraceKey{}, "dispatch-trace")
	require.ErrorIs(t,
		dispatcher.DispatchAll(traced, []event.Event{testEvent{kind: "order.paid"}, keyed("order-1", "shipped")}),
		event.ErrDispatcherClosed)

	var rejected []logRecord
	for len(rejected) < 2 {
		record := receiveLogWithin(t, "rejected dispatch log", records)
		if record.message == "domain event dispatch rejected" {
			rejected = append(rejected, record)
		}
	}
	for _, record := range rejected {
		require.Equal(t, slog.LevelError, record.level)
		require.Equal(t, "dispatch-trace", record.trace)
	}
	require.Equal(t, "order.paid", rejected[0].attrs["event_kind"])
	require.NotContains(t, rejected[0].attrs, "event_key")
	require.Equal(t, "order.event", rejected[1].attrs["event_kind"])
	require.Equal(t, "order-1", rejected[1].attrs["event_key"])
}

// Intent: an interrupted Close rejects every later dispatch, including the
// follow-ups of handlers still returning from their canceled contexts.
func TestDispatcherRejectsAfterInterruptedClose(t *testing.T) {
	dispatcher := newStartedDispatcher(t)
	started := make(chan struct{})
	followUp := make(chan error, 1)
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(ctx context.Context, _ event.Event) {
			close(started)
			<-ctx.Done()
			followUp <- dispatcher.Dispatch(ctx, testEvent{kind: "order.shipped"})
		},
	}))
	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.paid"}))
	<-started

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, dispatcher.Shutdown(ctx), context.Canceled)

	require.ErrorIs(t, receiveWithin(t, "follow-up dispatch", followUp), event.ErrDispatcherClosed)
	require.ErrorIs(t,
		dispatcher.DispatchAll(context.Background(), []event.Event{testEvent{kind: "order.paid"}}),
		event.ErrDispatcherClosed)
}

// Intent: an idle dispatcher has nothing to drain, so Close returns at once
// instead of holding the shutdown budget.
func TestDispatcherCloseReturnsAtOnceWhenIdle(t *testing.T) {
	dispatcher := newStartedDispatcher(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	require.NoError(t, dispatcher.Shutdown(ctx))
}

// Intent: the follow-up events that running handlers dispatch during Close are
// handled, through a chain of handlers, keyed or not, before Close returns
// nil.
func TestDispatcherCloseHandlesFollowUpEvents(t *testing.T) {
	for _, tc := range []struct {
		name  string
		chain func(step int) event.Event
	}{
		{name: "unkeyed", chain: func(step int) event.Event { return testEvent{kind: "order.event", id: step} }},
		{name: "keyed", chain: func(step int) event.Event {
			return keyedEvent{testEvent: testEvent{kind: "order.event", id: step}, key: "order-1"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dispatcher := newStartedDispatcher(t, inmem.WithWorkers(3))
			started := make(chan struct{})
			release := make(chan struct{})
			var (
				mu          sync.Mutex
				handled     []int
				dispatchErr []error
			)
			require.NoError(t, dispatcher.Subscribe(handlerFunc{
				kinds: []event.Kind{"order.event"},
				handle: func(ctx context.Context, ev event.Event) {
					step := eventID(ev)
					if step == 0 {
						close(started)
						<-release
					}
					var err error
					if step < 3 {
						err = dispatcher.Dispatch(ctx, tc.chain(step+1))
					}
					mu.Lock()
					handled = append(handled, step)
					dispatchErr = append(dispatchErr, err)
					mu.Unlock()
				},
			}))
			require.NoError(t, dispatcher.Dispatch(context.Background(), tc.chain(0)))
			<-started

			closed := make(chan error, 1)
			go func() { closed <- dispatcher.Shutdown(context.Background()) }()
			select {
			case err := <-closed:
				t.Fatalf("Close returned %v while a handler was running", err)
			case <-time.After(20 * time.Millisecond):
			}
			require.NoError(t, dispatcher.Dispatch(context.Background(), tc.chain(9)),
				"Close accepts events until idle")
			close(release)

			require.NoError(t, receiveWithin(t, "Close", closed))
			mu.Lock()
			defer mu.Unlock()
			require.ElementsMatch(t, []int{0, 1, 2, 3, 9}, handled)
			for _, err := range dispatchErr {
				require.NoError(t, err)
			}
			require.ErrorIs(t, dispatcher.Dispatch(context.Background(), tc.chain(0)), event.ErrDispatcherClosed)
		})
	}
}

// Intent: close waits for already accepted work to finish before returning.
func TestDispatcherCloseDrainsAcceptedEvents(t *testing.T) {
	dispatcher := newStartedDispatcher(t)

	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(context.Context, event.Event) {
			close(started)
			<-release
			close(done)
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.paid"}))
	<-started

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		require.NoError(t, dispatcher.Shutdown(context.Background()))
	}()

	select {
	case <-done:
		t.Fatal("handler finished before release")
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	wg.Wait()
	<-done
}

// Intent: dispatcher lifecycle is autonomous background work, so close start
// and completion should be visible without relying on caller-side logs.
func TestDispatcherLogsCloseLifecycle(t *testing.T) {
	records := make(chan logRecord, 2)
	dispatcher := newStartedDispatcher(t,
		inmem.WithLogger(slog.New(recordingHandler{records: records})),
	)

	require.NoError(t, dispatcher.Shutdown(context.Background()))

	started := receiveLogWithin(t, "close started log", records)
	completed := receiveLogWithin(t, "close completed log", records)
	require.Equal(t, slog.LevelInfo, started.level)
	require.Equal(t, "domain event dispatcher shutting down", started.message)
	require.Equal(t, slog.LevelInfo, completed.level)
	require.Equal(t, "domain event dispatcher stopped", completed.message)
}

// Intent: with one worker, every event is handled in the order it was
// accepted, across DispatchAll calls.
func TestDispatcherSingleWorkerHandlesInAcceptanceOrder(t *testing.T) {
	dispatcher := newStartedDispatcher(t, inmem.WithWorkers(1))
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	seen := make(chan string, 4)
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			seen <- ev.(testEvent).name
		},
	}))

	require.NoError(t, dispatcher.DispatchAll(context.Background(), []event.Event{
		testEvent{kind: "order.event", name: "a1"},
		testEvent{kind: "order.event", name: "a2"},
	}))
	require.NoError(t, dispatcher.DispatchAll(context.Background(), []event.Event{
		testEvent{kind: "order.event", name: "b1"},
		testEvent{kind: "order.event", name: "b2"},
	}))

	require.Equal(t, "a1", <-seen)
	require.Equal(t, "a2", <-seen)
	require.Equal(t, "b1", <-seen)
	require.Equal(t, "b2", <-seen)
}

// Intent: handlers for one event run in subscription order, which makes
// in-process reactions deterministic.
func TestDispatcherHandlersRunInSubscriptionOrder(t *testing.T) {
	dispatcher := newStartedDispatcher(t)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	seen := make(chan string, 2)
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds:  []event.Kind{"order.paid"},
		handle: func(context.Context, event.Event) { seen <- "first" },
	}))
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds:  []event.Kind{"order.paid"},
		handle: func(context.Context, event.Event) { seen <- "second" },
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.paid"}))
	require.Equal(t, "first", <-seen)
	require.Equal(t, "second", <-seen)
}

// Intent: no-handler events are allowed, but applications can observe them
// through an explicit hook when useful.
func TestDispatcherUnhandledEventHook(t *testing.T) {
	unhandled := make(chan inmem.UnhandledContext, 1)
	dispatcher := newStartedDispatcher(t,
		inmem.WithUnhandledEventHandler(func(ctx inmem.UnhandledContext) {
			unhandled <- ctx
		}),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "unknown"}))
	ctx := receiveWithin(t, "unhandled event", unhandled)
	require.Equal(t, event.Kind("unknown"), ctx.Event.Kind())
}

// Intent: unhandled events without a user hook should still be visible in
// warning logs because they often indicate a subscription configuration issue.
func TestDispatcherLogsUnhandledEventWithoutHook(t *testing.T) {
	records := make(chan logRecord, 4)
	dispatcher := newStartedDispatcher(t,
		inmem.WithLogger(slog.New(recordingHandler{records: records})),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	ctx := context.WithValue(context.Background(), logTraceKey{}, "trace-1")
	require.NoError(t, dispatcher.Dispatch(ctx, testEvent{kind: "unknown"}))

	record := receiveLogWithin(t, "unhandled event log", records)
	require.Equal(t, slog.LevelWarn, record.level)
	require.Equal(t, "domain event has no handler", record.message)
	require.Equal(t, "unknown", record.attrs["event_kind"])
	require.Equal(t, "trace-1", record.trace, "log ctx is the Dispatch ctx")
}

// Intent: without a panic hook, a handler panic is an error log that names the
// event, the handler, and the stack, logged with the handler's ctx so trace
// attributes from the Dispatch ctx reach it.
func TestDispatcherLogsPanicWithoutHook(t *testing.T) {
	records := make(chan logRecord, 4)
	dispatcher := newStartedDispatcher(t,
		inmem.WithLogger(slog.New(recordingHandler{records: records})),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds:  []event.Kind{"order.paid"},
		handle: func(context.Context, event.Event) { panic("boom") },
	}))

	ctx := context.WithValue(context.Background(), logTraceKey{}, "trace-2")
	require.NoError(t, dispatcher.Dispatch(ctx, keyedEvent{testEvent: testEvent{kind: "order.paid"}, key: "order-1"}))

	record := receiveLogWithin(t, "panic log", records)
	require.Equal(t, slog.LevelError, record.level)
	require.Equal(t, "domain event handler panicked", record.message)
	require.Equal(t, "order.paid", record.attrs["event_kind"])
	require.Equal(t, "order-1", record.attrs["event_key"])
	require.Equal(t, "inmem_test.handlerFunc", record.attrs["event_handler"])
	require.Equal(t, "boom", record.attrs["panic"])
	require.Contains(t, record.attrs["stack_trace"], "TestDispatcherLogsPanicWithoutHook")
	require.Equal(t, "trace-2", record.trace)
}

// Intent: a panic in one handler must not stop later handlers or later events,
// and the hook reports which handler panicked.
func TestDispatcherRecoversPanicAndContinues(t *testing.T) {
	panicked := make(chan inmem.PanicContext, 2)
	seen := make(chan string, 2)
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(1),
		inmem.WithPanicHandler(func(ctx inmem.PanicContext) {
			panicked <- ctx
		}),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(context.Context, event.Event) {
			panic("handler failed")
		},
	}))
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			seen <- ev.(testEvent).name
		},
	}))

	require.NoError(t, dispatcher.DispatchAll(context.Background(), []event.Event{
		testEvent{kind: "order.event", name: "first"},
		testEvent{kind: "order.event", name: "second"},
	}))
	firstPanic := receiveWithin(t, "panic recovery", panicked)
	require.NotNil(t, firstPanic.Handler)
	require.Equal(t, "first", eventName(firstPanic.Event))
	require.Equal(t, "handler failed", firstPanic.Panic)
	require.Equal(t, "first", receiveWithin(t, "first continued handler", seen))
	secondPanic := receiveWithin(t, "second panic recovery", panicked)
	require.Equal(t, "second", eventName(secondPanic.Event))
	require.Equal(t, "handler failed", secondPanic.Panic)
	require.Equal(t, "second", receiveWithin(t, "second continued handler", seen))
}

type contextKey string

// Intent: handler context is owned by the dispatcher, so configured context
// values should be available without inheriting the caller context.
func TestDispatcherContextFactory(t *testing.T) {
	valueCh := make(chan string, 1)
	dispatcher := newStartedDispatcher(t,
		inmem.WithContextFactory(func(ctx context.Context, _ event.Event) context.Context {
			return context.WithValue(ctx, contextKey("trace"), "dispatcher-context")
		}),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(ctx context.Context, _ event.Event) {
			valueCh <- ctx.Value(contextKey("trace")).(string)
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.paid"}))
	require.Equal(t, "dispatcher-context", <-valueCh)
}

// Intent: a nil context from a user-provided factory is abnormal runtime
// behavior and should be logged as a warning while preserving the base context.
func TestDispatcherLogsNilContextFactory(t *testing.T) {
	records := make(chan logRecord, 4)
	handled := make(chan struct{}, 1)
	dispatcher := newStartedDispatcher(t,
		inmem.WithLogger(slog.New(recordingHandler{records: records})),
		inmem.WithContextFactory(func(context.Context, event.Event) context.Context {
			return nil
		}),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(ctx context.Context, _ event.Event) {
			require.NotNil(t, ctx)
			handled <- struct{}{}
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.paid"}))
	receiveWithin(t, "handler after nil context factory", handled)
	record := receiveLogWithin(t, "nil context factory log", records)
	require.Equal(t, slog.LevelWarn, record.level)
	require.Equal(t, "domain event context factory returned nil", record.message)
	require.Equal(t, "order.paid", record.attrs["event_kind"])
}

// Intent: configured handler timeout should cancel long-running handler
// contexts independently of the caller request lifecycle.
func TestDispatcherHandlerTimeout(t *testing.T) {
	done := make(chan error, 1)
	dispatcher := newStartedDispatcher(t,
		inmem.WithHandlerTimeout(10*time.Millisecond),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(ctx context.Context, _ event.Event) {
			<-ctx.Done()
			done <- ctx.Err()
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.paid"}))
	require.ErrorIs(t, <-done, context.DeadlineExceeded)
}

// Intent: Close should return the caller's timeout when accepted work does not
// finish within the close deadline.
func TestDispatcherCloseReturnsContextErrorOnTimeout(t *testing.T) {
	dispatcher := newStartedDispatcher(t, inmem.WithWorkers(1))
	block := make(chan struct{})
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(context.Context, event.Event) {
			<-block
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.paid"}))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, dispatcher.Shutdown(ctx), context.DeadlineExceeded)
	close(block)
}

// Intent: without WithCloseInterruptedHandler nothing recovers the events an
// interrupted Close drops, so it logs a summary on the Close ctx and each
// dropped event at Error with its kind, key, and state, on the ctx of the
// Dispatch call that queued it.
func TestDispatcherLogsCloseContextError(t *testing.T) {
	records := make(chan logRecord, 16)
	started := make(chan struct{})
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(1),
		inmem.WithLogger(slog.New(recordingHandler{records: records})),
	)
	block := make(chan struct{})
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(context.Context, event.Event) {
			close(started)
			<-block
		},
	}))

	first := context.WithValue(context.Background(), logTraceKey{}, "first-trace")
	require.NoError(t, dispatcher.Dispatch(first, keyed("order-1", "placed")))
	<-started
	second := context.WithValue(context.Background(), logTraceKey{}, "second-trace")
	require.NoError(t, dispatcher.Dispatch(second, testEvent{kind: "order.event"}))

	traced := context.WithValue(context.Background(), logTraceKey{}, "close-trace")
	ctx, cancel := context.WithTimeout(traced, 10*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, dispatcher.Shutdown(ctx), context.DeadlineExceeded)
	close(block)

	record := receiveLogWithin(t, "close interrupted log", records)
	for record.message != "domain event dispatcher shutdown interrupted" {
		record = receiveLogWithin(t, "close interrupted log", records)
	}
	require.Equal(t, slog.LevelError, record.level)
	require.Equal(t, "close-trace", record.trace, "log ctx is the Close ctx")
	errAttr, ok := record.attrs["error"].([]slog.Attr)
	require.True(t, ok, "error is logged with logging.Error, got %T", record.attrs["error"])
	require.Equal(t, context.DeadlineExceeded.Error(), errAttr[0].Value.String())
	require.Equal(t, int64(1), record.attrs["in_flight_event_count"])
	require.Equal(t, int64(1), record.attrs["pending_event_count"])

	inFlight := receiveLogWithin(t, "in-flight dropped log", records)
	require.Equal(t, "domain event dropped", inFlight.message)
	require.Equal(t, slog.LevelError, inFlight.level)
	require.Equal(t, "first-trace", inFlight.trace, "log ctx is the Dispatch ctx")
	require.Equal(t, "order.event", inFlight.attrs["event_kind"])
	require.Equal(t, "order-1", inFlight.attrs["event_key"])
	require.Equal(t, "in_flight", inFlight.attrs["event_state"])

	pending := receiveLogWithin(t, "pending dropped log", records)
	require.Equal(t, "domain event dropped", pending.message)
	require.Equal(t, slog.LevelError, pending.level)
	require.Equal(t, "second-trace", pending.trace)
	require.NotContains(t, pending.attrs, "event_key")
	require.Equal(t, "pending", pending.attrs["event_state"])
}

// Intent: with WithCloseInterruptedHandler the hook owns the dropped events,
// so the dispatcher logs only a Warn summary, not each event at Error.
func TestDispatcherCloseInterruptedHookOwnsDroppedEvents(t *testing.T) {
	records := make(chan logRecord, 16)
	started := make(chan struct{})
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(1),
		inmem.WithLogger(slog.New(recordingHandler{records: records})),
		inmem.WithShutdownInterruptedHandler(func(inmem.ShutdownInterruptedContext) {}),
	)
	block := make(chan struct{})
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(context.Context, event.Event) {
			close(started)
			<-block
		},
	}))
	require.NoError(t, dispatcher.Dispatch(context.Background(), keyed("order-1", "placed")))
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, dispatcher.Shutdown(ctx), context.DeadlineExceeded)
	close(block)

	record := receiveLogWithin(t, "close interrupted log", records)
	for record.message != "domain event dispatcher shutdown interrupted" {
		record = receiveLogWithin(t, "close interrupted log", records)
	}
	require.Equal(t, slog.LevelWarn, record.level)
	select {
	case extra := <-records:
		t.Fatalf("unexpected log after the summary: %s", extra.message)
	case <-time.After(20 * time.Millisecond):
	}
}

// Intent: when shutdown runs out of time, callers should receive a diagnostic
// snapshot of accepted work that the dispatcher could not confirm as handled.
func TestDispatcherCloseInterruptedHookReportsAbandonedWork(t *testing.T) {
	interrupted := make(chan inmem.ShutdownInterruptedContext, 1)
	firstStarted := make(chan struct{})
	block := make(chan struct{})
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(1),
		inmem.WithShutdownInterruptedHandler(func(ctx inmem.ShutdownInterruptedContext) {
			interrupted <- ctx
		}),
	)
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(context.Context, event.Event) {
			select {
			case <-firstStarted:
			default:
				close(firstStarted)
			}
			<-block
		},
	}))

	require.NoError(t, dispatcher.DispatchAll(context.Background(), []event.Event{
		testEvent{kind: "order.event", name: "first"},
		testEvent{kind: "order.event", name: "second"},
	}))
	<-firstStarted
	require.NoError(t, dispatcher.DispatchAll(context.Background(), []event.Event{
		testEvent{kind: "order.event", name: "third"},
	}))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, dispatcher.Shutdown(ctx), context.DeadlineExceeded)
	close(block)

	snapshot := receiveWithin(t, "close interrupted hook", interrupted)
	require.ErrorIs(t, snapshot.Error, context.DeadlineExceeded)
	require.Equal(t, []event.Event{testEvent{kind: "order.event", name: "first"}}, snapshot.InFlight)
	require.Equal(t, []event.Event{
		testEvent{kind: "order.event", name: "second"},
		testEvent{kind: "order.event", name: "third"},
	}, snapshot.Pending)
}

// Intent: after Close times out during process shutdown, queued batches should
// be abandoned instead of starting more handler work with canceled contexts.
func TestDispatcherCloseTimeoutStopsTakingQueuedEvents(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondStarted := make(chan struct{}, 1)
	dispatcher := newStartedDispatcher(t, inmem.WithWorkers(1))
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			switch ev.(testEvent).name {
			case "first":
				close(firstStarted)
				<-releaseFirst
			case "second":
				secondStarted <- struct{}{}
			}
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "first"}))
	<-firstStarted
	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "second"}))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, dispatcher.Shutdown(ctx), context.DeadlineExceeded)
	close(releaseFirst)

	select {
	case <-secondStarted:
		t.Fatal("queued batch started after close timeout")
	case <-time.After(30 * time.Millisecond):
	}
}

// Intent: a queue that stays full rejects the events after the admission
// timeout, queues none of them, and logs each one at Error on the caller's
// ctx, so the caller has nothing left to report.
func TestDispatcherRejectsWhenQueueStaysFull(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	records := make(chan logRecord, 16)
	var mu sync.Mutex
	var handled []string
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(1),
		inmem.WithBufferSize(1),
		inmem.WithAdmissionTimeout(20*time.Millisecond),
		inmem.WithLogger(slog.New(recordingHandler{records: records})),
	)

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			mu.Lock()
			handled = append(handled, eventName(ev))
			mu.Unlock()
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "in-flight"}))
	receiveWithin(t, "first handler start", started)
	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "queued"}))

	traced := context.WithValue(context.Background(), logTraceKey{}, "dispatch-trace")
	err := dispatcher.Dispatch(traced, keyed("order-1", "rejected"))
	require.ErrorIs(t, err, inmem.ErrAdmissionTimeout)

	record := receiveLogWithin(t, "rejected dispatch log", records)
	for record.message != "domain event dispatch rejected" {
		record = receiveLogWithin(t, "rejected dispatch log", records)
	}
	require.Equal(t, slog.LevelError, record.level)
	require.Equal(t, "dispatch-trace", record.trace)
	require.Equal(t, "order.event", record.attrs["event_kind"])
	require.Equal(t, "order-1", record.attrs["event_key"])
	errAttr, ok := record.attrs["error"].([]slog.Attr)
	require.True(t, ok, "error is logged with logging.Error, got %T", record.attrs["error"])
	require.Equal(t, inmem.ErrAdmissionTimeout.Error(), errAttr[0].Value.String())

	close(release)
	require.NoError(t, dispatcher.Shutdown(context.Background()))
	require.Equal(t, []string{"in-flight", "queued"}, handled)
}

// Intent: the caller's ctx carries values only. A committed transaction's
// events must not be dropped because the request ended, so a canceled ctx
// still waits for queue space and is accepted when it frees.
func TestDispatcherWaitIgnoresCallerCancellation(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	handled := make(chan string, 4)
	dispatcher := newStartedDispatcher(t, inmem.WithWorkers(1), inmem.WithBufferSize(1))
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		releaseAll()
		require.NoError(t, dispatcher.Shutdown(context.Background()))
	})

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			handled <- eventName(ev)
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "in-flight"}))
	receiveWithin(t, "first handler start", started)
	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "queued"}))

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- dispatcher.Dispatch(ctx, testEvent{kind: "order.event", name: "canceled-caller"})
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-result:
		t.Fatalf("dispatch returned %v when its ctx was canceled", err)
	case <-time.After(20 * time.Millisecond):
	}

	releaseAll()
	require.NoError(t, receiveWithin(t, "canceled caller dispatch", result))
	require.Equal(t, "in-flight", receiveWithin(t, "first event", handled))
	require.Equal(t, "queued", receiveWithin(t, "second event", handled))
	require.Equal(t, "canceled-caller", receiveWithin(t, "third event", handled))
}

// Intent: only the workers free queue space, so a handler that waited for it
// could wait on itself. Follow-ups dispatched with the handler's ctx, or one
// derived from it, are accepted at once, beyond the buffer size.
func TestDispatcherFollowUpsFromHandlersNeverWait(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	followUp := make(chan error, 1)
	handled := make(chan string, 8)
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(1),
		inmem.WithBufferSize(1),
		inmem.WithAdmissionTimeout(time.Minute),
	)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		require.NoError(t, dispatcher.Shutdown(ctx))
	})

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.placed"},
		handle: func(ctx context.Context, _ event.Event) {
			close(started)
			<-release
			type derivedKey struct{}
			followUp <- dispatcher.DispatchAll(context.WithValue(ctx, derivedKey{}, "derived"), []event.Event{
				testEvent{kind: "order.event", name: "follow-up-1"},
				testEvent{kind: "order.event", name: "follow-up-2"},
			})
		},
	}))
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			handled <- eventName(ev)
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.placed"}))
	<-started
	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "queued"}))
	close(release)

	require.NoError(t, receiveWithin(t, "follow-up dispatch", followUp))
	require.Equal(t, "queued", receiveWithin(t, "queued event", handled))
	require.Equal(t, "follow-up-1", receiveWithin(t, "first follow-up", handled))
	require.Equal(t, "follow-up-2", receiveWithin(t, "second follow-up", handled))
}

// Intent: a waiting dispatch should be accepted as soon as the worker frees
// queue space.
func TestDispatcherBlockedDispatchAcceptedWhenSpaceFrees(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	dispatcher := newStartedDispatcher(t, inmem.WithWorkers(1), inmem.WithBufferSize(1))
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(context.Context, event.Event) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "in-flight"}))
	receiveWithin(t, "first handler start", started)
	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "queued"}))

	result := make(chan error, 1)
	go func() {
		result <- dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "waiting"})
	}()
	select {
	case err := <-result:
		t.Fatalf("dispatch returned %v before queue space was freed", err)
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	require.NoError(t, receiveWithin(t, "blocked dispatch result", result))
}

// Intent: the caller's ctx carries values only, so a done ctx does not reject
// events the queue can hold.
func TestDispatcherAcceptsWithDoneContextWhenQueueHasSpace(t *testing.T) {
	handled := make(chan struct{}, 1)
	dispatcher := newStartedDispatcher(t)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(context.Context, event.Event) {
			handled <- struct{}{}
		},
	}))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, dispatcher.Dispatch(ctx, testEvent{kind: "order.paid"}))
	receiveWithin(t, "handler", handled)
}

// Intent: handlers run after the caller returns, so the handler context must
// not inherit the caller's cancellation or values implicitly. The caller's
// values stay reachable only through SourceContext.
func TestDispatcherHandlerContextIsDetachedFromDispatchContext(t *testing.T) {
	type observed struct {
		err         error
		inherited   any
		sourceFound bool
		sourceValue any
		sourceErr   error
	}
	result := make(chan observed, 1)
	release := make(chan struct{})
	dispatcher := newStartedDispatcher(t)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(ctx context.Context, _ event.Event) {
			<-release
			source, found := inmem.SourceContext(ctx)
			o := observed{err: ctx.Err(), inherited: ctx.Value(contextKey("trace")), sourceFound: found}
			if found {
				o.sourceValue = source.Value(contextKey("trace"))
				o.sourceErr = source.Err()
			}
			result <- o
		},
	}))

	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), contextKey("trace"), "request"))
	require.NoError(t, dispatcher.Dispatch(ctx, testEvent{kind: "order.paid"}))
	cancel()
	close(release)

	o := receiveWithin(t, "handler observation", result)
	require.NoError(t, o.err)
	require.Nil(t, o.inherited)
	require.True(t, o.sourceFound)
	require.Equal(t, "request", o.sourceValue)
	require.NoError(t, o.sourceErr)
}

// Intent: the context factory can copy selected caller values explicitly.
func TestDispatcherContextFactoryReadsSourceContext(t *testing.T) {
	valueCh := make(chan any, 1)
	dispatcher := newStartedDispatcher(t,
		inmem.WithContextFactory(func(ctx context.Context, _ event.Event) context.Context {
			source, _ := inmem.SourceContext(ctx)
			return context.WithValue(ctx, contextKey("request_id"), source.Value(contextKey("request_id")))
		}),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.paid"},
		handle: func(ctx context.Context, _ event.Event) {
			valueCh <- ctx.Value(contextKey("request_id"))
		},
	}))

	ctx := context.WithValue(context.Background(), contextKey("request_id"), "req-1")
	require.NoError(t, dispatcher.Dispatch(ctx, testEvent{kind: "order.paid"}))
	require.Equal(t, "req-1", receiveWithin(t, "factory value", valueCh))
}

// Intent: SourceContext reports false for contexts not created by a dispatcher.
func TestSourceContextOutsideHandler(t *testing.T) {
	_, found := inmem.SourceContext(context.Background())
	require.False(t, found)
}

// keyedEvent is a testEvent that asks for serial handling per key.
type keyedEvent struct {
	testEvent
	key string
}

func (e keyedEvent) Key() string { return e.key }

func keyed(key, name string) keyedEvent {
	return keyedEvent{testEvent: testEvent{kind: "order.event", name: name}, key: key}
}

func eventID(ev event.Event) int {
	switch e := ev.(type) {
	case keyedEvent:
		return e.id
	case testEvent:
		return e.id
	}
	return -1
}

func eventName(ev event.Event) string {
	switch e := ev.(type) {
	case keyedEvent:
		return e.name
	case testEvent:
		return e.name
	default:
		return ""
	}
}

// Intent: events with the same key run one at a time in acceptance order, even
// with several workers.
func TestDispatcherSameKeyEventsRunSeriallyInOrder(t *testing.T) {
	const events = 20
	var (
		mu      sync.Mutex
		order   []string
		active  int
		overlap bool
	)
	done := make(chan struct{})
	dispatcher := newStartedDispatcher(t, inmem.WithWorkers(4))
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			mu.Lock()
			active++
			if active > 1 {
				overlap = true
			}
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			active--
			order = append(order, eventName(ev))
			finished := len(order) == events
			mu.Unlock()
			if finished {
				close(done)
			}
		},
	}))

	want := make([]string, 0, events)
	batch := make([]event.Event, 0, 2)
	for i := range events {
		name := fmt.Sprintf("e%02d", i)
		want = append(want, name)
		batch = append(batch, keyed("order-1", name))
		if len(batch) == 2 {
			require.NoError(t, dispatcher.DispatchAll(context.Background(), batch))
			batch = batch[:0]
		}
	}
	receiveWithin(t, "all same-key events", done)

	mu.Lock()
	defer mu.Unlock()
	require.False(t, overlap, "same-key events overlapped")
	require.Equal(t, want, order)
}

// Intent: a slow key holds back only its own later events, not other keys.
func TestDispatcherSlowKeyDoesNotBlockOtherKeys(t *testing.T) {
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	handled := make(chan string, 4)
	dispatcher := newStartedDispatcher(t, inmem.WithWorkers(2))
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			name := eventName(ev)
			if name == "a1" {
				close(slowStarted)
				<-releaseSlow
			}
			handled <- name
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), keyed("a", "a1")))
	receiveWithin(t, "slow event start", slowStarted)
	require.NoError(t, dispatcher.Dispatch(context.Background(), keyed("a", "a2")))
	require.NoError(t, dispatcher.Dispatch(context.Background(), keyed("b", "b1")))

	require.Equal(t, "b1", receiveWithin(t, "other key", handled))
	select {
	case name := <-handled:
		t.Fatalf("%s handled while key a was still busy", name)
	case <-time.After(20 * time.Millisecond):
	}

	close(releaseSlow)
	require.Equal(t, "a1", receiveWithin(t, "slow event", handled))
	require.Equal(t, "a2", receiveWithin(t, "queued same-key event", handled))
}

// Intent: by default, events without a key run concurrently on the default
// five workers, even when dispatched together.
func TestDispatcherUnkeyedEventsRunConcurrentlyByDefault(t *testing.T) {
	const events = 5
	started := make(chan struct{}, events)
	release := make(chan struct{})
	dispatcher := newStartedDispatcher(t)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })
	defer close(release)

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(context.Context, event.Event) {
			started <- struct{}{}
			<-release
		},
	}))

	batch := make([]event.Event, 0, events)
	for i := range events {
		batch = append(batch, testEvent{kind: "order.event", name: fmt.Sprint(i)})
	}
	require.NoError(t, dispatcher.DispatchAll(context.Background(), batch))
	for i := range events {
		receiveWithin(t, fmt.Sprintf("concurrent event %d", i), started)
	}
}

// Intent: WithKeyFunc keys events that do not implement Keyed, and an event's
// own Key takes precedence over it.
func TestDispatcherKeyFunc(t *testing.T) {
	keys := make(chan string, 2)
	release := make(chan struct{})
	handled := make(chan string, 3)
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(2),
		inmem.WithKeyFunc(func(ev event.Event) string {
			keys <- eventName(ev)
			return "legacy"
		}),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			name := eventName(ev)
			if name == "legacy-1" {
				<-release
			}
			handled <- name
		},
	}))

	require.NoError(t, dispatcher.DispatchAll(context.Background(), []event.Event{
		testEvent{kind: "order.event", name: "legacy-1"},
		testEvent{kind: "order.event", name: "legacy-2"},
		keyed("own", "keyed"),
	}))

	require.Equal(t, "legacy-1", receiveWithin(t, "key func call", keys))
	require.Equal(t, "legacy-2", receiveWithin(t, "key func call", keys))
	require.Equal(t, "keyed", receiveWithin(t, "keyed event", handled))
	select {
	case name := <-handled:
		t.Fatalf("%s handled while key legacy was still busy", name)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	require.Equal(t, "legacy-1", receiveWithin(t, "first legacy event", handled))
	require.Equal(t, "legacy-2", receiveWithin(t, "second legacy event", handled))
}

// Intent: DispatchAll accepts all of its events or none of them.
func TestDispatcherDispatchAllIsAllOrNothing(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var mu sync.Mutex
	var handled []string
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(1),
		inmem.WithBufferSize(2),
		inmem.WithAdmissionTimeout(20*time.Millisecond),
	)

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			mu.Lock()
			handled = append(handled, eventName(ev))
			mu.Unlock()
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "in-flight"}))
	receiveWithin(t, "first handler start", started)
	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "queued"}))

	err := dispatcher.DispatchAll(context.Background(), []event.Event{
		testEvent{kind: "order.event", name: "fits"},
		testEvent{kind: "order.event", name: "does-not-fit"},
	})
	require.ErrorIs(t, err, inmem.ErrAdmissionTimeout)

	close(release)
	require.NoError(t, dispatcher.Shutdown(context.Background()))
	require.Equal(t, []string{"in-flight", "queued"}, handled)
}

// Intent: a DispatchAll larger than the buffer is accepted once the queue is
// empty instead of waiting forever.
func TestDispatcherDispatchAllLargerThanBuffer(t *testing.T) {
	var count atomic.Int32
	dispatcher := newStartedDispatcher(t, inmem.WithBufferSize(1))

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(context.Context, event.Event) {
			count.Add(1)
		},
	}))

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, dispatcher.DispatchAll(ctx, []event.Event{
		testEvent{kind: "order.event", name: "1"},
		testEvent{kind: "order.event", name: "2"},
		testEvent{kind: "order.event", name: "3"},
	}))
	require.NoError(t, dispatcher.Shutdown(context.Background()))
	require.Equal(t, int32(3), count.Load())
}

// Intent: with several workers, an interrupted close reports every event in
// flight and every event still queued, in acceptance order.
func TestDispatcherCloseInterruptedReportsAllWorkers(t *testing.T) {
	interrupted := make(chan inmem.ShutdownInterruptedContext, 1)
	started := make(chan struct{}, 2)
	block := make(chan struct{})
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(2),
		inmem.WithShutdownInterruptedHandler(func(ctx inmem.ShutdownInterruptedContext) {
			interrupted <- ctx
		}),
	)
	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(context.Context, event.Event) {
			started <- struct{}{}
			<-block
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), keyed("a", "a1")))
	require.NoError(t, dispatcher.Dispatch(context.Background(), keyed("b", "b1")))
	receiveWithin(t, "first worker", started)
	receiveWithin(t, "second worker", started)
	require.NoError(t, dispatcher.Dispatch(context.Background(), keyed("a", "a2")))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, dispatcher.Shutdown(ctx), context.DeadlineExceeded)
	close(block)

	snapshot := receiveWithin(t, "close interrupted hook", interrupted)
	require.Equal(t, []event.Event{keyed("a", "a1"), keyed("b", "b1")}, snapshot.InFlight)
	require.Equal(t, []event.Event{keyed("a", "a2")}, snapshot.Pending)
}

// Intent: waiting calls are admitted first come, first served. A batch that
// needs more space than one freed slot keeps its place, so single events
// dispatched after it cannot starve it.
func TestDispatcherWaitingCallsAdmittedInArrivalOrder(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var mu sync.Mutex
	var handled []string
	dispatcher := newStartedDispatcher(t, inmem.WithWorkers(1), inmem.WithBufferSize(2))

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			mu.Lock()
			handled = append(handled, eventName(ev))
			mu.Unlock()
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "in-flight"}))
	receiveWithin(t, "first handler start", started)
	require.NoError(t, dispatcher.DispatchAll(context.Background(), []event.Event{
		testEvent{kind: "order.event", name: "queued-1"},
		testEvent{kind: "order.event", name: "queued-2"},
	}))

	batch := make(chan error, 1)
	go func() {
		batch <- dispatcher.DispatchAll(context.Background(), []event.Event{
			testEvent{kind: "order.event", name: "batch-1"},
			testEvent{kind: "order.event", name: "batch-2"},
		})
	}()
	time.Sleep(20 * time.Millisecond)
	single := make(chan error, 1)
	go func() {
		single <- dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "single"})
	}()
	time.Sleep(20 * time.Millisecond)

	close(release)
	require.NoError(t, receiveWithin(t, "batch dispatch", batch))
	require.NoError(t, receiveWithin(t, "single dispatch", single))
	require.NoError(t, dispatcher.Shutdown(context.Background()))
	require.Equal(t, []string{"in-flight", "queued-1", "queued-2", "batch-1", "batch-2", "single"}, handled)
}

// Intent: a waiting call that times out passes its place on, so the call
// behind it is admitted when space frees.
func TestDispatcherTimedOutWaitPassesTurnOn(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	dispatcher := newStartedDispatcher(t,
		inmem.WithWorkers(1),
		inmem.WithBufferSize(1),
		inmem.WithAdmissionTimeout(200*time.Millisecond),
	)
	t.Cleanup(func() { require.NoError(t, dispatcher.Shutdown(context.Background())) })

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(context.Context, event.Event) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
		},
	}))

	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "in-flight"}))
	receiveWithin(t, "first handler start", started)
	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "queued"}))

	timedOut := make(chan error, 1)
	go func() {
		timedOut <- dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "timed-out"})
	}()
	time.Sleep(100 * time.Millisecond)
	next := make(chan error, 1)
	go func() {
		next <- dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "next"})
	}()

	select {
	case err := <-timedOut:
		require.ErrorIs(t, err, inmem.ErrAdmissionTimeout)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the first waiter to time out")
	}
	close(release)
	require.NoError(t, receiveWithin(t, "next dispatch", next))
}

type panickingKey struct{ testEvent }

func (panickingKey) Key() string { panic("key failed") }

// Intent: a panicking key leaves the dispatcher usable and queues none of the
// batch.
func TestDispatcherPanickingKeyQueuesNothing(t *testing.T) {
	handled := make(chan string, 2)
	dispatcher := newStartedDispatcher(t)

	require.NoError(t, dispatcher.Subscribe(handlerFunc{
		kinds: []event.Kind{"order.event"},
		handle: func(_ context.Context, ev event.Event) {
			handled <- eventName(ev)
		},
	}))

	require.PanicsWithValue(t, "key failed", func() {
		_ = dispatcher.DispatchAll(context.Background(), []event.Event{
			testEvent{kind: "order.event", name: "before-panic"},
			panickingKey{testEvent{kind: "order.event", name: "panics"}},
		})
	})
	require.NoError(t, dispatcher.Dispatch(context.Background(), testEvent{kind: "order.event", name: "after"}))
	require.NoError(t, dispatcher.Shutdown(context.Background()))
	close(handled)
	var names []string
	for name := range handled {
		names = append(names, name)
	}
	require.Equal(t, []string{"after"}, names)
}

func TestDispatcherLifecycleStates(t *testing.T) {
	t.Run("dispatch before start returns ErrNotStarted", func(t *testing.T) {
		d := inmem.New()
		require.ErrorIs(t, d.Dispatch(context.Background(), testEvent{kind: "order.paid"}), inmem.ErrNotStarted)
		require.NoError(t, d.Shutdown(context.Background()))
	})

	t.Run("double start returns lifecycle.ErrAlreadyRunning", func(t *testing.T) {
		d := inmem.New()
		require.NoError(t, d.Start(context.Background()))
		t.Cleanup(func() { require.NoError(t, d.Shutdown(context.Background())) })
		require.ErrorIs(t, d.Start(context.Background()), lifecycle.ErrAlreadyRunning)
	})

	t.Run("start after shutdown returns lifecycle.ErrStopped", func(t *testing.T) {
		d := inmem.New()
		require.NoError(t, d.Shutdown(context.Background()))
		require.ErrorIs(t, d.Start(context.Background()), lifecycle.ErrStopped)
	})

	t.Run("start with canceled ctx fails immediately", func(t *testing.T) {
		d := inmem.New()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, d.Start(ctx), context.Canceled)
	})

	t.Run("repeat shutdown with expired ctx after clean stop does not interrupt", func(t *testing.T) {
		var interrupted atomic.Int32
		d := newStartedDispatcher(t, inmem.WithShutdownInterruptedHandler(func(inmem.ShutdownInterruptedContext) {
			interrupted.Add(1)
		}))
		require.NoError(t, d.Shutdown(context.Background()))

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		for range 50 {
			require.NoError(t, d.Shutdown(canceledCtx))
		}
		require.Zero(t, interrupted.Load(), "repeat Shutdown(canceledCtx) falsely reported interruption")
	})
}

// Intent: Subscribe reports a handler it cannot register instead of
// dropping it silently.
func TestDispatcherSubscribeErrors(t *testing.T) {
	d := newStartedDispatcher(t)

	require.ErrorIs(t, d.Subscribe(nil), event.ErrNilHandler)
	require.ErrorIs(t, d.Subscribe(handlerFunc{}), event.ErrNoListening)
	require.ErrorIs(t, d.Subscribe(handlerFunc{kinds: []event.Kind{"a", ""}}), event.ErrEmptyKind)
	require.NoError(t, d.Subscribe(handlerFunc{kinds: []event.Kind{"a"}}))

	require.NoError(t, d.Shutdown(context.Background()))
	require.ErrorIs(t, d.Subscribe(handlerFunc{kinds: []event.Kind{"a"}}), event.ErrDispatcherClosed)
}

type typedPaid struct{}

func (typedPaid) Kind() event.Kind { return "typed.paid" }

type otherPaid struct{}

func (otherPaid) Kind() event.Kind { return "typed.paid" }

// Intent: a typed handler receiving another Go type under its Kind is
// reported through the panic hook, not dropped silently.
func TestDispatcherReportsTypedHandlerMismatch(t *testing.T) {
	panics := make(chan inmem.PanicContext, 1)
	d := newStartedDispatcher(t, inmem.WithPanicHandler(func(pc inmem.PanicContext) { panics <- pc }))
	t.Cleanup(func() { require.NoError(t, d.Shutdown(context.Background())) })
	require.NoError(t, event.Bind(d, func(context.Context, typedPaid) {}))

	require.NoError(t, d.Dispatch(context.Background(), otherPaid{}))
	pc := receiveWithin(t, "panic report", panics)
	err, ok := pc.Panic.(error)
	require.True(t, ok, "panic value %v is not an error", pc.Panic)
	require.ErrorIs(t, err, event.ErrInvalidEvent)
}
