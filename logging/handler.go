package logging

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
)

type (
	// Handler wraps a slog.Handler and runs HandleFuncs on every record before
	// passing it on. Slog handlers derived through WithAttrs and WithGroup
	// share the HandleFuncs, so a later Apply reaches them as well.
	Handler struct {
		handler slog.Handler
		hooks   *hooks
	}

	// HandlerOption configures a Handler; pass it to NewHandler, Apply, or
	// Handler.Apply.
	HandlerOption func(*Handler)

	// HandleFunc runs on every record before the wrapped slog handler sees it,
	// for example to add attributes from ctx with r.AddAttrs. It runs on the
	// logging goroutine, so make it fast and safe for concurrent use.
	HandleFunc func(context.Context, *slog.Record)
)

// hooks holds HandleFuncs as a copy-on-write slice, so Handle reads them
// without locking while Apply adds to them concurrently.
type hooks struct {
	mu    sync.Mutex
	funcs atomic.Pointer[[]HandleFunc]
}

func newHooks(funcs []HandleFunc) *hooks {
	h := &hooks{}
	copied := append([]HandleFunc(nil), funcs...)
	h.funcs.Store(&copied)
	return h
}

func (h *hooks) load() []HandleFunc {
	if funcs := h.funcs.Load(); funcs != nil {
		return *funcs
	}
	return nil
}

func (h *hooks) add(fn HandleFunc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	next := append(append([]HandleFunc(nil), h.load()...), fn)
	h.funcs.Store(&next)
}

var _ slog.Handler = (*Handler)(nil)

// NewHandler wraps hdl. When hdl is already a *Handler, the new Handler starts
// with a copy of its HandleFuncs, so opts do not change hdl.
func NewHandler(hdl slog.Handler, opts ...HandlerOption) slog.Handler {
	nh := &Handler{handler: hdl}
	if ch, ok := hdl.(*Handler); ok && ch != nil {
		nh.handler = ch.handler
		nh.hooks = newHooks(ch.hooks.load())
	} else {
		nh.hooks = newHooks(nil)
	}
	for _, opt := range opts {
		nh.Apply(opt)
	}
	return nh
}

func (ch *Handler) clone(hdl slog.Handler) *Handler {
	return &Handler{handler: hdl, hooks: ch.hooks}
}

// Enabled reports whether the wrapped slog handler handles level.
func (ch *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return ch.handler.Enabled(ctx, level)
}

// Handle runs the HandleFuncs in the order they were added, then passes r to
// the wrapped slog handler and returns its error.
func (ch *Handler) Handle(ctx context.Context, r slog.Record) error {
	for _, fn := range ch.hooks.load() {
		fn(ctx, &r)
	}
	return ch.handler.Handle(ctx, r)
}

// WithAttrs returns a Handler that wraps the wrapped slog handler's WithAttrs
// and shares this Handler's HandleFuncs.
func (ch *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	hdl := ch.handler.WithAttrs(attrs)
	return ch.clone(hdl)
}

// WithGroup returns a Handler that wraps the wrapped slog handler's WithGroup
// and shares this Handler's HandleFuncs.
func (ch *Handler) WithGroup(name string) slog.Handler {
	hdl := ch.handler.WithGroup(name)
	return ch.clone(hdl)
}

// Apply applies opt to the slog handler. A nil opt is ignored. It is safe to
// call concurrently with logging.
func (ch *Handler) Apply(opt HandlerOption) {
	if opt != nil {
		opt(ch)
	}
}

// WithHandleFunc adds fn to the Handler's HandleFuncs. A nil fn is ignored.
func WithHandleFunc(fn HandleFunc) HandlerOption {
	return func(h *Handler) {
		if fn != nil {
			h.hooks.add(fn)
		}
	}
}
