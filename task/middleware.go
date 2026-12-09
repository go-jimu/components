package task

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/go-jimu/components/logging"
	"github.com/go-jimu/components/observe"
)

// Middleware wraps a HandleFunc. See "Middleware".
type Middleware func(HandleFunc) HandleFunc

// Chain wraps handler with middleware in declaration order: the first
// middleware is the outermost, so Chain(h, a, b) runs a, then b, then h. Nil
// middleware is skipped. Chain of a nil task handler returns nil.
func Chain(handler Handler, middleware ...Middleware) Handler {
	if handler == nil {
		return nil
	}
	return chainedHandler{
		Handler: handler,
		handle:  ChainFunc(handler.Handle, middleware...),
	}
}

type chainedHandler struct {
	Handler
	handle HandleFunc
}

func (c chainedHandler) Handle(ctx context.Context, t Task) error {
	return c.handle(ctx, t)
}

// ChainFunc wraps fn with middleware in declaration order. Nil middleware is
// skipped.
func ChainFunc(fn HandleFunc, middleware ...Middleware) HandleFunc {
	for i := len(middleware) - 1; i >= 0; i-- {
		if middleware[i] != nil {
			fn = middleware[i](fn)
		}
	}
	return fn
}

// Recover converts a task handler panic into an error wrapping ErrPanic. It
// returns ErrNilHandler when the wrapped function is nil.
func Recover() Middleware {
	return func(next HandleFunc) HandleFunc {
		return func(ctx context.Context, t Task) (err error) {
			if next == nil {
				return ErrNilHandler
			}
			defer func() {
				if recovered := recover(); recovered != nil {
					err = panicAsError(recovered)
				}
			}()
			return next(ctx, t)
		}
	}
}

// Logging logs each task handler call: "task handler started" and "task
// handler completed" at Debug, and "task handler failed" at Warn when the
// provider retries the task, or at Error when it does not, when the retry
// budget from ExecutionInfo is unknown, or when the task handler panicked. A
// nil logger means slog.Default(). Pass it before Recover to Chain; see
// "Middleware".
func Logging(logger *slog.Logger) Middleware {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next HandleFunc) HandleFunc {
		return func(ctx context.Context, t Task) error {
			startedAt := time.Now()
			info, _ := ExecutionInfoFromContext(ctx)
			attrs := taskAttrs(t, info)
			logger.LogAttrs(ctx, slog.LevelDebug, "task handler started", attrs...)

			err := ErrNilHandler
			if next != nil {
				err = next(ctx, t)
			}
			attrs = append(attrs, slog.Int64(observe.AttrElapsedMS, time.Since(startedAt).Milliseconds()))
			if err == nil {
				logger.LogAttrs(ctx, slog.LevelDebug, "task handler completed", attrs...)
				return nil
			}

			level := slog.LevelError
			final, known := finalAttempt(info, err)
			if known {
				attrs = append(attrs, slog.Bool(observe.AttrFinal, final))
				if !final && !errors.Is(err, ErrPanic) {
					level = slog.LevelWarn
				}
			}
			logger.LogAttrs(ctx, level, "task handler failed", append(attrs, logging.Error(err))...)
			return err
		}
	}
}

// Observing wraps HandleFunc with observe.Observer instrumentation for tracing
// and metrics. Place it outside Recover so recovered panics are reported as
// observe.OutcomePanic; unrecovered panics also close the observation with
// observe.OutcomePanic before continuing to unwind. A nil observer defaults to
// observe.NopObserver().
func Observing(observer observe.Observer) Middleware {
	if observer == nil {
		observer = observe.NopObserver()
	}
	return func(next HandleFunc) HandleFunc {
		return func(ctx context.Context, t Task) (err error) {
			startedAt := time.Now()
			info, _ := ExecutionInfoFromContext(ctx)
			taskID := t.ID()
			if taskID == "" {
				taskID = info.TaskID()
			}
			queue := t.Queue()
			if queue == "" {
				queue = info.Queue()
			}
			attempt := 1
			if rc, ok := info.RetryCount(); ok {
				attempt = rc + 1
			}
			obsCtx, end := observe.Start(ctx, observer, observe.Operation{
				Component: observe.ComponentTask,
				Action:    observe.ActionHandle,
				Role:      observe.RoleConsumer,
				Kind:      string(t.Kind()),
				ID:        taskID,
				Queue:     queue,
				Attempt:   attempt,
			})
			panicked := true
			defer func() {
				res := observe.Result{
					Outcome:  observe.OutcomeSuccess,
					Duration: time.Since(startedAt),
				}
				if panicked {
					res.Outcome = observe.OutcomePanic
					res.Final = true
				} else if err != nil {
					res.Err = err
					final, known := finalAttempt(info, err)
					res.Final = final
					switch {
					case errors.Is(err, ErrPanic):
						res.Outcome = observe.OutcomePanic
					case errors.Is(err, ErrPermanent):
						res.Outcome = observe.OutcomePermanent
						res.Final = true
					case known && !final:
						res.Outcome = observe.OutcomeRetried
					default:
						res.Outcome = observe.OutcomeError
					}
				}
				end(res)
			}()
			if next == nil {
				panicked = false
				return ErrNilHandler
			}
			err = next(obsCtx, t)
			panicked = false
			return err
		}
	}
}

// Propagating extracts cross-boundary trace metadata from t.Headers() onto ctx
// before invoking next. A nil or no-op propagator skips header cloning.
func Propagating(propagator observe.Propagator) Middleware {
	if propagator == nil || propagator == observe.NopPropagator() {
		return func(next HandleFunc) HandleFunc {
			return func(ctx context.Context, t Task) error {
				if next == nil {
					return ErrNilHandler
				}
				return next(ctx, t)
			}
		}
	}
	return func(next HandleFunc) HandleFunc {
		return func(ctx context.Context, t Task) error {
			if next == nil {
				return ErrNilHandler
			}
			if headers := t.Headers(); len(headers) > 0 {
				ctx = observe.Extract(ctx, propagator, observe.Carrier(headers))
			}
			return next(ctx, t)
		}
	}
}

func finalAttempt(info ExecutionInfo, err error) (bool, bool) {
	if errors.Is(err, ErrPermanent) {
		return true, true
	}
	retryCount, countSet := info.RetryCount()
	maxRetry, maxSet := info.MaxRetry()
	if !countSet || !maxSet {
		return false, false
	}
	return retryCount >= maxRetry, true
}

func taskAttrs(t Task, info ExecutionInfo) []slog.Attr {
	taskID := t.ID()
	if taskID == "" {
		taskID = info.TaskID()
	}
	attrs := []slog.Attr{
		slog.String(observe.AttrTaskKind, string(t.Kind())),
		slog.String(observe.AttrQueue, t.Queue()),
		slog.String(observe.AttrTaskID, taskID),
	}
	if info.Queue() != "" {
		attrs = append(attrs, slog.String("execution_queue", info.Queue()))
	}
	if retryCount, ok := info.RetryCount(); ok {
		attrs = append(attrs, slog.Int("retry_count", retryCount))
	}
	if maxRetry, ok := info.MaxRetry(); ok {
		attrs = append(attrs, slog.Int("max_retry", maxRetry))
	}
	return attrs
}

func panicAsError(recovered any) error {
	if err, ok := recovered.(error); ok {
		return fmt.Errorf("%w: %w", ErrPanic, err)
	}
	return fmt.Errorf("%w: %v", ErrPanic, recovered)
}
