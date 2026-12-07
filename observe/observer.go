package observe

import (
	"context"
	"time"
)

// Operation describes a single component operation being observed. See
// "Observation".
type Operation struct {
	Component string
	Action    string
	Kind      string
	Key       string
	ID        string
	Handler   string
	Queue     string
	Scope     string
	Attempt   int
}

// Outcome classifies the result of an Operation.
type Outcome string

const (
	// OutcomeSuccess reports that the operation completed successfully.
	OutcomeSuccess Outcome = "success"
	// OutcomeRetried reports a failure the component knows will be retried:
	// only components that own or see the retry schedule report it.
	OutcomeRetried Outcome = "retried"
	// OutcomePermanent reports a permanent failure that will not be retried.
	OutcomePermanent Outcome = "permanent"
	// OutcomeDropped reports work discarded, rejected, or interrupted.
	OutcomeDropped Outcome = "dropped"
	// OutcomeDuplicate reports work deduplicated by inbox or idempotency.
	OutcomeDuplicate Outcome = "duplicate"
	// OutcomeConflict reports a concurrency or fingerprint conflict.
	OutcomeConflict Outcome = "conflict"
	// OutcomePanic reports a recovered handler panic.
	OutcomePanic Outcome = "panic"
	// OutcomeLeaseLost reports a lost distributed lease.
	OutcomeLeaseLost Outcome = "lease_lost"
	// OutcomeError reports any other failure, including one the component
	// cannot tell will be retried, such as a message.Observing failure the
	// broker may redeliver.
	OutcomeError Outcome = "error"
)

// Result summarizes the outcome of a finished Operation.
type Result struct {
	Outcome  Outcome
	Err      error
	Duration time.Duration
	Final    bool
}

// Observer receives lifecycle hooks around component operations so callers can
// bridge to OpenTelemetry Tracing, Metrics, or alerting backends without
// coupling components to any telemetry SDK.
//
// Start may derive a child ctx (such as one carrying a new span) and returns a
// callback that the caller invokes once when the operation ends.
// Implementations must be safe for concurrent use. See "Observation".
type Observer interface {
	Start(ctx context.Context, op Operation) (context.Context, func(Result))
}

// ObserverFunc adapts a function into an Observer.
type ObserverFunc func(ctx context.Context, op Operation) (context.Context, func(Result))

// Start calls f when non-nil, falling back to a no-op callback if f or its
// returned callback is nil.
func (f ObserverFunc) Start(ctx context.Context, op Operation) (context.Context, func(Result)) {
	if f == nil {
		return ctx, nopEnd
	}
	derived, end := f(ctx, op)
	if derived == nil {
		derived = ctx
	}
	if end == nil {
		end = nopEnd
	}
	return derived, end
}

func nopEnd(Result) {}

type nopObserver struct{}

func (nopObserver) Start(ctx context.Context, _ Operation) (context.Context, func(Result)) {
	return ctx, nopEnd
}

var defaultNopObserver Observer = nopObserver{}

// Start invokes observer.Start safely: a nil observer defaults to NopObserver,
// a nil ctx becomes context.Background(), and a nil returned ctx or end
// callback falls back cleanly so callers never panic.
func Start(ctx context.Context, observer Observer, op Operation) (context.Context, func(Result)) {
	if ctx == nil {
		ctx = context.Background()
	}
	if observer == nil || observer == defaultNopObserver {
		return ctx, nopEnd
	}
	derived, end := observer.Start(ctx, op)
	if derived == nil {
		derived = ctx
	}
	if end == nil {
		end = nopEnd
	}
	return derived, end
}

// NopObserver returns an Observer that performs no work.
func NopObserver() Observer {
	return defaultNopObserver
}

type multiObserver []Observer

// MultiObserver composes observers so Start runs in declaration order (threading ctx
// forward) and the returned end callbacks run in reverse order (LIFO). Nil and
// no-op observers are skipped.
func MultiObserver(observers ...Observer) Observer {
	active := make([]Observer, 0, len(observers))
	for _, obs := range observers {
		if obs == nil || obs == defaultNopObserver {
			continue
		}
		active = append(active, obs)
	}
	switch len(active) {
	case 0:
		return defaultNopObserver
	case 1:
		return active[0]
	default:
		return multiObserver(active)
	}
}

func (m multiObserver) Start(ctx context.Context, op Operation) (context.Context, func(Result)) {
	ends := make([]func(Result), len(m))
	for i, obs := range m {
		derived, end := obs.Start(ctx, op)
		if derived != nil {
			ctx = derived
		}
		ends[i] = end
	}
	return ctx, func(res Result) {
		for i := len(ends) - 1; i >= 0; i-- {
			if ends[i] != nil {
				ends[i](res)
			}
		}
	}
}
