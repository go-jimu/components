package outbox

import (
	"log/slog"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/retry"
)

// Option configures New.
type Option func(*config)

type config struct {
	logger       *slog.Logger
	owner        string
	lease        time.Duration
	pollInterval time.Duration
	batchSize    int
	workers      int
	backoff      retry.Backoff
	retention    time.Duration
	bestEffort   event.Dispatcher
	propagator   observe.Propagator
	observer     observe.Observer
}

func defaultConfig() config {
	return config{
		logger:       slog.Default(),
		lease:        time.Minute,
		pollInterval: 5 * time.Second,
		batchSize:    32,
		workers:      4,
		backoff: retry.Exponential(retry.ExponentialConfig{
			Min:    time.Second,
			Max:    5 * time.Minute,
			Jitter: retry.JitterFull,
		}),
		retention:  7 * 24 * time.Hour,
		propagator: observe.NopPropagator(),
		observer:   observe.NopObserver(),
	}
}

// WithLogger sets the logger for relay failures. It defaults to
// slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(c *config) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// WithOwner sets the name this Outbox takes leases under, a random name by
// default. Set a unique instance name, such as the pod name, to tell which
// instance holds a record. See "Leases".
func WithOwner(owner string) Option {
	return func(c *config) {
		if owner != "" {
			c.owner = owner
		}
	}
}

// WithLease sets how long a lease lasts, 1 minute by default; see "Leases"
// for sizing it.
func WithLease(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.lease = d
		}
	}
}

// WithPollInterval sets how often the Relay claims due records, 5 seconds by
// default. See "Relay".
func WithPollInterval(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.pollInterval = d
		}
	}
}

// WithBatchSize sets how many records one claim takes, 32 by default.
func WithBatchSize(n int) Option {
	return func(c *config) {
		if n > 0 {
			c.batchSize = n
		}
	}
}

// WithWorkers sets how many records the Relay runs at once, 4 by default.
func WithWorkers(n int) Option {
	return func(c *config) {
		if n > 0 {
			c.workers = n
		}
	}
}

// WithBackoff sets the retry.Backoff strategy used to schedule failed record
// retries. Defaults to exponential backoff from 1s to 5m with full jitter. See
// "Failures".
func WithBackoff(b retry.Backoff) Option {
	return func(c *config) {
		if b != nil {
			c.backoff = b
		}
	}
}

// WithRetention sets how long done records are kept before the Relay purges
// them, 7 days by default.
func WithRetention(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.retention = d
		}
	}
}

// WithBestEffort sets the dispatcher of best-effort event handlers, such as
// an event/inmem.Dispatcher. See "Must-run event handlers".
func WithBestEffort(dispatcher event.Dispatcher) Option {
	return func(c *config) {
		c.bestEffort = dispatcher
	}
}

// WithPropagator sets the observe.Propagator used to capture trace context
// during dispatch and restore it onto each must-run event handler's ctx in
// the Relay. See "Context".
func WithPropagator(propagator observe.Propagator) Option {
	return func(c *config) {
		if propagator != nil {
			c.propagator = propagator
		}
	}
}

// WithObserver sets the observe.Observer notified for Relay event executions.
func WithObserver(observer observe.Observer) Option {
	return func(c *config) {
		if observer != nil {
			c.observer = observer
		}
	}
}
