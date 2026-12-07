package outbox

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sync"

	"github.com/go-jimu/components/event"
)

// Registry maps each event Kind to the Go type that encodes and decodes it as
// JSON. See "Events". Its methods are safe for concurrent use.
type Registry struct {
	mu    sync.RWMutex
	kinds map[event.Kind]registration
}

type registration struct {
	typ    reflect.Type
	decode func([]byte) (event.Event, error)
}

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{kinds: make(map[event.Kind]registration)}
}

// Register adds event type T under the Kind its zero value reports. Calling
// Register again with the exact same Go type T is idempotent so multiple
// handlers may register via Subscribe[T] independently; registering a
// different Go type under the same Kind returns ErrDuplicateKind. It returns
// ErrInvalidEvent wrapped when the Kind is empty, the zero value cannot report
// it, or only *T has a Validate method. See "Events".
func Register[T event.Event](r *Registry) error {
	_, err := registerWithRollback[T](r)
	return err
}

func registerWithRollback[T event.Event](r *Registry) (func(), error) {
	if r == nil {
		return nil, ErrNilRegistry
	}
	kind, err := validateEventType[T]()
	if err != nil {
		return nil, err
	}
	typ := reflect.TypeFor[T]()

	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, found := r.kinds[kind]; found {
		if existing.typ == typ {
			return func() {}, nil
		}
		return nil, fmt.Errorf("%w: %s already bound to %s, cannot bind %s", ErrDuplicateKind, kind, existing.typ, typ)
	}
	r.kinds[kind] = registration{
		typ: typ,
		decode: func(payload []byte) (event.Event, error) {
			var e T
			if err := json.Unmarshal(payload, &e); err != nil {
				return nil, err
			}
			if err := validate(e); err != nil {
				return nil, err
			}
			return e, nil
		},
	}
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if cur, found := r.kinds[kind]; found && cur.typ == typ {
			delete(r.kinds, kind)
		}
	}, nil
}

func validateEventType[T event.Event]() (event.Kind, error) {
	kind, err := kindOf[T]()
	if err != nil {
		return "", err
	}
	if _, ok := any(new(T)).(validator); ok && !reflect.TypeFor[T]().Implements(reflect.TypeFor[validator]()) {
		return "", fmt.Errorf("%w: %s has Validate on its pointer only, so it would never run; give Validate a value receiver",
			ErrInvalidEvent, reflect.TypeFor[T]())
	}
	return kind, nil
}

func kindOf[T event.Event]() (kind event.Kind, err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("%w: zero %s cannot report its Kind", ErrInvalidEvent, reflect.TypeFor[T]())
		}
	}()
	var zero T
	kind = zero.Kind()
	if kind == "" {
		return "", fmt.Errorf("%w: %s has an empty Kind", ErrInvalidEvent, reflect.TypeFor[T]())
	}
	return kind, nil
}

// Registered reports whether kind is registered.
func (r *Registry) Registered(kind event.Kind) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, found := r.kinds[kind]
	return found
}

// Encode returns e in stored form. It returns ErrInvalidEvent wrapped for a
// nil e or one whose Validate fails, and ErrUnregisteredKind wrapped when e's
// Kind is not registered or was registered for another Go type.
func (r *Registry) Encode(e event.Event) (EncodedEvent, error) {
	if err := r.check(e); err != nil {
		return EncodedEvent{}, err
	}
	if err := validate(e); err != nil {
		return EncodedEvent{}, fmt.Errorf("outbox: encode %s: %w", e.Kind(), err)
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return EncodedEvent{}, fmt.Errorf("outbox: encode %s: %w", e.Kind(), err)
	}
	return EncodedEvent{Kind: e.Kind(), Payload: payload}, nil
}

// Decode returns the event e encodes. It returns ErrUnregisteredKind wrapped
// for an unknown Kind, the JSON error for a payload that does not decode, and
// ErrInvalidEvent wrapped for an event whose Validate fails.
func (r *Registry) Decode(e EncodedEvent) (event.Event, error) {
	r.mu.RLock()
	reg, found := r.kinds[e.Kind]
	r.mu.RUnlock()
	if !found {
		return nil, fmt.Errorf("%w: %s", ErrUnregisteredKind, e.Kind)
	}
	decoded, err := reg.decode(e.Payload)
	if err != nil {
		return nil, fmt.Errorf("outbox: decode %s: %w", e.Kind, err)
	}
	return decoded, nil
}

func (r *Registry) check(e event.Event) error {
	if e == nil {
		return fmt.Errorf("%w: nil event", ErrInvalidEvent)
	}
	r.mu.RLock()
	reg, found := r.kinds[e.Kind()]
	r.mu.RUnlock()
	if !found {
		return fmt.Errorf("%w: %s", ErrUnregisteredKind, e.Kind())
	}
	if got := reflect.TypeOf(e); got != reg.typ {
		return fmt.Errorf("%w: %s is registered for %s, not %s", ErrUnregisteredKind, e.Kind(), reg.typ, got)
	}
	return nil
}

type validator interface {
	Validate() error
}

func validate(e event.Event) (err error) {
	v, ok := e.(validator)
	if !ok {
		return nil
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: Validate panicked: %v", ErrInvalidEvent, p)
		}
	}()
	if err := v.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidEvent, err)
	}
	return nil
}
