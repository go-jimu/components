package event

import (
	"context"
	"errors"
)

// Kind identifies the kind of a domain event inside one bounded context and
// routes it to the event handlers that listen to it. Use one Kind per event
// type and a stable name such as "order.paid".
type Kind string

// Event is a domain fact raised inside one bounded context.
type Event interface {
	Kind() Kind
}

// ErrDispatcherClosed reports that a dispatcher cannot accept new events
// because it is shutting down or stopped.
var ErrDispatcherClosed = errors.New("event: dispatcher is closed")

// Keyed is implemented by events that carry an ordering key, usually the ID
// of the aggregate that raised them; an empty key means no key.
type Keyed interface {
	Key() string
}

// Collection stores pending domain events raised by an aggregate; Events
// implements it. Its methods are safe for concurrent use, but they do not
// synchronize other aggregate state or mutable values referenced by an Event.
type Collection interface {
	// Add records a pending event. A nil event is ignored.
	Add(Event)
	// Drain returns the pending events in acceptance order and clears them. An
	// Add concurrent with Drain is returned by either that Drain or the next.
	Drain() []Event
	// Len returns a snapshot of the number of pending events.
	Len() int
}

// Handler reacts to a domain event asynchronously; see "Event handlers".
//
// Subscribe reads Listening once. Handle receives each accepted event of
// those kinds and owns its failures: best-effort dispatchers do not retry it.
type Handler interface {
	Listening() []Kind
	Handle(context.Context, Event)
}

// Dispatcher accepts domain events for asynchronous handling. Its methods are
// safe for concurrent use. DispatchAll accepts all of its events or none; call
// it inside the use case's transaction and return its error, as "Usage"
// describes.
type Dispatcher interface {
	Dispatch(context.Context, Event) error
	DispatchAll(context.Context, []Event) error
}

// Subscriber registers event handlers for domain events. Subscribe every event
// handler before starting the dispatcher. Subscribe returns an error when it
// cannot register the event handler, such as ErrNilHandler, ErrNoListening,
// ErrEmptyKind, or ErrDispatcherClosed; it registers nothing then.
type Subscriber interface {
	Subscribe(Handler) error
}
