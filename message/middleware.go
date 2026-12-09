package message

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/go-jimu/components/logging"
	"github.com/go-jimu/components/observe"
)

// HandleFunc is the signature of Handler.Handle.
type HandleFunc func(context.Context, Message) error

// Middleware wraps Handle, for logging, metrics, tracing, or inbox
// deduplication around a Handler. It returns next's error unless it means to
// change the failure the provider sees.
type Middleware func(next HandleFunc) HandleFunc

// Chain returns a Handler that listens to the kinds of handler and runs its
// Handle through middleware in declaration order: the first middleware is the
// outermost, so Chain(h, a, b) runs a, then b, then h. Nil middleware is
// skipped. Chain of a nil message handler is nil, which Subscribe rejects
// with ErrNilHandler. Subscribe the result in place of handler.
func Chain(handler Handler, middleware ...Middleware) Handler {
	if handler == nil {
		return nil
	}
	handle := handler.Handle
	for i := len(middleware) - 1; i >= 0; i-- {
		if middleware[i] != nil {
			handle = middleware[i](handle)
		}
	}
	return chained{Handler: handler, handle: handle}
}

type chained struct {
	Handler
	handle HandleFunc
}

func (c chained) Handle(ctx context.Context, msg Message) error {
	return c.handle(ctx, msg)
}

// Logging logs each Handle call at Debug, with ctx: "message handled" or
// "message handler failed" with the error under logging.Error. Both carry
// message_kind, message_id, message_key when set, and elapsed_ms. A nil logger
// means slog.Default().
func Logging(logger *slog.Logger) Middleware {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next HandleFunc) HandleFunc {
		return func(ctx context.Context, msg Message) error {
			if next == nil {
				return ErrNilHandler
			}
			if !logger.Enabled(ctx, slog.LevelDebug) {
				return next(ctx, msg)
			}
			startedAt := time.Now()
			err := next(ctx, msg)
			attrs := make([]slog.Attr, 0, 5)
			attrs = append(attrs,
				slog.String(observe.AttrMessageKind, string(msg.Kind())),
				slog.String(observe.AttrMessageID, msg.ID()),
			)
			if msg.Key() != "" {
				attrs = append(attrs, slog.String(observe.AttrMessageKey, msg.Key()))
			}
			attrs = append(attrs, slog.Int64(observe.AttrElapsedMS, time.Since(startedAt).Milliseconds()))
			if err != nil {
				logger.LogAttrs(ctx, slog.LevelDebug, "message handler failed", append(attrs, logging.Error(err))...)
				return err
			}
			logger.LogAttrs(ctx, slog.LevelDebug, "message handled", attrs...)
			return nil
		}
	}
}

// Observing wraps Handle with observe.Observer instrumentation for tracing and
// metrics. Unrecovered panics close the observation with observe.OutcomePanic
// before continuing to unwind. A nil observer defaults to
// observe.NopObserver().
func Observing(observer observe.Observer) Middleware {
	if observer == nil {
		observer = observe.NopObserver()
	}
	return func(next HandleFunc) HandleFunc {
		return func(ctx context.Context, msg Message) (err error) {
			startedAt := time.Now()
			obsCtx, end := observe.Start(ctx, observer, observe.Operation{
				Component: observe.ComponentMessage,
				Action:    observe.ActionHandle,
				Role:      observe.RoleConsumer,
				Kind:      string(msg.Kind()),
				ID:        msg.ID(),
				Key:       msg.Key(),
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
					if errors.Is(err, ErrPermanent) {
						res.Outcome = observe.OutcomePermanent
						res.Final = true
					} else {
						res.Outcome = observe.OutcomeError
					}
				}
				end(res)
			}()
			if next == nil {
				panicked = false
				return ErrNilHandler
			}
			err = next(obsCtx, msg)
			panicked = false
			return err
		}
	}
}

// Propagating extracts cross-boundary trace metadata from msg.Headers() onto
// ctx before invoking next. A nil or no-op propagator skips header cloning.
func Propagating(propagator observe.Propagator) Middleware {
	if propagator == nil || propagator == observe.NopPropagator() {
		return func(next HandleFunc) HandleFunc {
			return func(ctx context.Context, msg Message) error {
				if next == nil {
					return ErrNilHandler
				}
				return next(ctx, msg)
			}
		}
	}
	return func(next HandleFunc) HandleFunc {
		return func(ctx context.Context, msg Message) error {
			if next == nil {
				return ErrNilHandler
			}
			if headers := msg.Headers(); len(headers) > 0 {
				ctx = observe.Extract(ctx, propagator, observe.Carrier(headers))
			}
			return next(ctx, msg)
		}
	}
}
