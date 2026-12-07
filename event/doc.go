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
// aggregate, then hands the drained events to a Dispatcher:
//
//	if err := repo.Save(ctx, order); err != nil {
//		return err
//	}
//	return dispatcher.DispatchAll(ctx, order.Events.Drain())
//
// # Handlers
//
// A Handler returns the kinds it reacts to from Listening, and Handle receives
// each accepted event of those kinds. Single-event handlers can use NewHandler
// to derive the Kind and type-check at compile time; multi-event handlers
// implement Handler directly.
//
// Handle returns no error: best-effort dispatchers neither retry nor report
// handler failures. Must-run handlers whose effects must not be lost implement
// event/outbox.Handler instead.
package event
