package retry_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/retry"
	"github.com/go-jimu/components/transaction"
)

var (
	errTransient = errors.New("transient error")
	errFatal     = errors.New("fatal error")
)

func TestExponentialBackoffBoundsAndOverflow(t *testing.T) {
	b := retry.Exponential(retry.ExponentialConfig{
		Min:    10 * time.Millisecond,
		Max:    100 * time.Millisecond,
		Factor: 2.0,
		Jitter: retry.JitterNone,
	})
	want := []time.Duration{
		10 * time.Millisecond,
		20 * time.Millisecond,
		40 * time.Millisecond,
		80 * time.Millisecond,
		100 * time.Millisecond,
		100 * time.Millisecond,
	}
	for i, w := range want {
		if got := b.Next(i + 1); got != w {
			t.Fatalf("attempt %d: got %v, want %v", i+1, got, w)
		}
	}
	// Very large attempts must never overflow or return negative durations.
	if got := b.Next(10000); got != 100*time.Millisecond {
		t.Fatalf("large attempt: got %v, want 100ms", got)
	}
	// Attempt <= 0 normalizes to attempt 1.
	if got := b.Next(0); got != 10*time.Millisecond {
		t.Fatalf("attempt 0: got %v, want 10ms", got)
	}
}

func TestExponentialBackoffJitterBounds(t *testing.T) {
	t.Run("full jitter stays in [0, base]", func(t *testing.T) {
		b := retry.Exponential(retry.ExponentialConfig{
			Min:    10 * time.Millisecond,
			Max:    10 * time.Millisecond,
			Jitter: retry.JitterFull,
		})
		for range 200 {
			got := b.Next(1)
			if got < 0 || got > 10*time.Millisecond {
				t.Fatalf("full jitter out of bounds: %v", got)
			}
		}
	})

	t.Run("equal jitter stays in [base/2, base]", func(t *testing.T) {
		b := retry.Exponential(retry.ExponentialConfig{
			Min:    10 * time.Millisecond,
			Max:    10 * time.Millisecond,
			Jitter: retry.JitterEqual,
		})
		for range 200 {
			got := b.Next(1)
			if got < 5*time.Millisecond || got > 10*time.Millisecond {
				t.Fatalf("equal jitter out of bounds: %v", got)
			}
		}
	})

	t.Run("custom deterministic Rand", func(t *testing.T) {
		b := retry.Exponential(retry.ExponentialConfig{
			Min:    10 * time.Millisecond,
			Max:    100 * time.Millisecond,
			Jitter: retry.JitterFull,
			Rand:   func(n int64) int64 { return n - 1 },
		})
		if got := b.Next(1); got != 10*time.Millisecond {
			t.Fatalf("got %v, want 10ms", got)
		}
	})
}

func TestConstantBackoff(t *testing.T) {
	if got := retry.Constant(retry.ConstantConfig{Delay: 5 * time.Millisecond, Jitter: retry.JitterNone}).Next(3); got != 5*time.Millisecond {
		t.Fatalf("got %v, want 5ms", got)
	}
	if got := retry.Constant(retry.ConstantConfig{Delay: -time.Second, Jitter: retry.JitterFull}).Next(1); got != 0 {
		t.Fatalf("negative delay: got %v, want 0", got)
	}
}

func TestBackoffFuncNil(t *testing.T) {
	var fn retry.BackoffFunc
	if got := fn.Next(1); got != 0 {
		t.Fatalf("got %v, want 0", got)
	}
}

func TestDoValidation(t *testing.T) {
	if err := retry.Do(context.Background(), nil, retry.WithErrors(errTransient)); !errors.Is(err, retry.ErrNilFunc) {
		t.Fatalf("nil fn: got %v, want ErrNilFunc", err)
	}
	called := false
	err := retry.Do(context.Background(), func(context.Context) error {
		called = true
		return nil
	})
	if !errors.Is(err, retry.ErrNoPredicate) {
		t.Fatalf("missing predicate: got %v, want ErrNoPredicate", err)
	}
	if called {
		t.Fatal("fn should not run when predicate is missing")
	}
}

func TestDoSuccessAndTransientRecovery(t *testing.T) {
	var attempts int
	var recorded []retry.Attempt
	err := retry.Do(context.Background(), func(context.Context) error {
		attempts++
		if attempts < 3 {
			return fmt.Errorf("attempt %d: %w", attempts, errTransient)
		}
		return nil
	},
		retry.WithMaxAttempts(4),
		retry.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: time.Millisecond, Jitter: retry.JitterNone})),
		retry.WithErrors(errTransient),
		retry.WithOnRetry(func(a retry.Attempt) { recorded = append(recorded, a) }),
	)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if len(recorded) != 2 || recorded[0].Number != 1 || recorded[1].Number != 2 || recorded[0].Delay != time.Millisecond {
		t.Fatalf("recorded retries = %+v", recorded)
	}
}

func TestDoPermanentStopsImmediatelyEvenWhenPredicateAllows(t *testing.T) {
	var attempts int
	err := retry.Do(context.Background(), func(context.Context) error {
		attempts++
		return retry.Permanent(errTransient)
	},
		retry.WithMaxAttempts(5),
		retry.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: 0, Jitter: retry.JitterNone})),
		retry.WithIf(func(error) bool { return true }),
	)
	if !retry.IsPermanent(err) || !errors.Is(err, errTransient) {
		t.Fatalf("err = %v, want permanent wrapping errTransient", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
	if retry.Permanent(nil) != nil {
		t.Fatal("Permanent(nil) must return nil")
	}
}

func TestDoNonMatchingErrorDoesNotRetry(t *testing.T) {
	var attempts int
	err := retry.Do(context.Background(), func(context.Context) error {
		attempts++
		return errFatal
	},
		retry.WithMaxAttempts(5),
		retry.WithErrors(transaction.ErrConflict),
	)
	if !errors.Is(err, errFatal) {
		t.Fatalf("err = %v, want errFatal", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestDoExhaustedAttempts(t *testing.T) {
	var attempts int
	err := retry.Do(context.Background(), func(context.Context) error {
		attempts++
		return errTransient
	},
		retry.WithMaxAttempts(3),
		retry.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: 0, Jitter: retry.JitterNone})),
		retry.WithErrors(errTransient),
	)
	if !errors.Is(err, errTransient) {
		t.Fatalf("err = %v, want errTransient", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

func TestDoRespectsContextCancellation(t *testing.T) {
	t.Run("already canceled before start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		called := false
		err := retry.Do(ctx, func(context.Context) error {
			called = true
			return nil
		}, retry.WithErrors(errTransient))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if called {
			t.Fatal("fn must not run on canceled ctx")
		}
	})

	t.Run("canceled during backoff sleep", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		err := retry.Do(ctx, func(context.Context) error {
			go func() {
				time.Sleep(10 * time.Millisecond)
				cancel()
			}()
			return errTransient
		},
			retry.WithMaxAttempts(5),
			retry.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: time.Hour, Jitter: retry.JitterNone})),
			retry.WithErrors(errTransient),
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})

	t.Run("max elapsed budget", func(t *testing.T) {
		err := retry.Do(context.Background(), func(context.Context) error {
			return errTransient
		},
			retry.WithMaxAttempts(100),
			retry.WithMaxElapsed(25*time.Millisecond),
			retry.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: 15 * time.Millisecond, Jitter: retry.JitterNone})),
			retry.WithErrors(errTransient),
		)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestDoValueReturnsResult(t *testing.T) {
	var attempts int
	got, err := retry.DoValue(context.Background(), func(context.Context) (string, error) {
		attempts++
		if attempts == 1 {
			return "", transaction.ErrConflict
		}
		return "ok", nil
	},
		retry.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: 0, Jitter: retry.JitterNone})),
		retry.WithErrors(transaction.ErrConflict),
	)
	if err != nil || got != "ok" || attempts != 2 {
		t.Fatalf("got = (%q, %v) attempts=%d", got, err, attempts)
	}
}

func TestBackoffConcurrentUse(t *testing.T) {
	b := retry.Exponential(retry.ExponentialConfig{Min: time.Millisecond, Max: 100 * time.Millisecond})
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for attempt := 1; attempt <= 20; attempt++ {
				d := b.Next(attempt)
				if d < 0 || d > 100*time.Millisecond {
					t.Errorf("delay out of range: %v", d)
				}
			}
		}()
	}
	wg.Wait()
}

func TestDoUnlimitedAttemptsAndJoinsRootCauseOnTimeout(t *testing.T) {
	var attempts int
	err := retry.Do(context.Background(), func(context.Context) error {
		attempts++
		return errTransient
	},
		retry.WithUnlimitedAttempts(),
		retry.WithMaxElapsed(25*time.Millisecond),
		retry.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: 5 * time.Millisecond, Jitter: retry.JitterNone})),
		retry.WithErrors(errTransient),
	)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errTransient) {
		t.Fatalf("err = %v, want joined DeadlineExceeded + errTransient", err)
	}
	if attempts < 2 {
		t.Fatalf("attempts = %d, want >= 2", attempts)
	}
}

func TestDoPreservesWrappedContextErrMessage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	wrappedErr := errors.Join(errors.New("upstream db call aborted"), context.Canceled)
	err := retry.Do(ctx, func(context.Context) error {
		cancel()
		return wrappedErr
	},
		retry.WithMaxAttempts(3),
		retry.WithErrors(context.Canceled),
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !errors.Is(err, wrappedErr) {
		t.Fatalf("err = %v, want wrapped diagnostic message preserved (%v)", err, wrappedErr)
	}
}
