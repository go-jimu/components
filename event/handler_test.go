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
	t.Run("dispatches matching concrete type and ignores mismatched type", func(t *testing.T) {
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
		h.Handle(context.Background(), sameKindDifferentType{})
		if got != "" {
			t.Fatalf("mismatched event invoked handler: %q", got)
		}
		h.Handle(context.Background(), paidEvent{OrderID: "o-1"})
		if got != "o-1" {
			t.Fatalf("got = %q, want o-1", got)
		}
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
