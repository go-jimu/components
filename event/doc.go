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
// records them in the transaction. Either way handlers see committed state
// only, and a DispatchAll error rolls the use case back.
//
// # Handlers
//
// A Handler returns the kinds it reacts to from Listening, and Handle receives
// each accepted event of those kinds. Single-event handlers use Bind (or
// NewHandler plus Subscribe) to derive the Kind and type-check at compile
// time; a typed handler accepts both the value and the pointer form of its
// event, and panics with ErrInvalidEvent on another Go type under its Kind,
// which the dispatcher recovers and reports. Multi-event handlers implement
// Handler directly. Subscribe reports a handler it cannot register.
//
// Handle returns no error: best-effort dispatchers neither retry nor report
// handler failures. Must-run handlers whose effects must not be lost implement
// event/outbox.Handler instead.
package event
