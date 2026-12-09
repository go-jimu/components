package event

import (
	"context"
	"errors"
	"fmt"
	"reflect"
)

var (
	// ErrNilHandler reports a nil Handler, or a nil callback given to
	// NewHandler or Bind.
	ErrNilHandler = errors.New("event: handler is nil")

	// ErrNilSubscriber reports that Bind received a nil Subscriber.
	ErrNilSubscriber = errors.New("event: subscriber is nil")

	// ErrNoListening reports a Handler whose Listening returns no kinds.
	ErrNoListening = errors.New("event: handler listens to no kinds")

	// ErrEmptyKind reports a Handler whose Listening returns an empty Kind.
	ErrEmptyKind = errors.New("event: kind is empty")

	// ErrInvalidEvent reports that an event type cannot report a non-empty
	// Kind from its zero value, or that a typed Handler received another Go
	// type under its Kind.
	ErrInvalidEvent = errors.New("event: event type is invalid")
)

type typedHandler[E Event] struct {
	kind Kind
	fn   func(context.Context, E)
	// alt is the other form of E: *E for a value E, the element type for a
	// pointer E.
	alt reflect.Type
}

func (h typedHandler[E]) Listening() []Kind {
	return []Kind{h.kind}
}

func (h typedHandler[E]) Handle(ctx context.Context, ev Event) {
	if typed, ok := ev.(E); ok {
		h.fn(ctx, typed)
		return
	}
	if typed, ok := h.convert(ev); ok {
		h.fn(ctx, typed)
		return
	}
	panic(fmt.Errorf("%w: handler of %s for %s got %T", ErrInvalidEvent, h.kind, reflect.TypeFor[E](), ev))
}

// convert turns the other form of E (pointer or value) into E.
func (h typedHandler[E]) convert(ev Event) (E, bool) {
	var zero E
	if h.alt == nil || ev == nil || reflect.TypeOf(ev) != h.alt {
		return zero, false
	}
	v := reflect.ValueOf(ev)
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return zero, false
		}
		typed, ok := v.Elem().Interface().(E)
		return typed, ok
	}
	ptr := reflect.New(v.Type())
	ptr.Elem().Set(v)
	typed, ok := ptr.Interface().(E)
	return typed, ok
}

// NewHandler constructs a typed Handler for a single domain event type E. It
// derives the Kind from E's zero value and accepts both E and its pointer (or,
// for a pointer E, its value) form. Another Go type under the same Kind is a
// wiring bug: Handle panics with an error matching ErrInvalidEvent, which a
// dispatcher recovers and reports. It returns ErrNilHandler for a nil fn and
// ErrInvalidEvent wrapped when E's zero value has an empty Kind or panics
// while reporting it. For an event handler of several event types, implement
// Handler directly.
func NewHandler[E Event](fn func(context.Context, E)) (Handler, error) {
	if fn == nil {
		return nil, ErrNilHandler
	}
	kind, err := kindOf[E]()
	if err != nil {
		return nil, err
	}
	typ := reflect.TypeFor[E]()
	var alt reflect.Type
	if typ.Kind() == reflect.Pointer {
		alt = typ.Elem()
	} else if typ.Kind() != reflect.Interface {
		alt = reflect.PointerTo(typ)
	}
	return typedHandler[E]{kind: kind, fn: fn, alt: alt}, nil
}

// Bind constructs a typed Handler for E with NewHandler and subscribes it to
// sub in one step. It returns ErrNilSubscriber, the NewHandler errors, or the
// error Subscribe returns.
func Bind[E Event](sub Subscriber, fn func(context.Context, E)) error {
	if sub == nil {
		return ErrNilSubscriber
	}
	h, err := NewHandler(fn)
	if err != nil {
		return err
	}
	return sub.Subscribe(h)
}

func kindOf[E Event]() (kind Kind, err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("%w: zero %s cannot report its Kind", ErrInvalidEvent, reflect.TypeFor[E]())
		}
	}()
	var zero E
	// A pointer E reports its Kind from a fresh value rather than nil, so an
	// event with a value-receiver Kind works as a pointer too.
	if typ := reflect.TypeFor[E](); typ.Kind() == reflect.Pointer {
		if fresh, ok := reflect.New(typ.Elem()).Interface().(E); ok {
			zero = fresh
		}
	}
	kind = zero.Kind()
	if kind == "" {
		return "", fmt.Errorf("%w: %s has an empty Kind", ErrInvalidEvent, reflect.TypeFor[E]())
	}
	return kind, nil
}
