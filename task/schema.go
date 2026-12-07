package task

import (
	"fmt"
	"reflect"
	"sync"
)

// PayloadResolver allocates an empty payload target for a task kind.
type PayloadResolver interface {
	Resolve(Kind) (any, error)
}

// PayloadResolverFunc adapts a function into a PayloadResolver.
type PayloadResolverFunc func(Kind) (any, error)

// Resolve calls f(kind).
func (f PayloadResolverFunc) Resolve(kind Kind) (any, error) {
	if f == nil {
		return nil, ErrNilPayloadResolver
	}
	payload, err := f(kind)
	if err != nil {
		return nil, err
	}
	if err := validatePayloadTarget(payload); err != nil {
		return nil, err
	}
	return payload, nil
}

type schemaEntry struct {
	def         Definition
	factory     func() any
	payloadType reflect.Type
}

// SchemaRegistry maps each Kind to its Go payload type: New finds the
// Definition for a payload, and Decode allocates the payload for a task. Its
// methods are safe for concurrent use.
type SchemaRegistry struct {
	mu           sync.RWMutex
	byKind       map[Kind]schemaEntry
	byPayloadTyp map[reflect.Type]Definition
}

// NewSchemaRegistry creates an empty schema registry.
func NewSchemaRegistry() *SchemaRegistry {
	return &SchemaRegistry{
		byKind:       make(map[Kind]schemaEntry),
		byPayloadTyp: make(map[reflect.Type]Definition),
	}
}

// Register associates a task definition with a factory that returns a new
// pointer to its payload type, such as func() any { return &WelcomeEmail{} }.
// Registering a task kind again replaces its schema. It returns ErrEmptyKind,
// ErrNilPayloadFactory, ErrInvalidPayloadFactory for a non-pointer, or
// ErrDuplicatePayloadType when the payload type is registered under another
// task kind.
func (r *SchemaRegistry) Register(def Definition, factory func() any) error {
	if def.Kind == "" {
		return ErrEmptyKind
	}
	if factory == nil {
		return ErrNilPayloadFactory
	}

	payload := factory()
	if err := validatePayloadTarget(payload); err != nil {
		return err
	}
	payloadType, err := payloadSchemaType(payload)
	if err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if existing, ok := r.byPayloadTyp[payloadType]; ok && existing.Kind != def.Kind {
		return ErrDuplicatePayloadType
	}
	if existing, ok := r.byKind[def.Kind]; ok {
		delete(r.byPayloadTyp, existing.payloadType)
	}
	r.byKind[def.Kind] = schemaEntry{
		def:         def,
		factory:     factory,
		payloadType: payloadType,
	}
	r.byPayloadTyp[payloadType] = def
	return nil
}

// registerTyped registers def for concrete payload Go type typ without
// silently overwriting a different Go type already bound to def.Kind.
// Re-registering the exact same kind and Go type is idempotent. The returned
// rollback function restores the prior entry when a caller (such as Bind)
// needs to undo a newly added schema after a downstream registration failure.
func (r *SchemaRegistry) registerTyped(def Definition, typ reflect.Type, factory func() any) (func(), error) {
	if def.Kind == "" {
		return nil, ErrEmptyKind
	}
	if factory == nil {
		return nil, ErrNilPayloadFactory
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if existing, ok := r.byPayloadTyp[typ]; ok && existing.Kind != def.Kind {
		return nil, ErrDuplicatePayloadType
	}
	prev, existed := r.byKind[def.Kind]
	if existed {
		if prev.payloadType != typ {
			return nil, fmt.Errorf("%w: %s already bound to %s, cannot bind %s", ErrDuplicateKind, def.Kind, prev.payloadType, typ)
		}
		if prev.def == def {
			return func() {}, nil
		}
	}

	r.byKind[def.Kind] = schemaEntry{
		def:         def,
		factory:     factory,
		payloadType: typ,
	}
	r.byPayloadTyp[typ] = def

	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		cur, ok := r.byKind[def.Kind]
		if !ok || cur.payloadType != typ {
			return
		}
		if existed {
			r.byKind[def.Kind] = prev
			r.byPayloadTyp[typ] = prev.def
			return
		}
		delete(r.byKind, def.Kind)
		if mapped, ok := r.byPayloadTyp[typ]; ok && mapped.Kind == def.Kind {
			delete(r.byPayloadTyp, typ)
		}
	}, nil
}

// Resolve returns a fresh payload target for kind, or ErrUnknownKind.
func (r *SchemaRegistry) Resolve(kind Kind) (any, error) {
	r.mu.RLock()
	entry, ok := r.byKind[kind]
	r.mu.RUnlock()
	if !ok {
		return nil, ErrUnknownKind
	}

	payload := entry.factory()
	if err := validatePayloadTarget(payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// DefinitionOf returns the task definition registered for payload's Go type,
// a pointer or not. It returns ErrNilPayload or ErrUnknownPayloadType.
func (r *SchemaRegistry) DefinitionOf(payload any) (Definition, error) {
	payloadType, err := payloadValueType(payload)
	if err != nil {
		return Definition{}, err
	}

	r.mu.RLock()
	def, ok := r.byPayloadTyp[payloadType]
	r.mu.RUnlock()
	if !ok {
		return Definition{}, ErrUnknownPayloadType
	}
	return def, nil
}

// New creates an encoded task using the definition registered for payload.
func (r *SchemaRegistry) New(codecName string, payload any, opts ...Option) (Task, error) {
	def, err := r.DefinitionOf(payload)
	if err != nil {
		return Task{}, err
	}
	return NewEncoded(def, codecName, payload, opts...)
}

// NewJSON creates a JSON task using the definition registered for payload.
func (r *SchemaRegistry) NewJSON(payload any, opts ...Option) (Task, error) {
	return r.New(JSONCodec, payload, opts...)
}

// NewProto creates a protobuf task using the definition registered for
// payload.
func (r *SchemaRegistry) NewProto(payload any, opts ...Option) (Task, error) {
	return r.New(ProtoCodec, payload, opts...)
}

// Decode resolves t.Kind() and decodes the payload into a fresh value from its
// factory, returned as that pointer, such as *WelcomeEmail. It returns
// ErrUnknownKind for an unregistered kind and the DecodePayload errors.
func (r *SchemaRegistry) Decode(t Task) (any, error) {
	return r.DecodeWithCodec(t, t.PayloadCodec())
}

// DecodeWithCodec is Decode with codecName in place of t.PayloadCodec().
func (r *SchemaRegistry) DecodeWithCodec(t Task, codecName string) (any, error) {
	payload, err := r.Resolve(t.Kind())
	if err != nil {
		return nil, err
	}
	if err := DecodePayloadWithCodec(t, codecName, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// DecodeJSON resolves t.Kind() and decodes a JSON task payload into that
// schema.
func (r *SchemaRegistry) DecodeJSON(t Task) (any, error) {
	return r.DecodeWithCodec(t, JSONCodec)
}

// DecodeProto resolves t.Kind() and decodes a protobuf task payload into that
// schema.
func (r *SchemaRegistry) DecodeProto(t Task) (any, error) {
	return r.DecodeWithCodec(t, ProtoCodec)
}

func validatePayloadTarget(payload any) error {
	if isNil(payload) {
		return ErrNilPayloadFactory
	}
	if reflect.TypeOf(payload).Kind() != reflect.Pointer {
		return ErrInvalidPayloadFactory
	}
	return nil
}

func payloadSchemaType(payload any) (reflect.Type, error) {
	if err := validatePayloadTarget(payload); err != nil {
		return nil, err
	}
	return reflect.TypeOf(payload).Elem(), nil
}

func payloadValueType(payload any) (reflect.Type, error) {
	if isNil(payload) {
		return nil, ErrNilPayload
	}
	payloadType := reflect.TypeOf(payload)
	if payloadType.Kind() == reflect.Pointer {
		payloadType = payloadType.Elem()
	}
	return payloadType, nil
}

func isNil(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	default:
		return false
	}
}
