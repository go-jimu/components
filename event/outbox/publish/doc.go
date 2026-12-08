// Package publish publishes an integration message from a must-run handler,
// so that every retry of an event publishes the same message. It is the
// producer half of the at-least-once path whose consumer half is
// github.com/go-jimu/components/message/inbox: the Outbox Relay runs the
// handler until Publish succeeds, and the consumer's Inbox drops the repeats
// by message ID.
//
// Read by task:
//   - Publishing a domain event as an integration message: "Usage",
//     "Translation".
//   - Handling a failed publish: "Failures".
//
// # Usage
//
// Bind one message per line in runtime composition; the lines list what a
// bounded context publishes:
//
//	err := publish.Bind(ob, "user.publish-user-registered", pub, translate.UserRegistered)
//
// Bind registers the event type on the Outbox and subscribes a must-run
// handler under the name, as github.com/go-jimu/components/event/outbox.Bind
// does, so the name keys the handler's records and stays stable across
// versions. To publish several messages for one event, Bind once per message:
// each binding has its own records, retries, and message IDs.
//
// The message ID is the Delivery key of the event, the same on every retry of
// it and different for every binding, so an Inbox deduplicates the retries
// and nothing else. Handle publishes on the Relay's ctx, which carries the
// trace of the dispatching request when the Outbox has WithPropagator; wrap
// pub with message.PropagatingPublisher to carry it on.
//
// # Translation
//
// translate maps an event to an Outgoing, which is a message.Message without
// its ID. It is a plain function of the event: a retry runs it again on the
// stored event, so it must build the same message from it every time. Take
// OccurredAt from the event, never from the clock: a zero one, which
// message.New would fill with the time of each attempt, fails the record, see
// "Failures". Kind defaults to message.KindOf(Payload).
//
// translate runs on the event as stored in the outbox record, so a record
// written by an older version runs through the current translate. Treat a
// field the older event lacks as its zero value, as "Events" in package
// outbox describes.
//
// Which fields leave the bounded context is the decision of the published
// contract; the package maps nothing by itself.
//
// # Failures
//
// The error of Publish is returned to the Relay, which retries the event; an
// error wrapping message.ErrPermanent fails the record instead. These fail
// the record with outbox.ErrPermanent, since every retry repeats them:
//   - the handler runs outside an Outbox Relay, so it has no Delivery;
//   - translate returns a nil Payload, a Kind that is empty after the
//     default, or a zero OccurredAt.
//
// A panic in translate is not one of them: the Relay recovers it as a
// transient failure and retries the record forever, so it never shows in
// Store.Failed. Guard every field an older stored event may lack, such as a
// nil pointer, instead of dereferencing it.
//
// A failed record returns to pending when a Relay that runs its handler
// starts, so deploying a fixed translate publishes it.
package publish
