package idempotency

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/go-jimu/components/lifecycle"
	"github.com/go-jimu/components/logging"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/transaction"
)

const (
	defaultLease         = 30 * time.Second
	defaultTTL           = 24 * time.Hour
	defaultPurgeInterval = time.Hour
	storeTimeout         = 10 * time.Second
)

// Status is the persisted lifecycle state of an idempotency record.
type Status uint8

const (
	// StatusInProgress indicates an execution currently holds a lease.
	StatusInProgress Status = 1
	// StatusCompleted indicates the execution succeeded and Response is final.
	StatusCompleted Status = 2
)

// String returns a human-readable status name.
func (s Status) String() string {
	switch s {
	case StatusInProgress:
		return "in_progress"
	case StatusCompleted:
		return "completed"
	default:
		return "unknown"
	}
}

var (
	// ErrEmptyScope reports that scope is empty.
	ErrEmptyScope = errors.New("idempotency: scope is empty")
	// ErrEmptyKey reports that key is empty.
	ErrEmptyKey = errors.New("idempotency: key is empty")
	// ErrInProgress reports that another execution holds an active lease for
	// the same (scope, key).
	ErrInProgress = errors.New("idempotency: request is already in progress")
	// ErrFingerprintMismatch reports that (scope, key) was reused with a
	// different request fingerprint.
	ErrFingerprintMismatch = errors.New("idempotency: key reused with different request fingerprint")
	// ErrLeaseLost reports that Complete or Release was rejected because the
	// record was already completed, released, or reclaimed by another owner.
	ErrLeaseLost = errors.New("idempotency: lease lost")
	// ErrNilStore reports that New received a nil Store.
	ErrNilStore = errors.New("idempotency: store is nil")
	// ErrNilGuard reports that Do or DoWithin received a nil Guard.
	ErrNilGuard = errors.New("idempotency: guard is nil")
	// ErrNilTransactor reports that ExecuteWithin or DoWithin received a nil
	// transaction.Transactor.
	ErrNilTransactor = errors.New("idempotency: transactor is nil")
	// ErrNilFunc reports that Execute, ExecuteWithin, Do, or DoWithin received
	// a nil function.
	ErrNilFunc = errors.New("idempotency: function is nil")
	// ErrInvalidOutcome reports that Store.Acquire returned an unknown
	// AcquireOutcome value.
	ErrInvalidOutcome = errors.New("idempotency: store returned invalid acquire outcome")
)

// Record holds the persisted state of one (Scope, Key) idempotency entry.
type Record struct {
	Scope       string
	Key         string
	Fingerprint string
	Status      Status
	Response    []byte
	Owner       string
	Attempt     int
	LeaseUntil  time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ExpiresAt   time.Time
}

// Lease fences Complete and Release calls to the exact Acquire attempt that
// owns the in-progress record.
type Lease struct {
	Scope   string
	Key     string
	Owner   string
	Attempt int
}

// AcquireOutcome classifies the result of Store.Acquire.
type AcquireOutcome uint8

const (
	// AcquireNew indicates the caller acquired a fresh record or reclaimed an
	// expired lease and should run the operation.
	AcquireNew AcquireOutcome = 1
	// AcquireCompleted indicates the operation already completed and
	// AcquireResult.Record.Response should be replayed.
	AcquireCompleted AcquireOutcome = 2
	// AcquireInProgress indicates another active lease is currently running
	// the operation.
	AcquireInProgress AcquireOutcome = 3
)

// AcquireRequest carries the parameters for Store.Acquire.
type AcquireRequest struct {
	Scope       string
	Key         string
	Fingerprint string
	Owner       string
	Now         time.Time
	LeaseUntil  time.Time
	ExpiresAt   time.Time
}

// AcquireResult is returned by Store.Acquire.
type AcquireResult struct {
	Outcome AcquireOutcome
	Lease   Lease
	Record  Record
}

// Store persists idempotency records. See "Writing a store".
type Store interface {
	Acquire(ctx context.Context, req AcquireRequest) (AcquireResult, error)
	Complete(ctx context.Context, lease Lease, response []byte, expiresAt time.Time) error
	Release(ctx context.Context, lease Lease) error
	Purge(ctx context.Context, before time.Time) (int64, error)
}

// Option configures New.
type Option func(*config)

type config struct {
	owner         string
	lease         time.Duration
	ttl           time.Duration
	purgeInterval time.Duration
	logger        *slog.Logger
	observer      observe.Observer
	now           func() time.Time
}

func defaultConfig() config {
	return config{
		lease:         defaultLease,
		ttl:           defaultTTL,
		purgeInterval: defaultPurgeInterval,
		logger:        slog.Default(),
		observer:      observe.NopObserver(),
		now:           time.Now,
	}
}

// WithOwner sets the owner identity stamped on acquired leases (such as a pod
// name). Defaults to a random name.
func WithOwner(owner string) Option {
	return func(c *config) {
		if owner != "" {
			c.owner = owner
		}
	}
}

// WithLease sets how long an in-progress lease stays valid before another
// caller may reclaim it. Defaults to 30 seconds.
func WithLease(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.lease = d
		}
	}
}

// WithTTL sets how long completed (and abandoned) idempotency records are
// retained before expiring. Defaults to 24 hours.
func WithTTL(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.ttl = d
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

// WithLogger sets the logger for release/purge diagnostics. Defaults to
// slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(c *config) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// WithObserver sets the observe.Observer notified for idempotency executions.
func WithObserver(observer observe.Observer) Option {
	return func(c *config) {
		if observer != nil {
			c.observer = observer
		}
	}
}

// WithClock overrides the clock used for leases, TTLs, and purge cutoffs.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// Guard orchestrates the idempotency state machine and background purge loop.
// It implements lifecycle.Runner. See "Usage".
type Guard struct {
	store Store
	cfg   config
	gate  lifecycle.Gate
}

var _ lifecycle.Runner = (*Guard)(nil)

// New returns a Guard backed by store. It returns ErrNilStore when store is
// nil.
func New(store Store, opts ...Option) (*Guard, error) {
	if store == nil {
		return nil, ErrNilStore
	}
	cfg := defaultConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.owner == "" {
		cfg.owner = "idempotency-" + randomHex(4)
	}
	return &Guard{
		store: store,
		cfg:   cfg,
	}, nil
}

// Execute runs fn once under (scope, key, fingerprint) outside any local
// database transaction and persists the returned bytes as the replay snapshot.
// If fn panics, Execute records observe.OutcomePanic and keeps the in-progress
// lease held until it expires because an external side effect may already have
// occurred. See "Usage" and "State machine".
func (g *Guard) Execute(
	ctx context.Context,
	scope, key, fingerprint string,
	fn func(context.Context) ([]byte, error),
) (response []byte, replayed bool, err error) {
	if err := validateArgs(scope, key, fn); err != nil {
		return nil, false, err
	}
	startedAt := time.Now()
	obsCtx, end := observe.Start(ctx, g.cfg.observer, observe.Operation{
		Component: "idempotency",
		Action:    "execute",
		Scope:     scope,
		Key:       key,
	})
	var result observe.Result
	panicked := true
	defer func() {
		elapsed := time.Since(startedAt)
		if panicked {
			end(observe.Result{Outcome: observe.OutcomePanic, Final: true, Duration: elapsed})
			return
		}
		result.Duration = elapsed
		end(result)
	}()

	now := g.cfg.now()
	leaseUntil := now.Add(g.cfg.lease)
	acq, err := g.store.Acquire(obsCtx, AcquireRequest{
		Scope:       scope,
		Key:         key,
		Fingerprint: fingerprint,
		Owner:       g.cfg.owner,
		Now:         now,
		LeaseUntil:  leaseUntil,
		ExpiresAt:   g.acquireExpiresAt(now),
	})
	if err != nil {
		result = classifyErr(err)
		panicked = false
		return nil, false, err
	}
	switch acq.Outcome {
	case AcquireNew:
		// Acquired lease; run fn below.
	case AcquireCompleted:
		result = observe.Result{Outcome: observe.OutcomeDuplicate}
		panicked = false
		return append([]byte(nil), acq.Record.Response...), true, nil
	case AcquireInProgress:
		result = observe.Result{Outcome: observe.OutcomeConflict, Err: ErrInProgress}
		panicked = false
		return nil, false, ErrInProgress
	default:
		result = observe.Result{Outcome: observe.OutcomeError, Err: ErrInvalidOutcome}
		panicked = false
		return nil, false, ErrInvalidOutcome
	}

	workCtx, cancel := context.WithTimeout(obsCtx, g.cfg.lease)
	defer cancel()

	resp, fnErr := fn(workCtx)
	if fnErr != nil {
		if !errors.Is(fnErr, transaction.ErrOutcomeUnknown) {
			g.release(obsCtx, acq.Lease)
		}
		result = classifyErr(fnErr)
		panicked = false
		return nil, false, fnErr
	}

	completeCtx, completeCancel := context.WithTimeout(context.WithoutCancel(obsCtx), storeTimeout)
	defer completeCancel()
	if err := g.store.Complete(completeCtx, acq.Lease, resp, g.cfg.now().Add(g.cfg.ttl)); err != nil {
		result = classifyErr(err)
		panicked = false
		return nil, false, err
	}
	result = observe.Result{Outcome: observe.OutcomeSuccess}
	panicked = false
	return append([]byte(nil), resp...), false, nil
}

// ExecuteWithin runs fn inside tx.Within and commits Store.Complete in the SAME
// transaction, guaranteeing atomic recovery from transaction.ErrOutcomeUnknown.
// If fn panics before commit begins, tx.Within rolls back the transaction and
// ExecuteWithin releases the lease so the caller can retry immediately. See
// "Transactions and ErrOutcomeUnknown".
func (g *Guard) ExecuteWithin(
	ctx context.Context,
	tx transaction.Transactor,
	scope, key, fingerprint string,
	fn func(context.Context) ([]byte, error),
) (response []byte, replayed bool, err error) {
	if tx == nil {
		return nil, false, ErrNilTransactor
	}
	if err := validateArgs(scope, key, fn); err != nil {
		return nil, false, err
	}
	startedAt := time.Now()
	obsCtx, end := observe.Start(ctx, g.cfg.observer, observe.Operation{
		Component: "idempotency",
		Action:    "execute",
		Scope:     scope,
		Key:       key,
	})
	var (
		result     observe.Result
		acq        AcquireResult
		fnPanicked bool
	)
	panicked := true
	defer func() {
		elapsed := time.Since(startedAt)
		if panicked {
			if fnPanicked {
				// tx.Within guarantees rollback before re-panicking whenever fn
				// or Complete panics prior to Commit.
				g.release(obsCtx, acq.Lease)
			}
			end(observe.Result{Outcome: observe.OutcomePanic, Final: true, Duration: elapsed})
			return
		}
		result.Duration = elapsed
		end(result)
	}()

	now := g.cfg.now()
	leaseUntil := now.Add(g.cfg.lease)
	acq, err = g.store.Acquire(obsCtx, AcquireRequest{
		Scope:       scope,
		Key:         key,
		Fingerprint: fingerprint,
		Owner:       g.cfg.owner,
		Now:         now,
		LeaseUntil:  leaseUntil,
		ExpiresAt:   g.acquireExpiresAt(now),
	})
	if err != nil {
		result = classifyErr(err)
		panicked = false
		return nil, false, err
	}
	switch acq.Outcome {
	case AcquireNew:
		// Acquired lease; run tx.Within below.
	case AcquireCompleted:
		result = observe.Result{Outcome: observe.OutcomeDuplicate}
		panicked = false
		return append([]byte(nil), acq.Record.Response...), true, nil
	case AcquireInProgress:
		result = observe.Result{Outcome: observe.OutcomeConflict, Err: ErrInProgress}
		panicked = false
		return nil, false, ErrInProgress
	default:
		result = observe.Result{Outcome: observe.OutcomeError, Err: ErrInvalidOutcome}
		panicked = false
		return nil, false, ErrInvalidOutcome
	}

	workCtx, cancel := context.WithTimeout(obsCtx, g.cfg.lease)
	defer cancel()

	var resp []byte
	txErr := tx.Within(workCtx, func(txCtx context.Context) error {
		panicking := true
		defer func() {
			if panicking {
				fnPanicked = true
			}
		}()
		var fnErr error
		resp, fnErr = fn(txCtx)
		if fnErr != nil {
			panicking = false
			return fnErr
		}
		completeErr := g.store.Complete(txCtx, acq.Lease, resp, g.cfg.now().Add(g.cfg.ttl))
		panicking = false
		return completeErr
	})
	if txErr != nil {
		// On ErrOutcomeUnknown the commit may already have persisted
		// StatusCompleted or still be in flight; never release the lease.
		if !errors.Is(txErr, transaction.ErrOutcomeUnknown) {
			g.release(obsCtx, acq.Lease)
		}
		result = classifyErr(txErr)
		panicked = false
		return nil, false, txErr
	}
	result = observe.Result{Outcome: observe.OutcomeSuccess}
	panicked = false
	return append([]byte(nil), resp...), false, nil
}

// Do runs a typed non-transactional operation through Guard.Execute, encoding
// Res as JSON for the replay snapshot. For protobuf or custom binary payloads,
// use Guard.Execute directly.
func Do[Res any](
	ctx context.Context,
	g *Guard,
	scope, key, fingerprint string,
	fn func(context.Context) (Res, error),
) (Res, bool, error) {
	var zero Res
	if g == nil {
		return zero, false, ErrNilGuard
	}
	if fn == nil {
		return zero, false, ErrNilFunc
	}
	raw, replayed, err := g.Execute(ctx, scope, key, fingerprint, func(execCtx context.Context) ([]byte, error) {
		val, fnErr := fn(execCtx)
		if fnErr != nil {
			return nil, fnErr
		}
		return json.Marshal(val)
	})
	if err != nil {
		return zero, false, err
	}
	return decodeResult[Res](raw, replayed)
}

// DoWithin runs a typed transactional operation through Guard.ExecuteWithin,
// encoding Res as JSON for the replay snapshot. For protobuf or custom binary
// payloads, use Guard.ExecuteWithin directly.
func DoWithin[Res any](
	ctx context.Context,
	g *Guard,
	tx transaction.Transactor,
	scope, key, fingerprint string,
	fn func(context.Context) (Res, error),
) (Res, bool, error) {
	var zero Res
	if g == nil {
		return zero, false, ErrNilGuard
	}
	if fn == nil {
		return zero, false, ErrNilFunc
	}
	raw, replayed, err := g.ExecuteWithin(ctx, tx, scope, key, fingerprint, func(txCtx context.Context) ([]byte, error) {
		val, fnErr := fn(txCtx)
		if fnErr != nil {
			return nil, fnErr
		}
		return json.Marshal(val)
	})
	if err != nil {
		return zero, false, err
	}
	return decodeResult[Res](raw, replayed)
}

func decodeResult[Res any](raw []byte, replayed bool) (Res, bool, error) {
	var res Res
	if len(raw) == 0 {
		return res, replayed, nil
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		var zero Res
		return zero, false, fmt.Errorf("idempotency: decode response: %w", err)
	}
	return res, replayed, nil
}

// Fingerprint computes a canonical SHA-256 hex digest over req's JSON
// representation. Go's encoding/json sorts map keys deterministically. See
// "Fingerprints".
func Fingerprint(req any) (string, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("idempotency: fingerprint marshal: %w", err)
	}
	return FingerprintBytes(data), nil
}

// FingerprintBytes computes a SHA-256 hex digest over raw bytes.
func FingerprintBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Run periodically purges expired records until Shutdown is called or ctx
// ends. See "Retention".
func (g *Guard) Run(ctx context.Context) error {
	stopCtx, workCtx, done, err := g.gate.Begin(ctx)
	if err != nil {
		if errors.Is(err, lifecycle.ErrStopped) {
			return nil
		}
		return err
	}
	defer done()

	ticker := time.NewTicker(g.cfg.purgeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCtx.Done():
			return nil
		case <-ticker.C:
			g.purge(workCtx)
		}
	}
}

// Shutdown stops the background purge loop gracefully.
func (g *Guard) Shutdown(ctx context.Context) error {
	return g.gate.Shutdown(ctx)
}

func (g *Guard) acquireExpiresAt(now time.Time) time.Time {
	return now.Add(max(g.cfg.ttl, g.cfg.lease))
}

func (g *Guard) purge(ctx context.Context) {
	if _, err := g.store.Purge(ctx, g.cfg.now()); err != nil && ctx.Err() == nil {
		g.cfg.logger.LogAttrs(ctx, slog.LevelError, "idempotency purge failed", logging.Error(err))
	}
}

func (g *Guard) release(ctx context.Context, lease Lease) {
	relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := g.store.Release(relCtx, lease); err != nil && !errors.Is(err, ErrLeaseLost) {
		g.cfg.logger.LogAttrs(ctx, slog.LevelWarn, "idempotency lease release failed",
			slog.String(observe.AttrScope, lease.Scope),
			logging.Error(err))
	}
}

func validateArgs(scope, key string, fn func(context.Context) ([]byte, error)) error {
	if scope == "" {
		return ErrEmptyScope
	}
	if key == "" {
		return ErrEmptyKey
	}
	if fn == nil {
		return ErrNilFunc
	}
	return nil
}

func classifyErr(err error) observe.Result {
	switch {
	case errors.Is(err, ErrFingerprintMismatch), errors.Is(err, ErrInProgress), errors.Is(err, transaction.ErrConflict):
		return observe.Result{Outcome: observe.OutcomeConflict, Err: err}
	case errors.Is(err, ErrLeaseLost):
		return observe.Result{Outcome: observe.OutcomeLeaseLost, Err: err}
	default:
		return observe.Result{Outcome: observe.OutcomeError, Err: err}
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never fails
	return hex.EncodeToString(b)
}
