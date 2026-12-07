package task

import (
	"context"

	"github.com/go-jimu/components/observe"
)

// PropagatingEnqueuer returns an Enqueuer that injects propagator's metadata
// from the Enqueue ctx into each task's headers before handing it to enq, so
// runtime composition wires trace propagation once instead of every enqueue
// site passing WithTrace. A header the task already carries wins over an
// injected one. With a nil or no-op propagator it returns enq unchanged.
func PropagatingEnqueuer(enq Enqueuer, propagator observe.Propagator) Enqueuer {
	if propagator == nil || propagator == observe.NopPropagator() {
		return enq
	}
	return propagatingEnqueuer{next: enq, propagator: propagator}
}

type propagatingEnqueuer struct {
	next       Enqueuer
	propagator observe.Propagator
}

func (e propagatingEnqueuer) Enqueue(ctx context.Context, t Task, opts ...EnqueueOption) error {
	if ctx == nil {
		ctx = context.Background()
	}
	carrier := observe.Carrier{}
	observe.Inject(ctx, e.propagator, carrier)
	headers := t.Headers()
	missing := false
	for k := range carrier {
		if _, ok := headers[k]; !ok {
			missing = true
			break
		}
	}
	if !missing {
		return e.next.Enqueue(ctx, t, opts...)
	}
	merged := make(map[string]string, len(carrier)+len(headers))
	for k, v := range carrier {
		merged[k] = v
	}
	for k, v := range headers {
		merged[k] = v
	}
	t.headers = merged
	return e.next.Enqueue(ctx, t, opts...)
}
