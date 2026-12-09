package message

import (
	"errors"

	"github.com/go-jimu/components/retry"
)

var (
	// ErrEmptyKind means a Kind is empty: passed to New or
	// PayloadRegistry.Register, or returned by Handler.Listening.
	ErrEmptyKind = errors.New("message: kind is empty")
	// ErrNilPayload means New received a nil or typed-nil payload.
	ErrNilPayload = errors.New("message: payload is nil")
	// ErrEmptyID means WithID was given an empty ID. Omit WithID to have New
	// generate one.
	ErrEmptyID = errors.New("message: id is empty")
	// ErrNilHandler means Subscribe or NewHandler received a nil message
	// handler.
	ErrNilHandler = errors.New("message: handler is nil")
	// ErrNoListening means a message handler's Listening returned no kinds.
	ErrNoListening = errors.New("message: handler listens to no kinds")
	// ErrUnhandledKind means Router.Handle found no message handler for the
	// message kind. Providers treat it as a message-level failure.
	ErrUnhandledKind = errors.New("message: kind is unhandled")
	// ErrUnknownKind means PayloadRegistry.Resolve has no factory for the
	// kind. See "Consuming".
	ErrUnknownKind = errors.New("message: unknown kind")
	// ErrDuplicateKind means PayloadRegistry.Register got a Kind that already
	// has a factory, or Bind a different payload Go type for a registered
	// Kind.
	ErrDuplicateKind = errors.New("message: kind is already registered")
	// ErrInvalidPayloadType means a generic type argument P is not a concrete
	// pointer to a protobuf struct.
	ErrInvalidPayloadType = errors.New("message: payload type must be a pointer to a protobuf struct")
	// ErrNilRegistry means Bind received a nil PayloadRegistry.
	ErrNilRegistry = errors.New("message: payload registry is nil")
	// ErrNilSubscriber means Bind received a nil Subscriber.
	ErrNilSubscriber = errors.New("message: subscriber is nil")
	// ErrPermanent marks a Handle error that retrying cannot fix, such as a
	// payload that breaks its published contract. It aliases
	// retry.ErrPermanent so permanent error classification works uniformly
	// across components. See "Failures".
	ErrPermanent = retry.ErrPermanent

	// ErrNilPayloadResolver means PayloadResolverFunc.Resolve was called on a
	// nil function.
	ErrNilPayloadResolver = errors.New("message: payload resolver is nil")
	// ErrNilPayloadFactory means a payload factory is missing or returned no
	// target to decode into.
	ErrNilPayloadFactory = errors.New("message: payload factory is nil")
)
