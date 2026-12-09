// Package outbox runs must-run event handlers: domain event handlers whose
// effects must not be lost. A use case dispatches events inside its
// transaction; the Outbox writes them, in that same transaction, as one record
// per must-run event handler that listens to them, and its Relay runs each
// record after commit until the must-run event handler succeeds. An event is
// recorded exactly when the business change commits, and every recorded event
// runs at least once. Best-effort event handlers stay on
// github.com/go-jimu/components/event/inmem.Dispatcher; see
// "Must-run event handlers".
//
// Read by task:
//   - Composing the runtime: "Runtime composition", "Relay", "Shutdown".
//   - Writing a use case: "Dispatch".
//   - Writing a must-run event handler: "Must-run event handlers", "Events",
//     "Failures", "Context".
//   - Operating it: "Failures", "Leases".
//   - Writing a Store adapter: "Writing a store".
//
// # Runtime composition
//
// An Outbox keeps its records in one table of one database, through its
// Store, and use cases dispatch to it in Within of that database's
// transaction.Manager. Give each Outbox its own table, also next to another
// Outbox on the same database, such as with a technology adapter's table
// option: a Relay reports every must-run event handler in its table it has
// not subscribed, see "Relay". Outbox implements event.Dispatcher and
// lifecycle.Runner:
//
//	registry := outbox.NewRegistry()
//	ob, err := outbox.New(store, registry,     // store from a technology adapter
//		outbox.WithOwner(podName),
//		outbox.WithBestEffort(inmemDispatcher))
//	_ = outbox.Bind(ob, "projector", handleOrderPaid) // one-step register + subscribe
//	_ = group.AddRunner("outbox", ob)                  // or lifecycle.Adapt for uber/fx
//	...
//	_ = group.Run(signalCtx)                           // shuts ob down, see "Shutdown"
//
// The Outbox is the use cases' event.Dispatcher. Run the Relay in every
// process that dispatches; Relays of several processes share the records,
// see "Leases".
//
// # Dispatch
//
// Dispatch inside the transaction, after the aggregate is saved, and return
// the error: it means the events cannot be recorded, so the transaction rolls
// back.
//
//	return manager.Within(ctx, func(ctx context.Context) error {
//		if err := repo.Save(ctx, order); err != nil {
//			return err
//		}
//		return dispatcher.DispatchAll(ctx, order.Events.Drain())
//	})
//
// DispatchAll buffers the events in the transaction, and the first dispatch
// registers a BeforeCommit hook that writes the records. Each record holds
// the transaction's events its must-run event handler listens to, in
// dispatch order; an event no must-run event handler listens to goes only to
// WithBestEffort. The Relay sees a record once its transaction has
// committed, and a rolled back transaction leaves none.
//
// BeforeCommit hooks run in registration order. Register a hook that
// dispatches, such as a unit of work that saves aggregates and dispatches
// their events, before the transaction's first dispatch. A dispatch from a
// hook registered later returns ErrDispatchAfterFlush and rolls the
// transaction back, keeping one record per must-run event handler per
// transaction, and so the order of its events.
//
// DispatchAll accepts all of its events or none. It returns:
//   - transaction.ErrNoTransaction outside Within, and
//     transaction.ErrTransactionDone on a ctx kept past its transaction;
//   - transaction.ErrForeignTransaction in another database's transaction,
//     when a must-run event handler listens to one of the events; events
//     only WithBestEffort receives dispatch in any transaction;
//   - ErrInvalidEvent wrapped for a nil event, or one a must-run event
//     handler listens to whose Validate fails, see "Events";
//   - ErrUnregisteredKind wrapped for an event a must-run event handler
//     listens to whose type is not registered, see "Events";
//   - ErrDispatchAfterFlush, as above.
//
// A failed DispatchAll in a live transaction also fails that transaction's
// commit with the same error, through a BeforeCommit hook: the business change
// commits together with its events or not at all, even when fn drops the
// error.
//
// DispatchAll keeps working after Shutdown: the events are recorded unleased,
// for the Relay of another instance or of the next run.
//
// # Must-run event handlers
//
// Choose how to implement a must-run event handler by cardinality:
//   - Single-event ones: prefer Bind[E] (one-step registration +
//     subscription) or NewHandler[E], which derive Kind and enforce type
//     safety at compile time.
//   - Multi-event ones (such as read-model projectors or forwarders):
//     implement Handler directly, register each event type with Register[E],
//     and subscribe with Outbox.Subscribe.
//
// A must-run event handler's Name keys its records, so keep it stable across
// versions and refactorings; records under a retired name wait for an
// operator, see "Relay". Chain wraps a Handler with Middleware.
//
// Handle runs at least once: again when a Relay stops before storing its
// success, or when a lease expires mid-run. Write each must-run event handler
// as a reconciler: it reads the aggregate's current state and applies it with
// a version check, so a rerun or a stale event changes nothing. Deduplicate
// effects outside the database by DeliveryFrom(ctx).Key(), which is the same
// on every retry of that event. To publish an integration message, bind the
// must-run event handler with
// github.com/go-jimu/components/event/outbox/publish.Bind, which makes that
// key the message ID.
//
// Writes in the Store's database can take effect exactly once instead: make
// them in one transaction of that database, on the ctx Handle received, and
// call MarkDone inside it. MarkDone stores the event's progress in that
// transaction, so the writes and the progress commit together or not at
// all, even when the commit's reply is lost. That transaction completes the
// event, so make it the last thing Handle does: run other effects before it,
// since one after it is lost if it fails. Without MarkDone, the transactions
// Handle opens are effects like any other, which a rerun repeats.
//
// Order holds within a record: a must-run event handler runs one
// transaction's events in dispatch order, each after the previous one
// succeeded. Records of different transactions run concurrently and in any
// order, even for one aggregate; the reconciler's version check absorbs that.
//
// Best-effort event handlers, such as cache invalidation or metrics,
// subscribe to the event/inmem.Dispatcher passed to WithBestEffort. It
// receives every event of a committed transaction right after commit.
//
// # Events
//
// Records store events as JSON. Register each event type a must-run event
// handler listens to; the Registry decodes stored events back into that Go
// type, so Handle receives the type that was dispatched. A Kind maps to one Go
// type: re-registering the exact same Go type is idempotent, while binding a
// different Go type to the same Kind returns ErrDuplicateKind.
//
// Decoding does not catch most incompatible changes. A field missing from
// the stored JSON, or stored under another name, decodes as its zero value
// without an error; only a stored value of a conflicting JSON type, such as a
// string for an int, fails the record.
//
// So evolve a type compatibly while records of it may be pending, in both
// directions:
//   - A field you add is a zero value in older records: the must-run event
//     handler must accept that zero value, or Validate rejects it, see below.
//   - A field already released keeps its JSON name and its meaning.
//   - A change that cannot follow these rules gets a new Kind and a new Go
//     type. Keep the old type registered, and its must-run event handlers
//     subscribed, until Store.Counts shows no records left for them.
//
// An event type may implement Validate() error to reject values it cannot
// handle, such as a required field left zero. It runs when a must-run event
// handler's event is dispatched and after every decode. Give Validate a value
// receiver when the type is registered as a value; Register rejects a
// Validate on the pointer only, which would never run.
//
// # Leases
//
// A Relay runs a record only under a lease, taken by Claim for WithLease
// under the Relay's WithOwner. A record committed while its Outbox's Relay
// runs is leased to that Relay at insert and handed to it after commit, so it
// runs as soon as a worker is free; other records wait for a claim, and so
// does a handed-over record whose lease expires before a worker takes it.
//
// Once a lease expires, another Relay may claim the record. The first
// Relay's updates then return ErrLeaseLost, so one Relay stores the outcome,
// though both may have run the must-run event handler. So the Handle ctx ends
// when the lease expires: a must-run event handler that honors ctx returns,
// and the record is retried. Size WithLease above the time the slowest record
// takes to run.
//
// Attempts, and the Delivery's Attempt, count leases taken, not must-run
// event handler runs: they fence a lease, so they only grow, even for a
// record released unstarted at Shutdown.
//
// # Relay
//
// Run is the Relay. At start it puts the failed records of its subscribed
// must-run event handlers back to pending, and logs at Error the records of
// must-run event handler names this Outbox has not subscribed. Then it runs
// records handed over at commit, and every WithPollInterval claims due
// records of its must-run event handlers, up to WithBatchSize and its free
// workers.
//
// # Failures
//
//   - Transient: an error from Handle, or a panic. The record is retried
//     after WithBackoff (a retry.Backoff, exponential 1s..5m with full jitter
//     by default), forever.
//   - Permanent: an error wrapping ErrPermanent (aliased to
//     retry.ErrPermanent), or an event that does not decode or fails its
//     Validate. The record fails and keeps the error in LastError.
//   - Failed records go back to pending when a Relay that runs their
//     must-run event handler starts, so deploying a fix retries them.
//   - Skipping is the operator's decision: list failed records with
//     Store.Failed, then call Store.Skip with the record's ID and Progress.
//
// Every failure is logged with the record ID, must-run event handler,
// attempt, and event, and reported to WithObserver.
//
// # Context
//
// Handle runs on a ctx owned by the Relay, which outlives the request that
// dispatched. It carries the Delivery and, with WithPropagator, the trace:
// Inject runs on the ctx of the transaction's first dispatch, its carrier is
// stored in the records, and Extract derives the Handle ctx from it. The ctx
// ends when the record's lease expires, see "Leases", or when Shutdown forces
// cancellation.
//
// # Shutdown
//
// Call Shutdown after the servers and workers that dispatch have finished.
// Ending Run's ctx drains the same way without a bound; only Shutdown's ctx
// cancels running must-run event handlers (see "Two-phase shutdown" in
// package lifecycle). Shutdown cancels polling, including a Claim in flight,
// releases handed-over records not yet started, and waits for running
// records. A Claim the store committed just before it was canceled leaves its
// records to wait for their lease to expire. Dispatches after Shutdown are
// still recorded, see "Dispatch". If ctx ends first, Shutdown cancels the
// contexts of running must-run event handlers and returns ctx.Err(). The
// WithBestEffort dispatcher owns its own lifecycle (start it before Outbox so
// LIFO shuts Outbox down first).
//
// # Writing a store
//
// A technology adapter implements Store over the database the
// transaction.Manager runs on. The method docs define each operation; these
// rules bind them:
//
//  1. Insert writes through the adapter's transaction-bound session, so
//     records commit and roll back with the business data. CheckTransaction
//     resolves that session and drops it: it returns the session's error,
//     the one Insert would return, and writes nothing. DispatchAll calls it
//     on the first must-run dispatch of each transaction.
//  2. Claim is atomic across processes, as with SELECT ... FOR UPDATE SKIP
//     LOCKED and an update in one transaction.
//  3. Fencing: Advance, Complete, Retry, and Fail apply only while the record
//     is pending and leased to the Lease's owner and attempt, and return
//     ErrLeaseLost otherwise. Skip releases the lease, so later updates under
//     it are fenced out too.
//  4. Advance never lowers Progress. In a transaction of the Store's
//     database it writes in that transaction, through the adapter's
//     resolving session, and holds the record until that transaction ends,
//     as a row lock does; in another database's transaction it returns
//     transaction.ErrForeignTransaction. MarkDone relies on both.
//  5. Times come from the Relay's clock in each request; keep them at
//     millisecond precision or finer, and stamp UpdatedAt from the Store's
//     own process clock.
//  6. Record IDs, must-run event handler names, and lease owners compare
//     byte for byte, as Go compares strings: values that differ only in
//     letter case, trailing spaces, accents, or Unicode normalization are
//     different. Use a binary or byte-order collation, such as
//     utf8mb4_0900_bin in MySQL or "C" in PostgreSQL, and return an error
//     for a value the column cannot hold exactly, such as one past its
//     length limit, instead of cutting it.
//
// The adapter is done when outboxtest.TestStore passes against it on a real
// database.
package outbox
