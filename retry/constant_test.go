package retry_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-jimu/components/retry"
)

// Intent: Constant takes Rand like Exponential, so jittered delays are
// deterministic in unit tests.
func TestConstantUsesInjectedRand(t *testing.T) {
	low := retry.Constant(retry.ConstantConfig{Delay: time.Second, Rand: func(int64) int64 { return 0 }})
	if got := low.Next(1); got != 0 {
		t.Fatalf("full jitter with Rand 0 = %v, want 0", got)
	}
	equal := retry.Constant(retry.ConstantConfig{Delay: time.Second, Jitter: retry.JitterEqual, Rand: func(int64) int64 { return 0 }})
	if got := equal.Next(1); got != 500*time.Millisecond {
		t.Fatalf("equal jitter with Rand 0 = %v, want 500ms", got)
	}
}

// Intent: when the next delay would outlast ctx's deadline, Do fails at once
// with context.DeadlineExceeded instead of sleeping until the deadline, and
// reports no retry that cannot happen.
func TestDoFailsFastWhenDelayOutlastsDeadline(t *testing.T) {
	errTransient := errors.New("transient")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	retries := 0
	start := time.Now()
	err := retry.Do(ctx, func(context.Context) error { return errTransient },
		retry.WithMaxAttempts(5),
		retry.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: time.Hour, Jitter: retry.JitterNone})),
		retry.WithErrors(errTransient),
		retry.WithOnRetry(func(retry.Attempt) { retries++ }),
	)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errTransient) {
		t.Fatalf("err = %v, want DeadlineExceeded joined with the last error", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Do returned after %v, want at once", elapsed)
	}
	if retries != 0 {
		t.Fatalf("OnRetry ran %d times, want 0", retries)
	}
}
