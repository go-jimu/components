package message

import (
	"context"

	"github.com/go-jimu/components/observe"
)

// PropagatingPublisher returns a Publisher that injects propagator's metadata
// from the Publish ctx into each message's headers before handing it to pub,
// so runtime composition wires trace propagation once instead of every publish
// site passing WithTrace. A header the message already carries wins over an
// injected one. With a nil or no-op propagator it returns pub unchanged.
func PropagatingPublisher(pub Publisher, propagator observe.Propagator) Publisher {
	if propagator == nil || propagator == observe.NopPropagator() {
		return pub
	}
	return propagatingPublisher{next: pub, propagator: propagator}
}

type propagatingPublisher struct {
	next       Publisher
	propagator observe.Propagator
}

func (p propagatingPublisher) Publish(ctx context.Context, msg Message) error {
	if ctx == nil {
		ctx = context.Background()
	}
	carrier := observe.Carrier{}
	observe.Inject(ctx, p.propagator, carrier)
	missing := false
	for k := range carrier {
		if _, ok := msg.headers[k]; !ok {
			missing = true
			break
		}
	}
	if !missing {
		return p.next.Publish(ctx, msg)
	}
	headers := make(map[string]string, len(carrier)+len(msg.headers))
	for k, v := range carrier {
		headers[k] = v
	}
	for k, v := range msg.headers {
		headers[k] = v
	}
	msg.headers = headers
	return p.next.Publish(ctx, msg)
}
