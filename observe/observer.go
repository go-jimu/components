package observe

import (
	"context"
	"strconv"
	"time"
)

// Operation describes a single component operation being observed. Kind,
// Handler, Queue, and Scope take few distinct values, so metrics may label
// by them; Key, ID, and Attempt identify one piece of work and belong on
// spans and logs only. See "Observation".
type Operation struct {
	Component string
	Action    string
	Role      Role
	Kind      string
	Key       string
	ID        string
	Handler   string
	Queue     string
	Scope     string
	Attempt   int
}

// Values of Operation.Component for go-jimu components. See "Observation".
const (
	ComponentEventInmem   = "event.inmem"
	ComponentEventOutbox  = "event.outbox"
	ComponentMessage      = "message"
	ComponentMessageInbox = "message.inbox"
	ComponentTask         = "task"
	ComponentIdempotency  = "idempotency"
)

// Values of Operation.Action for go-jimu components. See "Observation".
const (
	ActionDispatch = "dispatch"
	ActionHandle   = "handle"
	ActionAdvance  = "advance"
	ActionComplete = "complete"
	ActionRetry    = "retry"
	ActionFail     = "fail"
	ActionRelease  = "release"
	ActionExecute  = "execute"
)

// Role places an Operation on an asynchronous boundary, which a tracing
// backend maps to its span kind. The component sets it, since the same Action
// crosses a process boundary in one component and not in another. See
// "Observation".
type Role uint8

const (
	// RoleInternal is in-process work, the zero value.
	RoleInternal Role = iota
	// RoleProducer hands work to a queue or broker that another process, or
	// a later run of this one, consumes.
	RoleProducer
	// RoleConsumer handles work taken from a queue or broker, continuing the
	// trace its producer propagated.
	RoleConsumer
)

// String returns "internal", "producer", or "consumer".
func (r Role) String() string {
	switch r {
	case RoleInternal:
		return "internal"
	case RoleProducer:
		return "producer"
	case RoleConsumer:
		return "consumer"
	default:
		return "Role(" + strconv.Itoa(int(r)) + ")"
	}
}

// Outcome classifies the result of an Operation.
type Outcome string

const (
	// OutcomeSuccess reports that the operation completed successfully.
	OutcomeSuccess Outcome = "success"
	// OutcomeRetried reports a failure the component knows will be retried.
	// See "Observation".
	OutcomeRetried Outcome = "retried"
	// OutcomePermanent reports a permanent failure that will not be retried.
	OutcomePermanent Outcome = "permanent"
	// OutcomeDropped reports work discarded, rejected, or interrupted.
	OutcomeDropped Outcome = "dropped"
	// OutcomeDuplicate reports work deduplicated by inbox or idempotency.
	OutcomeDuplicate Outcome = "duplicate"
	// OutcomeConflict reports a concurrency or fingerprint conflict.
	OutcomeConflict Outcome = "conflict"
	// OutcomePanic reports a recovered panic in the observed operation.
	OutcomePanic Outcome = "panic"
	// OutcomeLeaseLost reports a lost distributed lease.
	OutcomeLeaseLost Outcome = "lease_lost"
	// OutcomeError reports any other failure, including one the component
	// cannot tell will be retried. See "Observation".
	OutcomeError Outcome = "error"
)

// Result summarizes the outcome of a finished Operation.
type Result struct {
	Outcome  Outcome
	Err      error
	Duration time.Duration
	Final    bool
}

// Observer is notified around component operations. Start may derive a child
// ctx, such as one carrying a new span, and returns a callback the caller
// invokes once when the operation ends. Implementations are safe for
// concurrent use. See "Observation".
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
