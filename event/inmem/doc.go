// Package inmem provides a concurrent in-memory best-effort domain event
// dispatcher, ordered per key.
//
// Read by task:
//   - Composing the runtime: "Lifecycle", "Shutdown".
//   - Dispatching from a use case: "Dispatch", "Transactions".
//   - Writing a handler: see github.com/go-jimu/components/event.
//   - Controlling concurrency and backpressure: "Ordering", "Capacity".
//
// # Lifecycle
//
// New constructs a Dispatcher without starting background goroutines. Subscribe
// every handler, call Start during startup, and call Shutdown during shutdown
// after entry points stop dispatching and before downstream clients close.
//
// # Dispatch
//
// Dispatch and DispatchAll report admission only: whether the dispatcher
// accepted the events, never whether handlers succeeded. DispatchAll accepts
// all of its events or none, and calls waiting for queue space are admitted in
// arrival order.
//
// The ctx passed in carries values only. Its cancellation and deadline do not
// reject events: the events of a committed transaction must not be dropped
// because the client disconnected. Handlers run asynchronously on a context
// owned by the dispatcher.
//
// Events are rejected when the dispatcher has not been started (ErrNotStarted),
// is closed (event.ErrDispatcherClosed), or the queue stayed full for the
// admission timeout (ErrAdmissionTimeout). Each rejected event is logged at
// Error with its kind and key on the caller's ctx.
//
// # Transactions
//
// When ctx is in a transaction (see github.com/go-jimu/components/transaction),
// DispatchAll registers the events with the transaction instead of queueing
// them: they are queued, in dispatch order, when the transaction commits, and
// dropped when it rolls back, so handlers never observe uncommitted state. This
// follows the after-commit semantics of Spring's @TransactionalEventListener
// and Django's transaction.on_commit.
//
// Inside a transaction, DispatchAll returns ErrNotStarted or
// event.ErrDispatcherClosed at once, rolling the transaction back. Queueing
// happens after the commit, in the transaction's AfterCommit hook, so a
// rejection there (the dispatcher closed in between, or ErrAdmissionTimeout)
// cannot affect the committed transaction: it is logged and reported to the
// Observer like any other rejection. Waiting for queue space delays Within's
// return by at most the admission timeout. Events of a transaction whose commit
// outcome is unknown (transaction.ErrOutcomeUnknown) are dropped, as best-effort
// delivery allows.
//
// A ctx in no transaction queues at once. A ctx whose transaction has ended
// returns transaction.ErrTransactionDone. Handlers of committed events read the
// ctx passed to Within, which is in no transaction, through SourceContext.
//
// # Ordering
//
// Dispatcher handles events on a pool of workers, five by default, so handlers
// and option hooks run concurrently. Ordering is per key, from event.Keyed or
// WithKeyFunc: events with the same key run one at a time in acceptance order.
// Events with different keys, or no key, run concurrently. Handlers of one
// event run in subscription order.
//
// # Capacity
//
// A running handler holds a worker, so set WithHandlerTimeout and keep handlers
// responsive to ctx. A handler that dispatches follow-up events with the ctx
// Handle received never waits for queue space, avoiding deadlock. That holds
// only until Handle returns: a goroutine the handler leaves behind dispatches
// with that ctx as any caller does, waiting for space and failing with
// ErrAdmissionTimeout.
//
// # Shutdown
//
// Shutdown stops external admission once idle: it keeps accepting follow-up
// events until the queue is empty and no handler is running, then returns nil
// and rejects further dispatches with event.ErrDispatcherClosed.
//
// When Shutdown's ctx ends first, Shutdown rejects new events, cancels the
// contexts of running handlers, drops pending events, reports both (see
// WithShutdownInterruptedHandler), and returns ctx.Err().
//
// # Durability
//
// Delivery is best-effort and in memory: events queued or running when the
// process exits are lost. Subscribe must-run handlers to
// github.com/go-jimu/components/event/outbox instead.
package inmem
