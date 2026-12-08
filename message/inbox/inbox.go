package inbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/go-jimu/components/lifecycle"
	"github.com/go-jimu/components/logging"
	"github.com/go-jimu/components/message"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/transaction"
)

const (
	defaultRetention     = 7 * 24 * time.Hour
	defaultPurgeInterval = time.Hour
)

var (
	// ErrDuplicate reports that (consumer, messageID) has already been
	// processed.
	ErrDuplicate = errors.New("inbox: message already processed")
	// ErrEmptyConsumer reports that consumer name is empty.
	ErrEmptyConsumer = errors.New("inbox: consumer name is empty")
	// ErrEmptyMessageID reports that message ID is empty.
	ErrEmptyMessageID = errors.New("inbox: message id is empty")
	// ErrNilStore reports that New received a nil Store.
	ErrNilStore = errors.New("inbox: store is nil")
	// ErrNilTransactor reports that New received a nil
	// transaction.Transactor.
	ErrNilTransactor = errors.New("inbox: transactor is nil")
	// ErrNilFunc reports that Within or JoinTx received a nil callback.
	ErrNilFunc = errors.New("inbox: handler function is nil")
)

// Store persists processed (consumer, messageID) deduplication records in the
// database managed by transaction.Manager. See "Writing a store".
type Store interface {
	// Record atomically inserts (consumer, messageID) inside the active
	// transaction on ctx. It returns ErrDuplicate if already present — leaving
	// the transaction active and committable — transaction.ErrNoTransaction
	// outside a transaction, or transaction.ErrForeignTransaction in another
	// database's transaction.
	Record(ctx context.Context, consumer, messageID string, processedAt time.Time) error
	// Purge deletes records with processedAt < before and returns the count.
	Purge(ctx context.Context, before time.Time) (int64, error)
}

// Option configures New.
type Option func(*config)

type config struct {
	retention     time.Duration
	purgeInterval time.Duration
	logger        *slog.Logger
	observer      observe.Observer
	now           func() time.Time
}

func defaultConfig() config {
	return config{
		retention:     defaultRetention,
		purgeInterval: defaultPurgeInterval,
		logger:        slog.Default(),
		observer:      observe.NopObserver(),
		now:           time.Now,
	}
}

// WithRetention sets how long processed message keys are retained before Purge
// deletes them. Defaults to 7 days.
func WithRetention(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.retention = d
		}
	}
}

// WithPurgeInterval sets how often Run calls Store.Purge. Defaults to 1 hour.
func WithPurgeInterval(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.purgeInterval = d
		}
	}
}

// WithLogger sets the logger for background purge diagnostics. Defaults to
// slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(c *config) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// WithObserver sets the observe.Observer notified for inbox deduplication
// outcomes.
func WithObserver(observer observe.Observer) Option {
	return func(c *config) {
		if observer != nil {
			c.observer = observer
		}
	}
}

// WithClock overrides the clock used for processed timestamps and purge
// cutoffs, primarily for deterministic unit tests.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// Inbox coordinates transactional message deduplication and periodic retention
// cleanup. It implements lifecycle.Runner for its background purge loop. See
// "Usage" and "Retention".
type Inbox struct {
	store Store
	tx    transaction.Transactor
	cfg   config
	gate  lifecycle.Gate
}

var _ lifecycle.Runner = (*Inbox)(nil)

// New returns an Inbox backed by store and tx, the Transactor of the database
// store keeps its records in. It returns ErrNilStore or ErrNilTransactor.
func New(store Store, tx transaction.Transactor, opts ...Option) (*Inbox, error) {
	if store == nil {
		return nil, ErrNilStore
	}
	if tx == nil {
		return nil, ErrNilTransactor
	}
	cfg := defaultConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &Inbox{
		store: store,
		tx:    tx,
		cfg:   cfg,
	}, nil
}

// Within runs fn inside one local transaction alongside Store.Record(consumer,
// messageID) and reports whether the message was a duplicate. When it was
// already processed, Within returns (true, nil) without calling fn. When fn
// returns an error, the transaction rolls back both business writes and the
// inbox record.
func (i *Inbox) Within(ctx context.Context, consumer, messageID string, fn func(context.Context) error) (duplicate bool, err error) {
	if err := validateArgs(consumer, messageID, fn); err != nil {
		return false, err
	}
	startedAt := time.Now()
	obsCtx, end := i.observe(ctx, consumer, messageID)
	panicked := true
	defer func() {
		if panicked {
			end(observe.Result{Outcome: observe.OutcomePanic, Final: true, Duration: time.Since(startedAt)})
			return
		}
		end(buildResult(err, duplicate, time.Since(startedAt)))
	}()
	err = i.tx.Within(obsCtx, func(txCtx context.Context) error {
		dup, recErr := i.record(txCtx, consumer, messageID)
		if recErr != nil || dup {
			duplicate = dup
			return recErr
		}
		return fn(txCtx)
	})
	panicked = false
	return duplicate, err
}

// JoinTx records (consumer, messageID) and runs fn inside the transaction ctx
// already carries, and reports whether the message was a duplicate. When it
// was already processed, JoinTx returns (true, nil) without calling fn,
// leaving the caller's transaction active and committable; the caller skips
// its own writes that belong to processing the message. See "Usage".
func (i *Inbox) JoinTx(ctx context.Context, consumer, messageID string, fn func(context.Context) error) (duplicate bool, err error) {
	if err := validateArgs(consumer, messageID, fn); err != nil {
		return false, err
	}
	startedAt := time.Now()
	obsCtx, end := i.observe(ctx, consumer, messageID)
	panicked := true
	defer func() {
		if panicked {
			end(observe.Result{Outcome: observe.OutcomePanic, Final: true, Duration: time.Since(startedAt)})
			return
		}
		end(buildResult(err, duplicate, time.Since(startedAt)))
	}()
	duplicate, err = i.record(obsCtx, consumer, messageID)
	if err != nil || duplicate {
		panicked = false
		return duplicate, err
	}
	err = fn(obsCtx)
	panicked = false
	return false, err
}

func (i *Inbox) observe(ctx context.Context, consumer, messageID string) (context.Context, func(observe.Result)) {
	return observe.Start(ctx, i.cfg.observer, observe.Operation{
		Component: observe.ComponentMessageInbox,
		Action:    observe.ActionHandle,
		Handler:   consumer,
		ID:        messageID,
	})
}

// record stores (consumer, messageID), reporting a duplicate as true.
func (i *Inbox) record(ctx context.Context, consumer, messageID string) (bool, error) {
	err := i.store.Record(ctx, consumer, messageID, i.cfg.now())
	if errors.Is(err, ErrDuplicate) {
		return true, nil
	}
	return false, err
}

// Middleware wraps a message.HandleFunc so every delivered message runs inside
// Inbox.Within(ctx, consumer, msg.ID(), ...). A message without an ID, or an
// empty consumer, cannot be deduplicated: the middleware fails it with an
// error matching message.ErrPermanent and ErrEmptyMessageID or
// ErrEmptyConsumer. See "Middleware".
func (i *Inbox) Middleware(consumer string) message.Middleware {
	return func(next message.HandleFunc) message.HandleFunc {
		return func(ctx context.Context, msg message.Message) error {
			if next == nil {
				return message.ErrNilHandler
			}
			if err := validateKey(consumer, msg.ID()); err != nil {
				return fmt.Errorf("%w: %w", message.ErrPermanent, err)
			}
			_, err := i.Within(ctx, consumer, msg.ID(), func(txCtx context.Context) error {
				return next(txCtx, msg)
			})
			return err
		}
	}
}

// Run periodically purges inbox records older than WithRetention, each run
// bounded by WithPurgeInterval, until Shutdown or the end of ctx drains it.
// See "Retention".
func (i *Inbox) Run(ctx context.Context) error {
	stopCtx, workCtx, done, err := i.gate.Begin(ctx)
	if err != nil {
		if errors.Is(err, lifecycle.ErrStopped) {
			return nil
		}
		return err
	}
	defer done()

	ticker := time.NewTicker(i.cfg.purgeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCtx.Done():
			return nil
		case <-ticker.C:
			i.purge(workCtx)
		}
	}
}

// Shutdown stops the background purge loop gracefully.
func (i *Inbox) Shutdown(ctx context.Context) error {
	return i.gate.Shutdown(ctx)
}

// purge deletes expired records; one run is bounded by WithPurgeInterval, so
// a hung store cannot hold up the drain.
func (i *Inbox) purge(workCtx context.Context) {
	ctx, cancel := context.WithTimeout(workCtx, i.cfg.purgeInterval)
	defer cancel()
	cutoff := i.cfg.now().Add(-i.cfg.retention)
	// A purge canceled by Shutdown is not a failure; one that timed out is.
	if _, err := i.store.Purge(ctx, cutoff); err != nil && workCtx.Err() == nil {
		i.cfg.logger.LogAttrs(workCtx, slog.LevelError, "inbox purge failed", logging.Error(err))
	}
}

func validateArgs(consumer, messageID string, fn func(context.Context) error) error {
	if err := validateKey(consumer, messageID); err != nil {
		return err
	}
	if fn == nil {
		return ErrNilFunc
	}
	return nil
}

func validateKey(consumer, messageID string) error {
	if consumer == "" {
		return ErrEmptyConsumer
	}
	if messageID == "" {
		return ErrEmptyMessageID
	}
	return nil
}

func buildResult(err error, duplicate bool, d time.Duration) observe.Result {
	switch {
	case duplicate && err == nil:
		return observe.Result{Outcome: observe.OutcomeDuplicate, Duration: d}
	case err == nil:
		return observe.Result{Outcome: observe.OutcomeSuccess, Duration: d}
	case errors.Is(err, message.ErrPermanent):
		return observe.Result{Outcome: observe.OutcomePermanent, Err: err, Duration: d, Final: true}
	case errors.Is(err, transaction.ErrConflict):
		return observe.Result{Outcome: observe.OutcomeConflict, Err: err, Duration: d}
	default:
		return observe.Result{Outcome: observe.OutcomeError, Err: err, Duration: d}
	}
}
