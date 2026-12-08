package publish

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/outbox"
	"github.com/go-jimu/components/message"
	"google.golang.org/protobuf/proto"
)

// ErrNilPublisher means Bind got a nil message.Publisher.
var ErrNilPublisher = errors.New("publish: publisher is nil")

// Outgoing is the integration message translate builds from one event: a
// message.Message without its ID, which Bind supplies. See "Translation".
type Outgoing struct {
	// Kind routes the message; empty means message.KindOf(Payload).
	Kind message.Kind
	// Payload is the published contract. It must not be nil.
	Payload proto.Message
	// Key is the partition key, such as the aggregate ID.
	Key string
	// OccurredAt is when the fact occurred, taken from the event. It must not
	// be zero.
	OccurredAt time.Time
	// Headers are extension headers.
	Headers map[string]string
}

// Bind registers E on ob and subscribes, under name, a must-run handler that
// publishes translate(e) through pub with DeliveryFrom(ctx).Key() as the
// message ID. It returns ErrNilPublisher for a nil pub,
// outbox.ErrNilHandler for a nil translate, and the errors of outbox.Bind.
// See "Usage" and "Failures".
func Bind[E event.Event](
	ob *outbox.Outbox,
	name string,
	pub message.Publisher,
	translate func(E) Outgoing,
	opts ...outbox.HandlerOption,
) error {
	if pub == nil {
		return ErrNilPublisher
	}
	if translate == nil {
		return outbox.ErrNilHandler
	}
	return outbox.Bind(ob, name, handle(pub, translate), opts...)
}

func handle[E event.Event](pub message.Publisher, translate func(E) Outgoing) func(context.Context, E) error {
	return func(ctx context.Context, e E) error {
		delivery, ok := outbox.DeliveryFrom(ctx)
		if !ok {
			return fmt.Errorf("%w: publish %s: ctx carries no outbox delivery", outbox.ErrPermanent, e.Kind())
		}
		msg, err := build(delivery.Key(), translate(e))
		if err != nil {
			return fmt.Errorf("%w: publish %s: %w", outbox.ErrPermanent, e.Kind(), err)
		}
		if err := pub.Publish(ctx, msg); err != nil {
			return fmt.Errorf("publish %s as message %s: %w", msg.Kind(), msg.ID(), err)
		}
		return nil
	}
}

// errZeroOccurredAt means translate left Outgoing.OccurredAt zero, which
// message.New would fill with the time of each attempt.
var errZeroOccurredAt = errors.New("outgoing OccurredAt is zero")

func build(id string, out Outgoing) (message.Message, error) {
	if out.OccurredAt.IsZero() {
		return message.Message{}, errZeroOccurredAt
	}
	kind := out.Kind
	if kind == "" {
		kind = message.KindOf(out.Payload)
	}
	return message.New(kind, out.Payload,
		message.WithKey(out.Key),
		message.WithOccurredAt(out.OccurredAt),
		message.WithHeaders(out.Headers),
		message.WithID(id))
}
