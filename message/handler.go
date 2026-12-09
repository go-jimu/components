package message

import (
	"context"
	"fmt"
	"reflect"

	"google.golang.org/protobuf/proto"
)

// HandlerOption configures NewHandler and Bind.
type HandlerOption func(*handlerConfig)

type handlerConfig struct {
	kind       Kind
	kindSet    bool
	middleware []Middleware
}

// WithKind overrides the default protobuf full-name Kind derived via KindOf.
func WithKind(kind Kind) HandlerOption {
	return func(c *handlerConfig) {
		c.kind = kind
		c.kindSet = true
	}
}

// WithMiddleware wraps the typed message handler with middleware in
// declaration order.
func WithMiddleware(middleware ...Middleware) HandlerOption {
	return func(c *handlerConfig) {
		c.middleware = append(c.middleware, middleware...)
	}
}

type typedHandler[P proto.Message] struct {
	kind Kind
	fn   func(context.Context, Message, P) error
}

func (h typedHandler[P]) Listening() []Kind {
	return []Kind{h.kind}
}

func (h typedHandler[P]) Handle(ctx context.Context, msg Message) error {
	payload, ok := msg.Payload().(P)
	if !ok || isNilPayload(payload) {
		return fmt.Errorf("%w: message %s expected payload %s, got %T", ErrPermanent, msg.Kind(), reflect.TypeFor[P](), msg.Payload())
	}
	return h.fn(ctx, msg, payload)
}

func resolveTypedPayload[P proto.Message](cfg handlerConfig) (Kind, reflect.Type, func() proto.Message, error) {
	typ := reflect.TypeFor[P]()
	if typ.Kind() != reflect.Pointer || typ.Elem().Kind() != reflect.Struct {
		return "", nil, nil, fmt.Errorf("%w: got %v", ErrInvalidPayloadType, typ)
	}
	elem := typ.Elem()
	factory := func() proto.Message {
		return reflect.New(elem).Interface().(proto.Message)
	}
	kind := cfg.kind
	if !cfg.kindSet {
		kind = KindOf(factory())
	}
	if kind == "" {
		return "", nil, nil, ErrEmptyKind
	}
	return kind, typ, factory, nil
}

// NewHandler constructs a typed Handler for a single protobuf pointer type P
// (such as *userv1.UserRegisteredV1). It derives Kind via KindOf unless
// overridden by WithKind, and returns ErrPermanent if a delivered payload has
// an unexpected Go type. For multi-kind message handlers, implement Handler
// directly.
func NewHandler[P proto.Message](fn func(context.Context, Message, P) error, opts ...HandlerOption) (Handler, error) {
	if fn == nil {
		return nil, ErrNilHandler
	}
	var cfg handlerConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	kind, _, _, err := resolveTypedPayload[P](cfg)
	if err != nil {
		return nil, err
	}
	var h Handler = typedHandler[P]{kind: kind, fn: fn}
	if len(cfg.middleware) > 0 {
		h = Chain(h, cfg.middleware...)
	}
	return h, nil
}

// Bind registers P's payload factory in registry and subscribes a typed
// Handler to subscriber in one step. Re-binding the exact same Kind and Go
// type P is idempotent so multiple message handlers may subscribe to the same
// message; binding a different Go type under the same Kind returns
// ErrDuplicateKind.
func Bind[P proto.Message](
	registry *PayloadRegistry,
	subscriber Subscriber,
	fn func(context.Context, Message, P) error,
	opts ...HandlerOption,
) error {
	if registry == nil {
		return ErrNilRegistry
	}
	if subscriber == nil {
		return ErrNilSubscriber
	}
	if fn == nil {
		return ErrNilHandler
	}
	var cfg handlerConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	kind, typ, factory, err := resolveTypedPayload[P](cfg)
	if err != nil {
		return err
	}
	rollback, err := registry.registerTyped(kind, typ, factory)
	if err != nil {
		return err
	}
	var h Handler = typedHandler[P]{kind: kind, fn: fn}
	if len(cfg.middleware) > 0 {
		h = Chain(h, cfg.middleware...)
	}
	if err := subscriber.Subscribe(h); err != nil {
		rollback()
		return err
	}
	return nil
}
