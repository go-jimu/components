// Package message provides protobuf-first integration messages for direct,
// non-transactional communication across bounded contexts or services. Domain
// facts inside one bounded context belong in github.com/go-jimu/components/event.
//
// Application code depends on this package only: it publishes through
// Publisher and subscribes Handler values through Subscriber. A provider
// adapter, such as github.com/go-jimu/contrib/message/kafka, implements those
// interfaces and lifecycle.Runner and is imported in runtime composition only.
// For transactional consumer deduplication, see
// github.com/go-jimu/components/message/inbox.
//
// Read by task:
//   - Publishing a message: "Kind", "Publishing".
//   - Writing a message handler: "Kind", "Message handlers", "Middleware",
//     "Failures".
//   - Composing a consumer: "Consuming".
//   - Writing a provider adapter: "Providers", "Failures".
//
// # Kind
//
// Kind is the semantic contract that routes a message to its message handlers
// and names its payload type. For protobuf payloads, derive it with KindOf,
// which returns the payload's protobuf full name, such as
// "user.integration.v1.UserRegisteredV1". Use the same KindOf call on every
// side: when constructing the message, when registering the payload factory,
// and in Handler.Listening. Version a contract by versioning the protobuf
// package or message name, which changes the Kind with it.
//
// Write a Kind by hand only when it must name something other than one
// generated message type: a payload type shared by several facts, such as a
// well-known wrapper type, or a name fixed by an existing external contract.
// Declare that Kind once as a constant and use the constant on every side.
//
// # Publishing
//
// Build the message at the publication boundary and publish it:
//
//	payload := &userv1.UserRegisteredV1{UserId: user.ID}
//	msg, err := message.New(message.KindOf(payload), payload, message.WithKey(user.ID))
//	if err != nil {
//		return err
//	}
//	return publisher.Publish(ctx, msg)
//
// A message published from a must-run event handler of
// github.com/go-jimu/components/event/outbox is retried with its event, and
// each retry must carry the same ID for a consumer to deduplicate it: bind
// such an event handler with
// github.com/go-jimu/components/event/outbox/publish.Bind, which sets the ID,
// instead of calling New in it.
//
// Runtime composition wraps the provider's Publisher once with
// PropagatingPublisher(pub, propagator), so every message carries the trace of
// its Publish ctx without each publish site passing WithTrace. A header the
// message already carries, such as one set by WithTrace, wins.
//
// # Consuming
//
// Compose a consumer in this order, before it starts consuming:
//
//  1. Build a PayloadRegistry and pass it to the provider as its
//     PayloadResolver, for example kafka.WithPayloadResolver.
//  2. Subscribe each message handler as "Message handlers" describes. Bind[P]
//     registers the payload factory too; register the factories of a message
//     handler subscribed with Subscriber.Subscribe with
//     PayloadRegistry.Register.
//  3. Run the provider via github.com/go-jimu/components/lifecycle.
//
// # Message handlers
//
// Choose how to implement a message handler by cardinality:
//   - Single-message handlers: prefer Bind[P] or NewHandler[P], which derive
//     Kind via KindOf (overridable with WithKind), validate the protobuf
//     pointer type at construction, and reject unexpected payload types with
//     ErrPermanent.
//   - Multi-message handlers (such as forwarders or generic middleware
//     adapters): implement Handler directly and type-assert msg.Payload().
//
// Handle returns nil when the message is fully handled, and the provider marks
// delivery complete. Return a non-nil error only when the provider should
// apply its failure policy, such as retry or dead-letter. Providers may
// deliver a message more than once, so make message handlers idempotent, for
// example with message/inbox keyed by Message.ID.
//
// # Middleware
//
// Chain wraps a Handler's Handle with Middleware, for logging (Logging),
// observation hooks (Observing), trace extraction (Propagating), or inbox
// deduplication (message/inbox.Inbox.Middleware), and keeps its Listening:
//
//	subscriber.Subscribe(message.Chain(handler,
//		message.Propagating(prop),
//		message.Observing(obs),
//		message.Logging(logger)))
//
// # Failures
//
// Failures come in two layers:
//
//   - Handler.Handle returns a message-level failure for one delivered
//     message. Each provider documents its failure policy for these: retry,
//     dead-letter, drop, or record.
//   - Runtime-level failures surface from lifecycle.Runner.Run so an outer
//     supervisor can shut the process down cleanly.
//
// A message-level failure that matches ErrPermanent (aliased to
// retry.ErrPermanent) is one retrying cannot fix, such as a payload that
// breaks its published contract. A message handler marks it by wrapping
// ErrPermanent, as in fmt.Errorf("%w: email is required",
// message.ErrPermanent), and stays free of provider packages. A provider's
// default failure policy does not retry it.
//
// # Providers
//
// A provider adapter:
//   - maps Kind, ID, OccurredAt, Key, and Headers onto its broker envelope,
//     such as a topic and record headers;
//   - owns the broker runtime and implements lifecycle.Runner (Run/Shutdown),
//     and lifecycle.Readier when Run joins the broker before it consumes;
//   - decodes each payload into the target its PayloadResolver returns, then
//     routes the message, usually through a Router, which also implements
//     Subscriber;
//   - does not retry a Handle error that matches ErrPermanent under its
//     default failure policy;
//   - applies its failure policy to a Handle error and logs the failure at the
//     level that policy implies, such as Warn for a retry and Error for a lost
//     message; Logging records it at Debug only.
package message
