package message_test

import (
	"context"
	"errors"
	"testing"

	"github.com/go-jimu/components/message"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/retry"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type msgTraceKey struct{}

func TestNewHandlerAndBind(t *testing.T) {
	reg := message.NewPayloadRegistry()
	router := message.NewRouter()

	var seenA, seenB string
	if err := message.Bind(reg, router, func(_ context.Context, _ message.Message, p *wrapperspb.StringValue) error {
		seenA = p.GetValue()
		return nil
	}); err != nil {
		t.Fatalf("Bind A: %v", err)
	}
	// Second handler binding the exact same protobuf type is idempotent on registry.
	if err := message.Bind(reg, router, func(_ context.Context, _ message.Message, p *wrapperspb.StringValue) error {
		seenB = p.GetValue()
		return nil
	}); err != nil {
		t.Fatalf("Bind B: %v", err)
	}

	kind := message.KindOf(&wrapperspb.StringValue{})
	// Conflicting Go type under the same Kind is rejected.
	if err := message.Bind(reg, router, func(_ context.Context, _ message.Message, _ *structpb.Struct) error {
		return nil
	}, message.WithKind(kind)); !errors.Is(err, message.ErrDuplicateKind) {
		t.Fatalf("conflicting Bind = %v, want ErrDuplicateKind", err)
	}

	resolved, err := reg.Resolve(kind)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if _, ok := resolved.(*wrapperspb.StringValue); !ok {
		t.Fatalf("resolved type = %T, want *wrapperspb.StringValue", resolved)
	}

	msg, err := message.New(kind, wrapperspb.String("hello"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := router.Handle(context.Background(), msg); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if seenA != "hello" || seenB != "hello" {
		t.Fatalf("seen = (%q, %q), want (hello, hello)", seenA, seenB)
	}
}

func TestNewHandlerCustomKindAndValidation(t *testing.T) {
	// Interface type parameter P = proto.Message must be rejected.
	if _, err := message.NewHandler(func(context.Context, message.Message, proto.Message) error {
		return nil
	}); !errors.Is(err, message.ErrInvalidPayloadType) {
		t.Fatalf("interface P = %v, want ErrInvalidPayloadType", err)
	}

	// Nil callback rejected.
	if _, err := message.NewHandler[*wrapperspb.StringValue](nil); !errors.Is(err, message.ErrNilHandler) {
		t.Fatalf("nil fn = %v, want ErrNilHandler", err)
	}

	// Empty explicit WithKind rejected.
	if _, err := message.NewHandler(func(context.Context, message.Message, *wrapperspb.StringValue) error {
		return nil
	}, message.WithKind("")); !errors.Is(err, message.ErrEmptyKind) {
		t.Fatalf("empty WithKind = %v, want ErrEmptyKind", err)
	}

	// Custom Kind works and type mismatch returns unified ErrPermanent.
	h, err := message.NewHandler(func(_ context.Context, _ message.Message, _ *wrapperspb.StringValue) error {
		return nil
	}, message.WithKind("custom.event.v1"))
	if err != nil {
		t.Fatalf("NewHandler custom kind: %v", err)
	}
	if len(h.Listening()) != 1 || h.Listening()[0] != "custom.event.v1" {
		t.Fatalf("Listening = %v", h.Listening())
	}

	wrongMsg, err := message.New("custom.event.v1", wrapperspb.Int64(42))
	if err != nil {
		t.Fatal(err)
	}
	err = h.Handle(context.Background(), wrongMsg)
	if !errors.Is(err, message.ErrPermanent) || !errors.Is(err, retry.ErrPermanent) {
		t.Fatalf("mismatch err = %v, want ErrPermanent", err)
	}
}

func TestBindValidation(t *testing.T) {
	reg := message.NewPayloadRegistry()
	router := message.NewRouter()
	fn := func(context.Context, message.Message, *wrapperspb.StringValue) error { return nil }

	if err := message.Bind(nil, router, fn); !errors.Is(err, message.ErrNilRegistry) {
		t.Fatalf("nil registry = %v", err)
	}
	if err := message.Bind(reg, nil, fn); !errors.Is(err, message.ErrNilSubscriber) {
		t.Fatalf("nil subscriber = %v", err)
	}
	if err := message.Bind[*wrapperspb.StringValue](reg, router, nil); !errors.Is(err, message.ErrNilHandler) {
		t.Fatalf("nil fn = %v", err)
	}
}

func TestTracePropagationAndObservingMiddleware(t *testing.T) {
	prop := observe.NewPropagator(
		func(ctx context.Context, c observe.Carrier) {
			if id, ok := ctx.Value(msgTraceKey{}).(string); ok {
				c.Set("traceparent", id)
			}
		},
		func(ctx context.Context, c observe.Carrier) context.Context {
			if id := c.Get("traceparent"); id != "" {
				return context.WithValue(ctx, msgTraceKey{}, id)
			}
			return ctx
		},
	)

	var gotOutcomes []observe.Outcome
	var gotOps []observe.Operation
	obs := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		gotOps = append(gotOps, op)
		return ctx, func(res observe.Result) {
			gotOutcomes = append(gotOutcomes, res.Outcome)
		}
	})

	reg := message.NewPayloadRegistry()
	router := message.NewRouter()

	var seenTrace any
	if err := message.Bind(reg, router, func(ctx context.Context, _ message.Message, p *wrapperspb.StringValue) error {
		seenTrace = ctx.Value(msgTraceKey{})
		if p.GetValue() == "bad" {
			return retry.Permanent(errors.New("bad payload"))
		}
		return nil
	}, message.WithMiddleware(message.Propagating(prop), message.Observing(obs))); err != nil {
		t.Fatalf("Bind: %v", err)
	}

	pubCtx := context.WithValue(context.Background(), msgTraceKey{}, "00-msg-trace-1")
	kind := message.KindOf(&wrapperspb.StringValue{})
	msgOK, err := message.New(kind, wrapperspb.String("ok"), message.WithTrace(pubCtx, prop))
	if err != nil {
		t.Fatal(err)
	}
	if err := router.Handle(context.Background(), msgOK); err != nil {
		t.Fatalf("Handle ok: %v", err)
	}
	if seenTrace != "00-msg-trace-1" {
		t.Fatalf("seenTrace = %v, want 00-msg-trace-1", seenTrace)
	}
	// The row of "Observation" in package observe.
	wantOp := observe.Operation{
		Component: observe.ComponentMessage, Action: observe.ActionHandle, Role: observe.RoleConsumer,
		Kind: string(kind), Key: msgOK.Key(), ID: msgOK.ID(),
	}
	if len(gotOps) != 1 || gotOps[0] != wantOp {
		t.Fatalf("ops = %+v, want [%+v]", gotOps, wantOp)
	}

	msgBad, err := message.New(kind, wrapperspb.String("bad"))
	if err != nil {
		t.Fatal(err)
	}
	if err := router.Handle(context.Background(), msgBad); !errors.Is(err, message.ErrPermanent) {
		t.Fatalf("Handle bad = %v, want ErrPermanent", err)
	}

	if len(gotOutcomes) != 2 || gotOutcomes[0] != observe.OutcomeSuccess || gotOutcomes[1] != observe.OutcomePermanent {
		t.Fatalf("outcomes = %v, want [success permanent]", gotOutcomes)
	}
}

type failingSubscriber struct {
	err error
}

func (f failingSubscriber) Subscribe(message.Handler) error {
	return f.err
}

func TestMessageBindRollsBackOnSubscribeError(t *testing.T) {
	reg := message.NewPayloadRegistry()
	subErr := errors.New("subscriber closed")

	err := message.Bind(reg, failingSubscriber{err: subErr}, func(context.Context, message.Message, *wrapperspb.StringValue) error {
		return nil
	})
	if !errors.Is(err, subErr) {
		t.Fatalf("Bind err = %v, want %v", err, subErr)
	}
	if _, err := reg.Resolve(message.KindOf(&wrapperspb.StringValue{})); !errors.Is(err, message.ErrUnknownKind) {
		t.Fatalf("Resolve after rollback = %v, want ErrUnknownKind", err)
	}
}

func TestMessageObservingClosesSpanOnPanicAndNopPropagating(t *testing.T) {
	var gotRes observe.Result
	var ended bool
	obs := observe.ObserverFunc(func(ctx context.Context, _ observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(res observe.Result) {
			ended = true
			gotRes = res
		}
	})

	msg, err := message.New(message.KindOf(&wrapperspb.StringValue{}), wrapperspb.String("x"), message.WithTrace(context.Background(), observe.NopPropagator()))
	if err != nil {
		t.Fatal(err)
	}

	h := message.Propagating(nil)(message.Propagating(observe.NopPropagator())(message.Observing(obs)(func(context.Context, message.Message) error {
		panic("unrecovered-msg-panic")
	})))

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = h(context.Background(), msg)
	}()

	if recovered != "unrecovered-msg-panic" {
		t.Fatalf("recovered = %v, want unrecovered-msg-panic", recovered)
	}
	if !ended || gotRes.Outcome != observe.OutcomePanic || !gotRes.Final {
		t.Fatalf("ended=%v res=%+v, want ended=true OutcomePanic Final=true", ended, gotRes)
	}

	if err := message.Propagating(observe.NopPropagator())(nil)(context.Background(), msg); !errors.Is(err, message.ErrNilHandler) {
		t.Fatalf("nop Propagating nil next = %v, want ErrNilHandler", err)
	}
	if err := message.Observing(obs)(nil)(context.Background(), msg); !errors.Is(err, message.ErrNilHandler) {
		t.Fatalf("Observing nil next = %v, want ErrNilHandler", err)
	}
	if err := message.Logging(nil)(nil)(context.Background(), msg); !errors.Is(err, message.ErrNilHandler) {
		t.Fatalf("Logging nil next = %v, want ErrNilHandler", err)
	}
}
