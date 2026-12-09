package inmem

import (
	"context"
	"log/slog"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/observe"
)

// Option configures a Dispatcher; pass options to New.
type Option func(*Dispatcher)

// WithLogger sets the logger for dispatcher lifecycle and runtime diagnostics.
// The default is slog.Default(); a nil logger keeps the default.
func WithLogger(logger *slog.Logger) Option {
	return func(d *Dispatcher) {
		if logger != nil {
			d.logger = logger
		}
	}
}

// WithPropagator sets the cross-boundary context propagator used to capture
// metadata on Dispatch and restore it onto each event handler's ctx.
func WithPropagator(propagator observe.Propagator) Option {
	return func(d *Dispatcher) {
		if propagator != nil {
			d.propagator = propagator
		}
	}
}

// WithObserver sets the semantic observer notified for dispatch rejections and
// event handler executions.
func WithObserver(observer observe.Observer) Option {
	return func(d *Dispatcher) {
		if observer != nil {
			d.observer = observer
		}
	}
}

// WithHandlerTimeout bounds each Handle call: its context is canceled after
// timeout. The default, 0, sets no timeout; a negative timeout is ignored.
func WithHandlerTimeout(timeout time.Duration) Option {
	return func(d *Dispatcher) {
		if timeout >= 0 {
			d.handlerTimeout = timeout
		}
	}
}

// WithContextFactory sets a function that derives the context of each Handle
// call. fn receives the dispatcher-owned event handler context and the event;
// copy caller values from SourceContext(ctx).
func WithContextFactory(fn func(context.Context, event.Event) context.Context) Option {
	return func(d *Dispatcher) {
		d.contextFactory = fn
	}
}

// WithUnhandledEventHandler sets a hook for accepted events whose Kind has no
// subscribed event handler. Without it, such events are logged as warnings.
func WithUnhandledEventHandler(fn func(UnhandledContext)) Option {
	return func(d *Dispatcher) {
		d.unhandledEventHandler = fn
	}
}

// WithPanicHandler sets a hook for recovered event handler panics.
func WithPanicHandler(fn func(PanicContext)) Option {
	return func(d *Dispatcher) {
		d.panicHandler = fn
	}
}

// WithShutdownInterruptedHandler sets a hook that Shutdown calls when its ctx
// ends before every accepted event was handled. See "Shutdown".
func WithShutdownInterruptedHandler(fn func(ShutdownInterruptedContext)) Option {
	return func(d *Dispatcher) {
		d.shutdownInterruptedHandler = fn
	}
}

// WithWorkers sets how many events the dispatcher may handle concurrently, 5
// by default; a value below 1 keeps the default. See "Ordering" and
// "Capacity".
func WithWorkers(n int) Option {
	return func(d *Dispatcher) {
		if n > 0 {
			d.workers = n
		}
	}
}

// WithKeyFunc sets the ordering key of events that do not implement
// event.Keyed. Keyed takes precedence over fn.
func WithKeyFunc(fn func(event.Event) string) Option {
	return func(d *Dispatcher) {
		d.keyFunc = fn
	}
}

// WithBufferSize sets how many events the queue holds before DispatchAll
// waits. The default is 1024; a size below 1 keeps the default.
func WithBufferSize(size int) Option {
	return func(d *Dispatcher) {
		if size > 0 {
			d.bufferSize = size
		}
	}
}

// WithAdmissionTimeout sets how long DispatchAll waits for queue space before
// rejecting events with ErrAdmissionTimeout. The default is 5s.
func WithAdmissionTimeout(timeout time.Duration) Option {
	return func(d *Dispatcher) {
		if timeout > 0 {
			d.admissionTimeout = timeout
		}
	}
}
