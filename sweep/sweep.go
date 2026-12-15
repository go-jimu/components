package sweep

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// ErrNilFunc is returned by Each when due or work is nil.
var ErrNilFunc = errors.New("sweep: function is nil")

// Failures is the error Each returns when work failed for some items. See
// "Failures".
type Failures struct {
	// Listed is how many items due listed.
	Listed int
	// Errs holds each failed item's error, in the order due listed the items.
	Errs []error
}

// Error reports how many items failed and the first failure.
func (f *Failures) Error() string {
	return fmt.Sprintf("sweep: %d of %d items failed, first: %v", len(f.Errs), f.Listed, f.Errs[0])
}

// Unwrap returns each failed item's error.
func (f *Failures) Unwrap() []error {
	return f.Errs
}

// Option configures Each.
type Option func(*config)

type config struct {
	concurrency int
}

// WithConcurrency sets how many items run at once, 1 by default; n below 1
// is ignored.
func WithConcurrency(n int) Option {
	return func(c *config) {
		if n >= 1 {
			c.concurrency = n
		}
	}
}

// Each calls due once and work for each item it listed, keeping an item's
// failure from the others. See "Sweeps".
func Each[T any](ctx context.Context, due func(context.Context) ([]T, error), work func(context.Context, T) error, opts ...Option) error {
	if due == nil || work == nil {
		return ErrNilFunc
	}
	cfg := config{concurrency: 1}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	items, err := due(ctx)
	if err != nil {
		return err
	}
	errs := make([]error, len(items))
	stopped := run(ctx, items, work, errs, cfg.concurrency)
	failures := &Failures{Listed: len(items)}
	for _, err := range errs {
		if err != nil {
			failures.Errs = append(failures.Errs, err)
		}
	}
	switch {
	case stopped != nil && len(failures.Errs) > 0:
		return errors.Join(stopped, failures)
	case stopped != nil:
		return stopped
	case len(failures.Errs) > 0:
		return failures
	}
	return nil
}

// run calls work for each item until ctx ends, at most concurrency at once,
// and returns ctx's error when it left items unstarted. A panic in work is
// raised again on the caller's goroutine after the started calls returned.
func run[T any](ctx context.Context, items []T, work func(context.Context, T) error, errs []error, concurrency int) error {
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		panicked any
	)
	slots := make(chan struct{}, concurrency)
	var stopped error
	for i, item := range items {
		select {
		case <-ctx.Done():
			stopped = ctx.Err()
		case slots <- struct{}{}:
		}
		if stopped != nil {
			break
		}
		wg.Go(func() {
			defer func() {
				<-slots
				if r := recover(); r != nil {
					mu.Lock()
					if panicked == nil {
						panicked = r
					}
					mu.Unlock()
				}
			}()
			errs[i] = work(ctx, item)
		})
	}
	wg.Wait()
	if panicked != nil {
		panic(panicked)
	}
	return stopped
}
