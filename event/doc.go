// Package event defines domain event contracts for use inside one bounded
// context: facts an aggregate raises, collected in an Events field and
// dispatched after the aggregate is persisted.
//
// Pick the runtime package by durability requirement:
//   - event/inmem: concurrent in-memory best-effort dispatch, ordered per key.
//   - event/outbox: transactional must-run dispatch, recording events in the
//     use case's transaction and running them after commit until they succeed.
//
// Integration messages that cross bounded contexts or services belong in
// github.com/go-jimu/components/message.
//
// # Usage
//
// An aggregate records facts in an Events field; a use case saves the
// aggregate and hands the drained events to a Dispatcher inside the same
// transaction, whichever Dispatcher runtime composition supplies:
//
//	return transactor.Within(ctx, func(ctx context.Context) error {
//		if err := repo.Save(ctx, order); err != nil {
//			return err
//		}
//		return dispatcher.DispatchAll(ctx, order.Events.Drain())
//	})
//
// event/inmem queues the events when the transaction commits; event/outbox
// records them in the transaction. Either way event handlers see committed
// state only, and a DispatchAll error rolls the use case back.
//
// # Event handlers
//
// A Handler returns the kinds it reacts to from Listening, and Handle receives
// each accepted event of those kinds. An event handler of one event type uses
// Bind, or NewHandler and Subscribe, which derive the Kind and type-check at
// compile time; one of several event types implements Handler directly. A
// typed event handler takes its event as a value or a pointer; another Go type
// under its Kind panics with ErrInvalidEvent, which the dispatcher recovers
// and reports.
//
// Handle returns no error: best-effort dispatchers neither retry nor report
// event handler failures. Must-run event handlers whose effects must not be
// lost implement event/outbox.Handler instead.
package event
