package inmem_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/inmem"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
	"github.com/stretchr/testify/require"
)

func newManager(t *testing.T) *transaction.Manager {
	t.Helper()
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	require.NoError(t, err)
	return manager
}

// recordNames subscribes a handler that sends the name of every handled
// "tx.event" to the returned channel.
func recordNames(t *testing.T, d *inmem.Dispatcher) <-chan string {
	t.Helper()
	handled := make(chan string, 16)
	require.NoError(t, d.Subscribe(handlerFunc{
		kinds:  []event.Kind{"tx.event"},
		handle: func(_ context.Context, ev event.Event) { handled <- eventName(ev) },
	}))
	return handled
}

func txEvent(name string) testEvent { return testEvent{kind: "tx.event", name: name} }

// Intent: an event dispatched inside a transaction must not run before that
// transaction commits. With one worker the queue is FIFO, so an event
// dispatched outside the transaction afterwards is handled only after any
// event already queued.
func TestDispatchInTransactionWaitsForCommit(t *testing.T) {
	d := newStartedDispatcher(t, inmem.WithWorkers(1))
	t.Cleanup(func() { require.NoError(t, d.Shutdown(context.Background())) })
	handled := recordNames(t, d)
	manager := newManager(t)

	err := manager.Within(context.Background(), func(ctx context.Context) error {
		require.NoError(t, d.Dispatch(ctx, txEvent("in-tx")))
		require.NoError(t, d.Dispatch(context.Background(), txEvent("outside")))
		require.Equal(t, "outside", receiveWithin(t, "event dispatched outside the transaction", handled))
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "in-tx", receiveWithin(t, "event dispatched in the transaction", handled))
}

// Intent: a rolled-back transaction's events never run.
func TestDispatchInRolledBackTransactionIsDropped(t *testing.T) {
	d := newStartedDispatcher(t, inmem.WithWorkers(1))
	t.Cleanup(func() { require.NoError(t, d.Shutdown(context.Background())) })
	handled := recordNames(t, d)
	manager := newManager(t)
	rollback := errors.New("rollback")

	err := manager.Within(context.Background(), func(ctx context.Context) error {
		require.NoError(t, d.Dispatch(ctx, txEvent("rolled-back")))
		return rollback
	})
	require.ErrorIs(t, err, rollback)

	require.NoError(t, d.Dispatch(context.Background(), txEvent("sentinel")))
	require.Equal(t, "sentinel", receiveWithin(t, "sentinel event", handled))
}

// Intent: every DispatchAll of one transaction is queued at commit in
// dispatch order.
func TestDispatchInTransactionKeepsDispatchOrder(t *testing.T) {
	d := newStartedDispatcher(t, inmem.WithWorkers(1))
	t.Cleanup(func() { require.NoError(t, d.Shutdown(context.Background())) })
	handled := recordNames(t, d)
	manager := newManager(t)

	err := manager.Within(context.Background(), func(ctx context.Context) error {
		require.NoError(t, d.DispatchAll(ctx, []event.Event{txEvent("first"), txEvent("second")}))
		return d.Dispatch(ctx, txEvent("third"))
	})
	require.NoError(t, err)
	for _, want := range []string{"first", "second", "third"} {
		require.Equal(t, want, receiveWithin(t, want, handled))
	}
}

// Intent: a dispatcher that cannot accept events reports it synchronously so
// the use case's transaction rolls back.
func TestDispatchInTransactionRejectsSynchronously(t *testing.T) {
	manager := newManager(t)

	notStarted := inmem.New()
	err := manager.Within(context.Background(), func(ctx context.Context) error {
		return notStarted.Dispatch(ctx, txEvent("not-started"))
	})
	require.ErrorIs(t, err, inmem.ErrNotStarted)

	closed := newStartedDispatcher(t)
	require.NoError(t, closed.Shutdown(context.Background()))
	err = manager.Within(context.Background(), func(ctx context.Context) error {
		return closed.Dispatch(ctx, txEvent("closed"))
	})
	require.ErrorIs(t, err, event.ErrDispatcherClosed)
}

// Intent: when the dispatcher closes between dispatch and commit, the
// committed transaction is not affected and the dropped event is reported.
func TestDispatchRejectedAfterCommitIsReported(t *testing.T) {
	records := make(chan logRecord, 16)
	d := newStartedDispatcher(t, inmem.WithLogger(slog.New(recordingHandler{records: records})))
	manager := newManager(t)

	err := manager.Within(context.Background(), func(ctx context.Context) error {
		require.NoError(t, d.Dispatch(ctx, txEvent("late")))
		return d.Shutdown(context.Background())
	})
	require.NoError(t, err)

	for {
		record := receiveLogWithin(t, "rejection log", records)
		if record.message == "domain event dispatch rejected" {
			require.Equal(t, slog.LevelError, record.level)
			require.Equal(t, "tx.event", record.attrs["event_kind"])
			return
		}
	}
}

// Intent: a ctx whose transaction already ended is a caller bug: keeping it
// past Within must not silently dispatch.
func TestDispatchWithEndedTransactionFails(t *testing.T) {
	d := newStartedDispatcher(t)
	t.Cleanup(func() { require.NoError(t, d.Shutdown(context.Background())) })
	manager := newManager(t)

	var kept context.Context
	require.NoError(t, manager.Within(context.Background(), func(ctx context.Context) error {
		kept = ctx
		return nil
	}))
	require.ErrorIs(t, d.Dispatch(kept, txEvent("kept")), transaction.ErrTransactionDone)
}

// Intent: handlers of committed events read a SourceContext outside the
// ended transaction, so repository calls on it never hit a dead transaction.
func TestDispatchInTransactionSourceContextIsOutsideTransaction(t *testing.T) {
	d := newStartedDispatcher(t)
	t.Cleanup(func() { require.NoError(t, d.Shutdown(context.Background())) })
	sourceErr := make(chan error, 1)
	require.NoError(t, d.Subscribe(handlerFunc{
		kinds: []event.Kind{"tx.event"},
		handle: func(ctx context.Context, _ event.Event) {
			source, ok := inmem.SourceContext(ctx)
			if !ok {
				sourceErr <- errors.New("no source context")
				return
			}
			sourceErr <- transaction.AfterCommit(source, func(context.Context) {})
		},
	}))
	manager := newManager(t)

	require.NoError(t, manager.Within(context.Background(), func(ctx context.Context) error {
		return d.Dispatch(ctx, txEvent("committed"))
	}))
	require.ErrorIs(t, receiveWithin(t, "source context check", sourceErr), transaction.ErrNoTransaction)
}
