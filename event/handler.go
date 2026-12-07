package event

import (
	"context"
	"errors"
	"fmt"
	"reflect"
)

var (
	// ErrNilHandler reports that NewHandler received a nil callback.
	ErrNilHandler = errors.New("event: handler function is nil")

	// ErrInvalidEvent reports that an event type cannot report a non-empty
	// Kind from its zero value.
	ErrInvalidEvent = errors.New("event: event type is invalid")
)

type typedHandler[E Event] struct {
	kind Kind
	fn   func(context.Context, E)
}

func (h typedHandler[E]) Listening() []Kind {
	return []Kind{h.kind}
}

func (h typedHandler[E]) Handle(ctx context.Context, ev Event) {
	typed, ok := ev.(E)
	if !ok {
		return
	}
	h.fn(ctx, typed)
}

// NewHandler constructs a typed Handler for a single domain event type E. It
// derives the Kind from E's zero value and skips events of any other Go type.
// It returns ErrNilHandler for a nil fn and ErrInvalidEvent wrapped when E's
// zero value has an empty Kind or panics while reporting it. For multi-event
// handlers, implement Handler directly.
func NewHandler[E Event](fn func(context.Context, E)) (Handler, error) {
	if fn == nil {
		return nil, ErrNilHandler
	}
	kind, err := kindOf[E]()
	if err != nil {
		return nil, err
	}
	return typedHandler[E]{kind: kind, fn: fn}, nil
}

func kindOf[E Event]() (kind Kind, err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("%w: zero %s cannot report its Kind", ErrInvalidEvent, reflect.TypeFor[E]())
		}
	}()
	var zero E
	kind = zero.Kind()
	if kind == "" {
		return "", fmt.Errorf("%w: %s has an empty Kind", ErrInvalidEvent, reflect.TypeFor[E]())
	}
	return kind, nil
}
