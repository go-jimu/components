package task

import (
	"context"
	"fmt"
	"reflect"
)

// HandlerOption configures NewHandler and Bind.
type HandlerOption func(*handlerConfig)

type handlerConfig struct {
	codec      string
	codecSet   bool
	middleware []Middleware
}

// WithDecodeCodec forces a specific codec name when decoding payloads inside a
// typed Handler instead of reading t.PayloadCodec(). NewHandler validates the codec
// name at construction and returns ErrEmptyPayloadCodec or
// ErrUnknownPayloadCodec when invalid.
func WithDecodeCodec(codecName string) HandlerOption {
	return func(c *handlerConfig) {
		c.codec = normalizePayloadCodec(codecName)
		c.codecSet = true
	}
}

// WithMiddleware wraps the typed task handler with middleware in declaration
// order.
func WithMiddleware(middleware ...Middleware) HandlerOption {
	return func(c *handlerConfig) {
		c.middleware = append(c.middleware, middleware...)
	}
}

func validateConcretePayloadType[T any]() error {
	typ := reflect.TypeFor[T]()
	if typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Interface {
		return fmt.Errorf("%w: got %v", ErrInvalidPayloadType, typ)
	}
	return nil
}

// RegisterSchema registers concrete value type T (such as WelcomeEmail or a
// generated protobuf struct) in r under def without writing a manual factory
// closure. Re-registering the same kind and Go type is idempotent; binding a
// different Go type to an already-registered kind returns ErrDuplicateKind.
func RegisterSchema[T any](r *SchemaRegistry, def Definition) error {
	if r == nil {
		return ErrNilRegistry
	}
	if err := validateConcretePayloadType[T](); err != nil {
		return err
	}
	_, err := r.registerTyped(def, reflect.TypeFor[T](), func() any { return new(T) })
	return err
}

type typedHandler[T any] struct {
	kind  Kind
	codec string
	fn    func(context.Context, Task, *T) error
}

func (h typedHandler[T]) Kind() Kind {
	return h.kind
}

func (h typedHandler[T]) Handle(ctx context.Context, t Task) error {
	payload := new(T)
	codec := h.codec
	if codec == "" {
		codec = t.PayloadCodec()
	}
	if err := DecodePayloadWithCodec(t, codec, payload); err != nil {
		return err
	}
	return h.fn(ctx, t, payload)
}

// NewHandler constructs a typed Handler for kind that decodes each Task
// payload into *T before invoking fn. T must be a non-pointer concrete type
// (such as WelcomeEmail or testdata.TestModel). When WithDecodeCodec is omitted,
// Handle uses t.PayloadCodec() and returns ErrEmptyPayloadCodec if none was
// recorded on the task. Codec unmarshal errors wrap ErrPermanent
// automatically. For raw Task access, use NewRawHandler or implement Handler
// directly.
func NewHandler[T any](kind Kind, fn func(context.Context, Task, *T) error, opts ...HandlerOption) (Handler, error) {
	if kind == "" {
		return nil, ErrEmptyKind
	}
	if fn == nil {
		return nil, ErrNilHandler
	}
	if err := validateConcretePayloadType[T](); err != nil {
		return nil, err
	}
	var cfg handlerConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.codecSet {
		codec, err := lookupPayloadCodec(cfg.codec)
		if err != nil {
			return nil, err
		}
		cfg.codec = codec.Name()
	}
	var h Handler = typedHandler[T]{kind: kind, codec: cfg.codec, fn: fn}
	if len(cfg.middleware) > 0 {
		h = Chain(h, cfg.middleware...)
	}
	return h, nil
}

// Bind registers schema T for def in registry and registers the typed Handler
// on registrar in one step. If registrar rejects the task handler, any newly
// added schema registration is rolled back so registry is not left partially
// populated.
func Bind[T any](
	registry *SchemaRegistry,
	registrar Registrar,
	def Definition,
	fn func(context.Context, Task, *T) error,
	opts ...HandlerOption,
) error {
	if registry == nil {
		return ErrNilRegistry
	}
	if registrar == nil {
		return ErrNilRegistrar
	}
	h, err := NewHandler(def.Kind, fn, opts...)
	if err != nil {
		return err
	}
	rollback, err := registry.registerTyped(def, reflect.TypeFor[T](), func() any { return new(T) })
	if err != nil {
		return err
	}
	if err := registrar.Register(h); err != nil {
		rollback()
		return err
	}
	return nil
}
