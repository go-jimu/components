package observe_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/go-jimu/components/observe"
)

type traceCtxKey struct{}
type baggageCtxKey struct{}

func TestCarrierGetSetKeysClone(t *testing.T) {
	c := observe.Carrier{}
	c.Set("traceparent", "00-abc-def-01")
	c.Set("tracestate", "k=v")

	if got := c.Get("traceparent"); got != "00-abc-def-01" {
		t.Fatalf("Get(traceparent) = %q", got)
	}
	if got := c.Get("missing"); got != "" {
		t.Fatalf("Get(missing) = %q, want empty", got)
	}
	keys := c.Keys()
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"traceparent", "tracestate"}) {
		t.Fatalf("Keys = %v", keys)
	}

	cloned := c.Clone()
	cloned.Set("traceparent", "mutated")
	if c.Get("traceparent") != "00-abc-def-01" {
		t.Fatal("Clone shared backing map")
	}
	if (observe.Carrier{}).Clone() != nil {
		t.Fatal("empty Clone must return nil")
	}
}

func TestNewPropagatorAndMultiPropagator(t *testing.T) {
	traceProp := observe.NewPropagator(
		func(ctx context.Context, c observe.Carrier) {
			if v, ok := ctx.Value(traceCtxKey{}).(string); ok {
				c.Set("traceparent", v)
			}
		},
		func(ctx context.Context, c observe.Carrier) context.Context {
			if v := c.Get("traceparent"); v != "" {
				return context.WithValue(ctx, traceCtxKey{}, v)
			}
			return ctx
		},
	)
	baggageProp := observe.NewPropagator(
		func(ctx context.Context, c observe.Carrier) {
			if v, ok := ctx.Value(baggageCtxKey{}).(string); ok {
				c.Set("baggage", v)
			}
		},
		func(ctx context.Context, c observe.Carrier) context.Context {
			if v := c.Get("baggage"); v != "" {
				return context.WithValue(ctx, baggageCtxKey{}, v)
			}
			return ctx
		},
	)

	prop := observe.MultiPropagator(nil, observe.NopPropagator(), traceProp, baggageProp)
	src := context.WithValue(context.Background(), traceCtxKey{}, "trace-1")
	src = context.WithValue(src, baggageCtxKey{}, "tenant=acme")

	carrier := observe.Carrier{}
	prop.Inject(src, carrier)

	dst := prop.Extract(context.Background(), carrier)
	if dst.Value(traceCtxKey{}) != "trace-1" || dst.Value(baggageCtxKey{}) != "tenant=acme" {
		t.Fatalf("extracted values = (%v, %v)", dst.Value(traceCtxKey{}), dst.Value(baggageCtxKey{}))
	}

	// Nop and single-item MultiPropagator shortcuts.
	if observe.MultiPropagator(nil, observe.NopPropagator()) != observe.NopPropagator() {
		t.Fatal("empty MultiPropagator should return NopPropagator")
	}
	single := observe.MultiPropagator(traceProp)
	c2 := observe.Carrier{}
	single.Inject(src, c2)
	if c2.Get("traceparent") != "trace-1" {
		t.Fatalf("single MultiPropagator inject failed: %v", c2)
	}
}

func TestObserverMultiOrderingAndSafety(t *testing.T) {
	var order []string
	var seenResult observe.Result

	outer := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		order = append(order, "start:outer:"+op.Component)
		ctx = context.WithValue(ctx, traceCtxKey{}, "span-outer")
		return ctx, func(res observe.Result) {
			seenResult = res
			order = append(order, "end:outer:"+string(res.Outcome))
		}
	})
	inner := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		if ctx.Value(traceCtxKey{}) != "span-outer" {
			t.Errorf("inner observer did not see outer ctx value")
		}
		order = append(order, "start:inner:"+op.Action)
		return ctx, func(res observe.Result) {
			order = append(order, "end:inner:"+string(res.Outcome))
		}
	})

	obs := observe.MultiObserver(nil, observe.NopObserver(), outer, inner)
	ctx, end := obs.Start(context.Background(), observe.Operation{
		Component: "event.outbox",
		Action:    "handle",
		Kind:      "order.paid",
	})
	if ctx.Value(traceCtxKey{}) != "span-outer" {
		t.Fatal("derived ctx missing outer value")
	}
	boom := errors.New("boom")
	end(observe.Result{Outcome: observe.OutcomeRetried, Err: boom, Duration: 5 * time.Millisecond})

	want := []string{"start:outer:event.outbox", "start:inner:handle", "end:inner:retried", "end:outer:retried"}
	if !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if !errors.Is(seenResult.Err, boom) || seenResult.Duration != 5*time.Millisecond {
		t.Fatalf("result = %+v", seenResult)
	}

	// Nil ObserverFunc and empty Multi are safe no-ops.
	var nilFn observe.ObserverFunc
	c, done := nilFn.Start(context.Background(), observe.Operation{})
	if c == nil {
		t.Fatal("nil ObserverFunc returned nil ctx")
	}
	done(observe.Result{})
	if observe.MultiObserver(nil, observe.NopObserver()) != observe.NopObserver() {
		t.Fatal("empty Multi should return NopObserver")
	}
}

type badNilObserver struct{}

func (badNilObserver) Start(context.Context, observe.Operation) (context.Context, func(observe.Result)) {
	return nil, nil
}

type badNilPropagator struct{}

func (badNilPropagator) Inject(context.Context, observe.Carrier) {}
func (badNilPropagator) Extract(context.Context, observe.Carrier) context.Context {
	return nil
}

func TestSafeHelpersAndNops(t *testing.T) {
	// Direct nop invocations.
	nopP := observe.NopPropagator()
	c := observe.Carrier{}
	nopP.Inject(context.Background(), c)
	if got := nopP.Extract(context.Background(), c); got == nil {
		t.Fatal("NopPropagator.Extract returned nil")
	}
	nopO := observe.NopObserver()
	ctx, end := nopO.Start(context.Background(), observe.Operation{})
	if ctx == nil {
		t.Fatal("NopObserver.Start returned nil ctx")
	}
	end(observe.Result{})

	// Safe helpers survive nil / broken implementations without panicking.
	ctx, end = observe.Start(context.Background(), badNilObserver{}, observe.Operation{Component: "x"})
	if ctx == nil {
		t.Fatal("observe.Start returned nil ctx")
	}
	end(observe.Result{Outcome: observe.OutcomeSuccess})

	ctx, end = observe.Start(context.Background(), nil, observe.Operation{})
	if ctx == nil {
		t.Fatal("observe.Start(nil) returned nil ctx")
	}
	end(observe.Result{})

	observe.Inject(context.Background(), nil, c)
	observe.Inject(context.Background(), badNilPropagator{}, c)
	if got := observe.Extract(context.Background(), badNilPropagator{}, observe.Carrier{"k": "v"}); got == nil {
		t.Fatal("observe.Extract returned nil")
	}
}

func TestOperationAttrKeys(t *testing.T) {
	tests := []struct {
		component string
		want      observe.AttrKeys
	}{
		{observe.ComponentEventInmem, observe.AttrKeys{Kind: "event_kind", Key: "event_key", ID: "record_id", Handler: "event_handler"}},
		{observe.ComponentEventOutbox, observe.AttrKeys{Kind: "event_kind", Key: "event_key", ID: "record_id", Handler: "event_handler"}},
		{observe.ComponentMessage, observe.AttrKeys{Kind: "message_kind", Key: "message_key", ID: "message_id", Handler: "consumer"}},
		{observe.ComponentMessageInbox, observe.AttrKeys{Kind: "message_kind", Key: "message_key", ID: "message_id", Handler: "consumer"}},
		{observe.ComponentTask, observe.AttrKeys{Kind: "task_kind", Key: "key", ID: "task_id", Handler: "handler"}},
		{observe.ComponentIdempotency, observe.AttrKeys{Kind: "kind", Key: "idempotency_key", ID: "id", Handler: "handler"}},
		{"cache", observe.AttrKeys{Kind: "kind", Key: "key", ID: "id", Handler: "handler"}},
		{"", observe.AttrKeys{Kind: "kind", Key: "key", ID: "id", Handler: "handler"}},
	}
	for _, tt := range tests {
		if got := (observe.Operation{Component: tt.component}).AttrKeys(); got != tt.want {
			t.Errorf("AttrKeys(%q) = %+v, want %+v", tt.component, got, tt.want)
		}
	}
}

func TestRoleString(t *testing.T) {
	tests := map[observe.Role]string{
		observe.RoleInternal: "internal",
		observe.RoleProducer: "producer",
		observe.RoleConsumer: "consumer",
		observe.Role(9):      "Role(9)",
	}
	for role, want := range tests {
		if got := role.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
	var zero observe.Operation
	if zero.Role != observe.RoleInternal {
		t.Errorf("zero Role = %v, want internal", zero.Role)
	}
}
