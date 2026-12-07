package observe_test

import (
	"context"
	"fmt"

	"github.com/go-jimu/components/observe"
)

type traceIDKey struct{}

func ExamplePropagatorFunc() {
	prop := observe.PropagatorFunc{
		InjectFunc: func(ctx context.Context, c observe.Carrier) {
			if id, ok := ctx.Value(traceIDKey{}).(string); ok {
				c.Set("traceparent", id)
			}
		},
		ExtractFunc: func(ctx context.Context, c observe.Carrier) context.Context {
			if id := c.Get("traceparent"); id != "" {
				return context.WithValue(ctx, traceIDKey{}, id)
			}
			return ctx
		},
	}

	carrier := observe.Carrier{}
	prop.Inject(context.WithValue(context.Background(), traceIDKey{}, "00-trace-1"), carrier)
	restored := prop.Extract(context.Background(), carrier)
	fmt.Println(restored.Value(traceIDKey{}))

	// Output:
	// 00-trace-1
}

func ExampleObserverFunc() {
	obs := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(res observe.Result) {
			fmt.Println(op.Component, op.Action, res.Outcome)
		}
	})

	_, end := obs.Start(context.Background(), observe.Operation{
		Component: "message",
		Action:    "handle",
	})
	end(observe.Result{Outcome: observe.OutcomeSuccess})

	// Output:
	// message handle success
}
