package message

import (
	"fmt"
	"reflect"
	"sync"

	"google.golang.org/protobuf/proto"
)

// PayloadResolver allocates an empty protobuf payload for a message kind.
//
// Broker and storage adapters use the returned message as the target for
// unmarshalling bytes into the protobuf DTO contract identified by Kind.
// Returning nil or a typed-nil protobuf message is a resolver configuration
// error reported as ErrNilPayloadFactory.
type PayloadResolver interface {
	Resolve(Kind) (proto.Message, error)
}

// PayloadResolverFunc adapts a function into a PayloadResolver.
type PayloadResolverFunc func(Kind) (proto.Message, error)

// Resolve calls f(kind). It returns ErrNilPayloadResolver when f is nil and
// ErrNilPayloadFactory when f returns a nil payload.
func (f PayloadResolverFunc) Resolve(kind Kind) (proto.Message, error) {
	if f == nil {
		return nil, ErrNilPayloadResolver
	}
	payload, err := f(kind)
	if err != nil {
		return nil, err
	}
	if isNilPayload(payload) {
		return nil, ErrNilPayloadFactory
	}
	return payload, nil
}

type payloadEntry struct {
	factory func() proto.Message
	typ     reflect.Type // optional concrete type recorded by Bind
}

// PayloadRegistry is an in-memory PayloadResolver that maps each Kind to a
// factory for its protobuf payload type. Construct it with NewPayloadRegistry;
// the zero value is not usable. Its methods are safe for concurrent use. See
// "Consuming".
type PayloadRegistry struct {
	mu        sync.RWMutex
	factories map[Kind]payloadEntry
}

// NewPayloadRegistry creates an empty payload registry.
func NewPayloadRegistry() *PayloadRegistry {
	return &PayloadRegistry{factories: make(map[Kind]payloadEntry)}
}

// Register associates kind with factory, which returns a new, empty protobuf
// target on every call. It returns ErrEmptyKind for an empty kind,
// ErrNilPayloadFactory for a nil factory, and ErrDuplicateKind wrapped when
// kind already has a factory, from Register or Bind.
func (r *PayloadRegistry) Register(kind Kind, factory func() proto.Message) error {
	if kind == "" {
		return ErrEmptyKind
	}
	if factory == nil {
		return ErrNilPayloadFactory
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, existed := r.factories[kind]; existed {
		return fmt.Errorf("%w: %s", ErrDuplicateKind, kind)
	}
	r.factories[kind] = payloadEntry{factory: factory}
	return nil
}

// registerTyped binds kind to typ and factory idempotently: re-registering the
// exact same Go type succeeds, while a conflicting Go type returns
// ErrDuplicateKind. The returned rollback function removes a newly inserted
// entry if a downstream Subscribe fails.
func (r *PayloadRegistry) registerTyped(kind Kind, typ reflect.Type, factory func() proto.Message) (func(), error) {
	if kind == "" {
		return nil, ErrEmptyKind
	}
	if factory == nil {
		return nil, ErrNilPayloadFactory
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	prev, existed := r.factories[kind]
	if existed {
		existingType := prev.typ
		if existingType == nil && prev.factory != nil {
			if sample := prev.factory(); !isNilPayload(sample) {
				existingType = reflect.TypeOf(sample)
			}
		}
		if existingType != nil && existingType != typ {
			return nil, fmt.Errorf("%w: %s already bound to %s, cannot bind %s", ErrDuplicateKind, kind, existingType, typ)
		}
		if existingType == typ {
			return func() {}, nil
		}
	}
	r.factories[kind] = payloadEntry{factory: factory, typ: typ}
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		cur, ok := r.factories[kind]
		if !ok || cur.typ != typ {
			return
		}
		if existed {
			r.factories[kind] = prev
			return
		}
		delete(r.factories, kind)
	}, nil
}

// Resolve returns a fresh protobuf target for kind. It returns ErrUnknownKind
// when kind is not registered and ErrNilPayloadFactory when the factory
// returns nil.
func (r *PayloadRegistry) Resolve(kind Kind) (proto.Message, error) {
	r.mu.RLock()
	entry, ok := r.factories[kind]
	r.mu.RUnlock()
	if !ok || entry.factory == nil {
		return nil, ErrUnknownKind
	}

	payload := entry.factory()
	if isNilPayload(payload) {
		return nil, ErrNilPayloadFactory
	}
	return payload, nil
}
