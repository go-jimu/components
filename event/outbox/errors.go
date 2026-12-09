package outbox

import (
	"errors"

	"github.com/go-jimu/components/lifecycle"
	"github.com/go-jimu/components/retry"
)

// Errors returned by this package. Compare with errors.Is.
var (
	// ErrPermanent marks a must-run event handler error that retrying cannot
	// fix, as in fmt.Errorf("%w: account closed", outbox.ErrPermanent). It
	// aliases retry.ErrPermanent so permanent error classification works
	// uniformly across components. See "Failures".
	ErrPermanent = retry.ErrPermanent

	// ErrLeaseLost means a Store refused a record update under a lease that
	// no longer holds. See "Leases".
	ErrLeaseLost = errors.New("outbox: record lease lost")

	// ErrNoDelivery means MarkDone got a ctx that does not come from a Handle
	// that is running. See "Must-run event handlers".
	ErrNoDelivery = errors.New("outbox: ctx carries no running delivery")

	// ErrRecordNotFound means a Store has no record with that ID in a state
	// the call applies to, such as Skip of a record whose Progress is not the
	// given index.
	ErrRecordNotFound = errors.New("outbox: record not found")

	// ErrUnregisteredKind means an event's Kind, or its Go type for that Kind,
	// is not in the Registry. See "Events".
	ErrUnregisteredKind = errors.New("outbox: event kind is not registered")

	// ErrInvalidEvent means an event is nil, its type reports an empty Kind
	// or has Validate on its pointer only, or its Validate failed. See
	// "Events".
	ErrInvalidEvent = errors.New("outbox: event is invalid")

	// ErrDispatchAfterFlush means DispatchAll ran in a transaction whose
	// records are already written. See "Dispatch".
	ErrDispatchAfterFlush = errors.New("outbox: events dispatched after the transaction's records were written")

	// ErrDuplicateKind means Register was called for a Kind already bound to a
	// different Go type.
	ErrDuplicateKind = errors.New("outbox: event kind is already registered for another type")

	// ErrNilHandler means Subscribe got a nil Handler, or NewHandler or Bind
	// a nil callback.
	ErrNilHandler = errors.New("outbox: handler is nil")

	// ErrInvalidHandler means a Handler has an empty Name or no Listening
	// kinds, or Bind got a nil Outbox.
	ErrInvalidHandler = errors.New("outbox: handler is invalid")

	// ErrDuplicateHandler means Subscribe got a second Handler with the same
	// Name.
	ErrDuplicateHandler = errors.New("outbox: handler name is already subscribed")

	// ErrNilStore means New was given a nil Store.
	ErrNilStore = errors.New("outbox: store is nil")

	// ErrNilRegistry means New was given a nil Registry.
	ErrNilRegistry = errors.New("outbox: registry is nil")

	// ErrAlreadyRunning means Run was called while another Run of the same
	// Outbox is active. It aliases lifecycle.ErrAlreadyRunning.
	ErrAlreadyRunning = lifecycle.ErrAlreadyRunning
)
