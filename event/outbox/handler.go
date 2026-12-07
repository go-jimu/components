package outbox

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"sync/atomic"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/transaction"
)

// Handler is a must-run handler. Single-event handlers should prefer
// NewHandler or Bind; multi-event handlers (such as projectors) implement
// Handler directly. See "Handlers".
type Handler interface {
	// Name keys the handler's records; keep it stable, see "Handlers".
	Name() string
	// Listening returns the kinds the handler runs for.
	Listening() []event.Kind
	// Handle runs one event. Its error decides what follows: nil moves on,
	// ErrPermanent fails the record, anything else retries; see "Failures".
	Handle(ctx context.Context, e event.Event) error
}

// HandleFunc is the function form of Handler.Handle.
type HandleFunc func(context.Context, event.Event) error

// Middleware wraps Handle around a must-run Handler.
type Middleware func(next HandleFunc) HandleFunc

// Chain wraps handler with middleware in declaration order: the first
// middleware is the outermost, so Chain(h, a, b) runs a, then b, then h. Nil
// middleware is skipped; Chain of a nil handler returns nil.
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
	return chainedHandler{Handler: handler, handle: handle}
}

type chainedHandler struct {
	Handler
	handle HandleFunc
}

func (c chainedHandler) Handle(ctx context.Context, e event.Event) error {
	return c.handle(ctx, e)
}

// HandlerOption configures NewHandler and Bind.
type HandlerOption func(*handlerConfig)

type handlerConfig struct {
	middleware []Middleware
}

// WithMiddleware wraps the typed handler with middleware in declaration order.
func WithMiddleware(middleware ...Middleware) HandlerOption {
	return func(c *handlerConfig) {
		c.middleware = append(c.middleware, middleware...)
	}
}

type typedHandler[E event.Event] struct {
	name string
	kind event.Kind
	fn   func(context.Context, E) error
}

func (h typedHandler[E]) Name() string            { return h.name }
func (h typedHandler[E]) Listening() []event.Kind { return []event.Kind{h.kind} }

func (h typedHandler[E]) Handle(ctx context.Context, e event.Event) error {
	typed, ok := e.(E)
	if !ok {
		return fmt.Errorf("%w: handler %s expected %s, got %T", ErrPermanent, h.name, reflect.TypeFor[E](), e)
	}
	return h.fn(ctx, typed)
}

// NewHandler constructs a typed must-run Handler for a single event type E,
// deriving Kind from E's zero value and enforcing the same validation rules as
// Register[E]. It returns ErrNilHandler for a nil fn, ErrInvalidHandler for an
// empty name, and ErrInvalidEvent wrapped for an invalid event type.
func NewHandler[E event.Event](name string, fn func(context.Context, E) error, opts ...HandlerOption) (Handler, error) {
	if fn == nil {
		return nil, ErrNilHandler
	}
	if name == "" {
		return nil, ErrInvalidHandler
	}
	kind, err := validateEventType[E]()
	if err != nil {
		return nil, err
	}
	var cfg handlerConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	var h Handler = typedHandler[E]{name: name, kind: kind, fn: fn}
	if len(cfg.middleware) > 0 {
		h = Chain(h, cfg.middleware...)
	}
	return h, nil
}

// Bind registers event type E in ob's Registry and subscribes a typed Handler
// under name in one step, preventing missing registrations or value/pointer
// type mismatches. If ob.Subscribe fails, any newly added Registry entry is
// rolled back so ob's Registry is not left partially populated. It returns
// ErrInvalidHandler for a nil ob. See "Handlers".
func Bind[E event.Event](ob *Outbox, name string, fn func(context.Context, E) error, opts ...HandlerOption) error {
	if ob == nil {
		return ErrInvalidHandler
	}
	h, err := NewHandler(name, fn, opts...)
	if err != nil {
		return err
	}
	rollback, err := registerWithRollback[E](ob.registry)
	if err != nil {
		return err
	}
	if err := ob.Subscribe(h); err != nil {
		rollback()
		return err
	}
	return nil
}

// Delivery identifies one run of one event. Key is the same on every retry
// of that event; see "Handlers".
type Delivery struct {
	RecordID string
	// Index is the event's position in the record.
	Index int
	// Attempt counts the leases taken on the record, the first included.
	Attempt int
}

// Key returns RecordID and Index joined, stable across retries.
func (d Delivery) Key() string {
	return d.RecordID + "/" + strconv.Itoa(d.Index)
}

type deliveryKey struct{}

// running is one run of one event by Handle, carried in Handle's ctx.
type running struct {
	outbox   *Outbox
	lease    Lease
	delivery Delivery
	// progress is the record's progress once this event is done.
	progress int
	// active is true until Handle returns.
	active atomic.Bool
	// stored is set once a transaction that called MarkDone commits.
	stored atomic.Bool
}

// DeliveryFrom returns the Delivery of the event a Handler runs, from the ctx
// the Relay passes to Handle.
func DeliveryFrom(ctx context.Context) (Delivery, bool) {
	if ctx == nil {
		return Delivery{}, false
	}
	r, ok := ctx.Value(deliveryKey{}).(*running)
	if !ok {
		return Delivery{}, false
	}
	return r.delivery, true
}

// ContextWithDelivery returns ctx carrying d, for a unit test of a Handler
// that reads DeliveryFrom. MarkDone on it returns ErrNoDelivery: only the
// Relay runs a delivery.
func ContextWithDelivery(ctx context.Context, d Delivery) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, deliveryKey{}, &running{delivery: d})
}

type markKey struct{ run *running }

// MarkDone stores, in the transaction ctx is in, that the event Handle runs
// is done, so that transaction's writes take effect exactly once; see
// "Handlers".
func MarkDone(ctx context.Context) error {
	if ctx == nil {
		return ErrNoDelivery
	}
	r, ok := ctx.Value(deliveryKey{}).(*running)
	if !ok || !r.active.Load() {
		return ErrNoDelivery
	}
	marked, err := transaction.Value(ctx, markKey{r}, func() *atomic.Bool { return new(atomic.Bool) })
	if err != nil {
		return err
	}
	if marked.Load() {
		return nil
	}
	if err := r.outbox.store.Advance(ctx, r.lease, r.progress); err != nil {
		return err
	}
	marked.Store(true)
	return transaction.AfterCommit(ctx, func(context.Context) { r.stored.Store(true) })
}
