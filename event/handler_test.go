package event_test

import (
	"context"
	"errors"
	"testing"

	"github.com/go-jimu/components/event"
)

type paidEvent struct {
	OrderID string
}

func (paidEvent) Kind() event.Kind { return "order.paid" }

type emptyKindEvent struct{}

func (emptyKindEvent) Kind() event.Kind { return "" }

type ptrPanicEvent struct{ id string }

func (e *ptrPanicEvent) Kind() event.Kind { return event.Kind(e.id) }

type sameKindDifferentType struct{}

func (sameKindDifferentType) Kind() event.Kind { return "order.paid" }

func TestNewHandler(t *testing.T) {
	t.Run("dispatches matching concrete type", func(t *testing.T) {
		var got string
		h, err := event.NewHandler(func(_ context.Context, e paidEvent) {
			got = e.OrderID
		})
		if err != nil {
			t.Fatalf("NewHandler: %v", err)
		}
		if len(h.Listening()) != 1 || h.Listening()[0] != "order.paid" {
			t.Fatalf("Listening = %v, want [order.paid]", h.Listening())
		}
		h.Handle(context.Background(), paidEvent{OrderID: "o-1"})
		if got != "o-1" {
			t.Fatalf("got = %q, want o-1", got)
		}
	})

	// Intent: the value and pointer forms of one event type are the same
	// fact, so a typed handler accepts both instead of dropping one.
	t.Run("value handler accepts a pointer event", func(t *testing.T) {
		var got string
		h, err := event.NewHandler(func(_ context.Context, e paidEvent) { got = e.OrderID })
		if err != nil {
			t.Fatalf("NewHandler: %v", err)
		}
		h.Handle(context.Background(), &paidEvent{OrderID: "o-2"})
		if got != "o-2" {
			t.Fatalf("got = %q, want o-2", got)
		}
	})

	t.Run("pointer handler accepts a value event", func(t *testing.T) {
		var got string
		h, err := event.NewHandler(func(_ context.Context, e *paidEvent) { got = e.OrderID })
		if err != nil {
			t.Fatalf("NewHandler: %v", err)
		}
		h.Handle(context.Background(), paidEvent{OrderID: "o-3"})
		if got != "o-3" {
			t.Fatalf("got = %q, want o-3", got)
		}
	})

	// Intent: another Go type under the same Kind is a wiring bug; it must
	// surface (the dispatcher recovers and reports the panic) rather than be
	// silently dropped.
	t.Run("panics on another type with the same kind", func(t *testing.T) {
		h, err := event.NewHandler(func(context.Context, paidEvent) {})
		if err != nil {
			t.Fatalf("NewHandler: %v", err)
		}
		defer func() {
			recovered := recover()
			err, ok := recovered.(error)
			if !ok || !errors.Is(err, event.ErrInvalidEvent) {
				t.Fatalf("recovered %v, want an error matching ErrInvalidEvent", recovered)
			}
		}()
		h.Handle(context.Background(), sameKindDifferentType{})
	})

	t.Run("rejects nil callback", func(t *testing.T) {
		_, err := event.NewHandler[paidEvent](nil)
		if !errors.Is(err, event.ErrNilHandler) {
			t.Fatalf("err = %v, want ErrNilHandler", err)
		}
	})

	t.Run("rejects empty kind", func(t *testing.T) {
		_, err := event.NewHandler(func(context.Context, emptyKindEvent) {})
		if !errors.Is(err, event.ErrInvalidEvent) {
			t.Fatalf("err = %v, want ErrInvalidEvent", err)
		}
	})

	t.Run("rejects pointer zero value that panics on Kind", func(t *testing.T) {
		_, err := event.NewHandler(func(context.Context, *ptrPanicEvent) {})
		if !errors.Is(err, event.ErrInvalidEvent) {
			t.Fatalf("err = %v, want ErrInvalidEvent", err)
		}
	})
}

type recordingSubscriber struct {
	handlers []event.Handler
	err      error
}

func (s *recordingSubscriber) Subscribe(h event.Handler) error {
	if s.err != nil {
		return s.err
	}
	s.handlers = append(s.handlers, h)
	return nil
}

func TestBind(t *testing.T) {
	t.Run("subscribes a typed handler", func(t *testing.T) {
		sub := &recordingSubscriber{}
		var got string
		if err := event.Bind(sub, func(_ context.Context, e paidEvent) { got = e.OrderID }); err != nil {
			t.Fatalf("Bind: %v", err)
		}
		if len(sub.handlers) != 1 {
			t.Fatalf("subscribed %d handlers, want 1", len(sub.handlers))
		}
		sub.handlers[0].Handle(context.Background(), paidEvent{OrderID: "o-4"})
		if got != "o-4" {
			t.Fatalf("got = %q, want o-4", got)
		}
	})

	t.Run("returns the subscriber error", func(t *testing.T) {
		boom := errors.New("boom")
		if err := event.Bind(&recordingSubscriber{err: boom}, func(context.Context, paidEvent) {}); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want boom", err)
		}
	})

	t.Run("rejects a nil subscriber or callback", func(t *testing.T) {
		if err := event.Bind(nil, func(context.Context, paidEvent) {}); !errors.Is(err, event.ErrNilSubscriber) {
			t.Fatalf("err = %v, want ErrNilSubscriber", err)
		}
		if err := event.Bind[paidEvent](&recordingSubscriber{}, nil); !errors.Is(err, event.ErrNilHandler) {
			t.Fatalf("err = %v, want ErrNilHandler", err)
		}
	})

	t.Run("rejects an invalid event type", func(t *testing.T) {
		if err := event.Bind(&recordingSubscriber{}, func(context.Context, emptyKindEvent) {}); !errors.Is(err, event.ErrInvalidEvent) {
			t.Fatalf("err = %v, want ErrInvalidEvent", err)
		}
	})
}
