// Package inmem provides a concurrent in-memory best-effort domain event
// dispatcher, ordered per key.
//
// Read by task:
//   - Composing the runtime: "Lifecycle", "Shutdown".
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
// Handle received never waits for queue space, avoiding deadlock.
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
