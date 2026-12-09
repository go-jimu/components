package task

import (
	"context"
	"sync"
)

// Handler handles the tasks of one Kind. Kind returns that kind; Handle
// processes one attempt and reports its outcome. See "Handling".
type Handler interface {
	Kind() Kind
	Handle(context.Context, Task) error
}

// HandleFunc is the function form of Handler.Handle. NewRawHandler binds it to
// a task kind, and Middleware wraps it.
type HandleFunc func(context.Context, Task) error

// Registrar registers task handlers. Registration starts nothing; runtime
// lifecycle belongs to github.com/go-jimu/components/lifecycle.
type Registrar interface {
	Register(Handler) error
}

type functionHandler struct {
	kind Kind
	fn   HandleFunc
}

// NewRawHandler constructs a Handler that handles kind with fn on the raw Task
// envelope. Its Handle returns ErrNilHandler when fn is nil. For typed payload
// handling, prefer NewHandler or Bind.
func NewRawHandler(kind Kind, fn HandleFunc) Handler {
	return functionHandler{kind: kind, fn: fn}
}

func (h functionHandler) Kind() Kind {
	return h.kind
}

func (h functionHandler) Handle(ctx context.Context, t Task) error {
	if h.fn == nil {
		return ErrNilHandler
	}
	return h.fn(ctx, t)
}

// Router registers task handlers by task kind and dispatches tasks to them.
// Adapters use it to implement Registrar; its methods are safe for concurrent
// use.
type Router struct {
	mu       sync.RWMutex
	handlers map[Kind]Handler
}

var _ Registrar = (*Router)(nil)

// NewRouter constructs an empty task router.
func NewRouter() *Router {
	return &Router{handlers: make(map[Kind]Handler)}
}

// Register registers handler for its task kind. It returns ErrNilHandler,
// ErrEmptyKind, or ErrDuplicateHandler when handler is nil, has an empty kind,
// or its kind already has a task handler.
func (r *Router) Register(handler Handler) error {
	if handler == nil {
		return ErrNilHandler
	}
	kind := handler.Kind()
	if kind == "" {
		return ErrEmptyKind
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.handlers[kind]; ok {
		return ErrDuplicateHandler
	}
	r.handlers[kind] = handler
	return nil
}

// Handle dispatches t to the task handler registered for t.Kind() and returns
// its result, or ErrUnhandledKind when none is registered.
func (r *Router) Handle(ctx context.Context, t Task) error {
	r.mu.RLock()
	handler := r.handlers[t.Kind()]
	r.mu.RUnlock()
	if handler == nil {
		return ErrUnhandledKind
	}
	return handler.Handle(ctx, t)
}
