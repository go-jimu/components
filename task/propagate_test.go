package task_test

import (
	"context"
	"testing"

	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/task"
)

type traceKey struct{}

var ctxPropagator = observe.NewPropagator(
	func(ctx context.Context, c observe.Carrier) {
		if v, ok := ctx.Value(traceKey{}).(string); ok {
			c.Set("traceparent", v)
		}
	},
	nil,
)

type capturingEnqueuer struct {
	got  []task.Task
	opts [][]task.EnqueueOption
}

func (e *capturingEnqueuer) Enqueue(_ context.Context, t task.Task, opts ...task.EnqueueOption) error {
	e.got = append(e.got, t)
	e.opts = append(e.opts, opts)
	return nil
}

var welcomeDef = task.Definition{Kind: "email.welcome", Queue: "default"}

// Intent: composition wires trace injection once for every enqueue; the task
// and its enqueue options are otherwise unchanged.
func TestPropagatingEnqueuerInjectsTrace(t *testing.T) {
	inner := &capturingEnqueuer{}
	enq := task.PropagatingEnqueuer(inner, ctxPropagator)
	tk, err := task.NewJSON(welcomeDef, map[string]string{"user": "u-1"}, task.WithID("welcome:u-1"), task.WithHeader("tenant", "t-1"))
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.WithValue(context.Background(), traceKey{}, "trace-1")
	if err := enq.Enqueue(ctx, tk, task.WithMaxRetry(3)); err != nil {
		t.Fatal(err)
	}
	got := inner.got[0]
	if got.Headers()["traceparent"] != "trace-1" || got.Headers()["tenant"] != "t-1" {
		t.Fatalf("headers = %v, want traceparent=trace-1 and tenant=t-1", got.Headers())
	}
	if got.ID() != tk.ID() || got.Kind() != tk.Kind() || got.Queue() != tk.Queue() ||
		got.PayloadCodec() != tk.PayloadCodec() || string(got.Payload()) != string(tk.Payload()) {
		t.Fatalf("task changed: got %+v, want %+v", got, tk)
	}
	if len(inner.opts[0]) != 1 {
		t.Fatalf("enqueue options = %d, want 1", len(inner.opts[0]))
	}
}

func TestPropagatingEnqueuerKeepsExplicitHeaders(t *testing.T) {
	inner := &capturingEnqueuer{}
	enq := task.PropagatingEnqueuer(inner, ctxPropagator)
	tk, err := task.NewJSON(welcomeDef, map[string]string{}, task.WithHeader("traceparent", "explicit"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), traceKey{}, "trace-1")
	if err := enq.Enqueue(ctx, tk); err != nil {
		t.Fatal(err)
	}
	if got := inner.got[0].Headers()["traceparent"]; got != "explicit" {
		t.Fatalf("traceparent = %q, want explicit", got)
	}
}

func TestPropagatingEnqueuerWithoutPropagatorIsPassThrough(t *testing.T) {
	inner := &capturingEnqueuer{}
	if enq := task.PropagatingEnqueuer(inner, nil); enq != task.Enqueuer(inner) {
		t.Fatalf("PropagatingEnqueuer(inner, nil) = %v, want inner", enq)
	}
	if enq := task.PropagatingEnqueuer(nil, ctxPropagator); enq != nil {
		t.Fatalf("PropagatingEnqueuer(nil, prop) = %v, want nil", enq)
	}
}
