package retry

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const defaultMaxAttempts = 3

var (
	// ErrPermanent marks a failure that retrying cannot fix. Do and DoValue
	// stop immediately when an error matches ErrPermanent, even if the retry
	// predicate returns true. See "Permanent errors".
	ErrPermanent = errors.New("permanent failure")

	// ErrNoPredicate reports that Do or DoValue was called without WithIf or
	// WithErrors. Callers must classify retryable errors explicitly.
	ErrNoPredicate = errors.New("retry: retry predicate is required")

	// ErrNilFunc reports that Do or DoValue received a nil function.
	ErrNilFunc = errors.New("retry: function is nil")
)

// Permanent wraps err with ErrPermanent so retry loops and async failure
// policies stop retrying immediately. It returns nil for a nil err.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrPermanent) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrPermanent, err)
}

// IsPermanent reports whether err matches ErrPermanent.
func IsPermanent(err error) bool {
	return errors.Is(err, ErrPermanent)
}

// Attempt describes a failed execution that is about to be retried.
type Attempt struct {
	// Number is the 1-indexed attempt that just failed.
	Number int
	// Err is the error returned by that attempt.
	Err error
	// Delay is the wait duration before the next attempt.
	Delay time.Duration
}

// Option configures Do and DoValue. Later options override earlier ones for
// the same setting.
type Option func(*config)

type config struct {
	maxAttempts int
	maxElapsed  time.Duration
	backoff     Backoff
	retryIf     func(error) bool
	onRetry     func(Attempt)
}

func defaultConfig() config {
	return config{
		maxAttempts: defaultMaxAttempts,
		backoff:     Exponential(ExponentialConfig{}),
	}
}

// WithMaxAttempts sets the total number of attempts, including the initial
// execution. Default is 3; values below 1 are ignored. To retry without an
// attempt cap (bounded by ctx or WithMaxElapsed), use WithUnlimitedAttempts.
func WithMaxAttempts(n int) Option {
	return func(c *config) {
		if n >= 1 {
			c.maxAttempts = n
		}
	}
}

// WithUnlimitedAttempts removes the attempt cap so Do/DoValue retry until fn
// succeeds, returns a non-retryable or ErrPermanent error, or ctx /
// WithMaxElapsed expires. Always pair it with a ctx deadline or WithMaxElapsed.
func WithUnlimitedAttempts() Option {
	return func(c *config) {
		c.maxAttempts = 0
	}
}

// WithMaxElapsed caps the total wall-clock time spent across attempts and
// backoff sleeps, in addition to ctx's own deadline. Non-positive values clear
// the cap.
func WithMaxElapsed(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.maxElapsed = d
		} else {
			c.maxElapsed = 0
		}
	}
}

// WithBackoff sets the Backoff strategy used between retries. A nil backoff is
// ignored.
func WithBackoff(b Backoff) Option {
	return func(c *config) {
		if b != nil {
			c.backoff = b
		}
	}
}

// WithIf sets the predicate that classifies which errors may be retried. Do
// returns ErrNoPredicate unless WithIf or WithErrors is set.
func WithIf(pred func(error) bool) Option {
	return func(c *config) {
		c.retryIf = pred
	}
}

// WithErrors retries errors matching any target via errors.Is. Passing no
// targets clears the predicate.
func WithErrors(targets ...error) Option {
	if len(targets) == 0 {
		return func(c *config) { c.retryIf = nil }
	}
	copied := append([]error(nil), targets...)
	return func(c *config) {
		c.retryIf = func(err error) bool {
			for _, target := range copied {
				if errors.Is(err, target) {
					return true
				}
			}
			return false
		}
	}
}

// WithOnRetry registers a callback invoked after a retryable failure and
// before sleeping for the next attempt.
func WithOnRetry(fn func(Attempt)) Option {
	return func(c *config) {
		c.onRetry = fn
	}
}

// Do executes fn and retries on errors approved by WithIf or WithErrors. See
// "Conditional retry".
func Do(ctx context.Context, fn func(context.Context) error, opts ...Option) error {
	if fn == nil {
		return ErrNilFunc
	}
	_, err := DoValue(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	}, opts...)
	return err
}

// DoValue executes fn and retries on errors approved by WithIf or WithErrors,
// returning the successful value or the final error. See "Conditional retry".
func DoValue[T any](ctx context.Context, fn func(context.Context) (T, error), opts ...Option) (T, error) {
	var zero T
	if fn == nil {
		return zero, ErrNilFunc
	}
	cfg := defaultConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.retryIf == nil {
		return zero, ErrNoPredicate
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.maxElapsed > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cfg.maxElapsed)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	var lastErr error
	for attempt := 1; cfg.maxAttempts == 0 || attempt <= cfg.maxAttempts; attempt++ {
		val, err := fn(ctx)
		if err == nil {
			return val, nil
		}
		lastErr = err
		if IsPermanent(err) || !cfg.retryIf(err) || (cfg.maxAttempts > 0 && attempt == cfg.maxAttempts) {
			return zero, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return zero, joinContextErr(ctxErr, lastErr)
		}
		delay := cfg.backoff.Next(attempt)
		if delay < 0 {
			delay = 0
		}
		if deadline, ok := ctx.Deadline(); ok && delay >= time.Until(deadline) {
			// The next attempt could not start before the deadline.
			return zero, joinContextErr(context.DeadlineExceeded, lastErr)
		}
		if cfg.onRetry != nil {
			cfg.onRetry(Attempt{
				Number: attempt,
				Err:    err,
				Delay:  delay,
			})
		}
		if err := sleep(ctx, delay); err != nil {
			return zero, joinContextErr(err, lastErr)
		}
	}
	return zero, lastErr
}

func joinContextErr(ctxErr, lastErr error) error {
	if lastErr == nil {
		return ctxErr
	}
	if errors.Is(lastErr, ctxErr) {
		return lastErr
	}
	return errors.Join(ctxErr, lastErr)
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
