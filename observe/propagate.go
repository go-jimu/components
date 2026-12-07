package observe

import (
	"context"
	"maps"
)

// Carrier carries cross-boundary propagation metadata such as W3C traceparent
// and tracestate. Its Get, Set, and Keys methods match OpenTelemetry's
// TextMapCarrier structurally without importing any telemetry SDK. See
// "Propagation".
type Carrier map[string]string

// Get returns the value associated with key, or "" if absent.
func (c Carrier) Get(key string) string {
	return c[key]
}

// Set stores value under key.
func (c Carrier) Set(key, value string) {
	c[key] = value
}

// Keys lists all keys currently present in the carrier.
func (c Carrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	return keys
}

// Clone returns a shallow copy of c, or nil when c is empty.
func (c Carrier) Clone() Carrier {
	if len(c) == 0 {
		return nil
	}
	return maps.Clone(c)
}

// Propagator injects context metadata into a Carrier when leaving a process or
// async boundary and extracts it onto a context when resuming work.
// Implementations must be safe for concurrent use. See "Propagation".
type Propagator interface {
	Inject(ctx context.Context, carrier Carrier)
	Extract(ctx context.Context, carrier Carrier) context.Context
}

// NewPropagator returns a Propagator that calls inject and extract. Either may
// be nil: Inject then does nothing, and Extract returns ctx unchanged. Inject
// skips a nil carrier, and Extract an empty one, and Extract returns ctx when
// extract returns nil.
func NewPropagator(
	inject func(ctx context.Context, carrier Carrier),
	extract func(ctx context.Context, carrier Carrier) context.Context,
) Propagator {
	return funcPropagator{inject: inject, extract: extract}
}

type funcPropagator struct {
	inject  func(ctx context.Context, carrier Carrier)
	extract func(ctx context.Context, carrier Carrier) context.Context
}

func (f funcPropagator) Inject(ctx context.Context, carrier Carrier) {
	if f.inject != nil && carrier != nil {
		f.inject(ctx, carrier)
	}
}

func (f funcPropagator) Extract(ctx context.Context, carrier Carrier) context.Context {
	if f.extract == nil || len(carrier) == 0 {
		return ctx
	}
	if derived := f.extract(ctx, carrier); derived != nil {
		return derived
	}
	return ctx
}

type nopPropagator struct{}

func (nopPropagator) Inject(context.Context, Carrier)                        {}
func (nopPropagator) Extract(ctx context.Context, _ Carrier) context.Context { return ctx }

var defaultNopPropagator Propagator = nopPropagator{}

// Inject injects metadata from ctx into carrier using propagator, ignoring a
// nil propagator, ctx, or carrier.
func Inject(ctx context.Context, propagator Propagator, carrier Carrier) {
	if propagator == nil || propagator == defaultNopPropagator || ctx == nil || carrier == nil {
		return
	}
	propagator.Inject(ctx, carrier)
}

// Extract extracts metadata from carrier onto ctx using propagator. It returns
// ctx unchanged when propagator is nil, carrier is empty, or Extract returns
// nil.
func Extract(ctx context.Context, propagator Propagator, carrier Carrier) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if propagator == nil || propagator == defaultNopPropagator || len(carrier) == 0 {
		return ctx
	}
	if derived := propagator.Extract(ctx, carrier); derived != nil {
		return derived
	}
	return ctx
}

// NopPropagator returns a Propagator that performs no injection or extraction.
func NopPropagator() Propagator {
	return defaultNopPropagator
}

type multiPropagator []Propagator

// MultiPropagator composes propagators in order. Nil and no-op propagators are
// skipped.
func MultiPropagator(propagators ...Propagator) Propagator {
	active := make([]Propagator, 0, len(propagators))
	for _, p := range propagators {
		if p == nil || p == defaultNopPropagator {
			continue
		}
		active = append(active, p)
	}
	switch len(active) {
	case 0:
		return defaultNopPropagator
	case 1:
		return active[0]
	default:
		return multiPropagator(active)
	}
}

func (m multiPropagator) Inject(ctx context.Context, carrier Carrier) {
	if carrier == nil {
		return
	}
	for _, p := range m {
		p.Inject(ctx, carrier)
	}
}

func (m multiPropagator) Extract(ctx context.Context, carrier Carrier) context.Context {
	if len(carrier) == 0 {
		return ctx
	}
	for _, p := range m {
		if derived := p.Extract(ctx, carrier); derived != nil {
			ctx = derived
		}
	}
	return ctx
}
