package message_test

import (
	"context"
	"testing"
	"time"

	"github.com/go-jimu/components/message"
	"github.com/go-jimu/components/observe"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type traceKey struct{}

// ctxPropagator injects the traceKey value of ctx as "traceparent".
var ctxPropagator = observe.NewPropagator(
	func(ctx context.Context, c observe.Carrier) {
		if v, ok := ctx.Value(traceKey{}).(string); ok {
			c.Set("traceparent", v)
		}
	},
	nil,
)

type capturingPublisher struct{ got []message.Message }

func (p *capturingPublisher) Publish(_ context.Context, msg message.Message) error {
	p.got = append(p.got, msg)
	return nil
}

// Intent: composition wires trace injection once, so no publish site can
// forget it; the rest of the message is unchanged.
func TestPropagatingPublisherInjectsTrace(t *testing.T) {
	inner := &capturingPublisher{}
	pub := message.PropagatingPublisher(inner, ctxPropagator)
	occurred := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	msg, err := message.New("billing.invoice", wrapperspb.String("inv-1"),
		message.WithID("msg-1"), message.WithKey("order-1"), message.WithOccurredAt(occurred),
		message.WithHeader("tenant", "t-1"))
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.WithValue(context.Background(), traceKey{}, "trace-1")
	if err := pub.Publish(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if len(inner.got) != 1 {
		t.Fatalf("published %d messages, want 1", len(inner.got))
	}
	got := inner.got[0]
	if got.Headers()["traceparent"] != "trace-1" || got.Headers()["tenant"] != "t-1" {
		t.Fatalf("headers = %v, want traceparent=trace-1 and tenant=t-1", got.Headers())
	}
	if got.ID() != "msg-1" || got.Kind() != "billing.invoice" || got.Key() != "order-1" ||
		!got.OccurredAt().Equal(occurred) || !proto.Equal(got.Payload(), msg.Payload()) {
		t.Fatalf("message metadata changed: %+v", got)
	}
}

// Intent: a header the message already carries is explicit and wins.
func TestPropagatingPublisherKeepsExplicitHeaders(t *testing.T) {
	inner := &capturingPublisher{}
	pub := message.PropagatingPublisher(inner, ctxPropagator)
	msg, err := message.New("billing.invoice", wrapperspb.String("inv-1"), message.WithHeader("traceparent", "explicit"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), traceKey{}, "trace-1")
	if err := pub.Publish(ctx, msg); err != nil {
		t.Fatal(err)
	}
	if got := inner.got[0].Headers()["traceparent"]; got != "explicit" {
		t.Fatalf("traceparent = %q, want explicit", got)
	}
}

func TestPropagatingPublisherWithoutPropagatorIsPassThrough(t *testing.T) {
	inner := &capturingPublisher{}
	if pub := message.PropagatingPublisher(inner, nil); pub != message.Publisher(inner) {
		t.Fatalf("PropagatingPublisher(inner, nil) = %v, want inner", pub)
	}
	if pub := message.PropagatingPublisher(nil, ctxPropagator); pub != nil {
		t.Fatalf("PropagatingPublisher(nil, prop) = %v, want nil", pub)
	}
}
