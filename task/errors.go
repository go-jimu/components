package task

import (
	"errors"

	"github.com/go-jimu/components/retry"
)

// Errors returned by this package and by provider adapters. Compare them with
// errors.Is: functions may wrap them with more context.
var (
	// ErrEmptyKind means a Definition, Handler, or Task has an empty Kind.
	ErrEmptyKind = errors.New("task: kind is empty")
	// ErrNilHandler means a nil Handler or HandleFunc was registered or called.
	ErrNilHandler = errors.New("task: handler is nil")
	// ErrUnhandledKind means Router.Handle found no task handler for the task
	// kind.
	ErrUnhandledKind = errors.New("task: kind is unhandled")
	// ErrDuplicateHandler means a Router already has a task handler for the
	// kind.
	ErrDuplicateHandler = errors.New("task: handler is already registered")
	// ErrDuplicateKind means a SchemaRegistry already maps the task kind to a
	// different payload Go type.
	ErrDuplicateKind = errors.New("task: kind is already registered for another payload type")
	// ErrDuplicatePayloadType means a SchemaRegistry already maps the payload
	// Go type to another task kind.
	ErrDuplicatePayloadType = errors.New("task: payload type is already registered")
	// ErrUnknownKind means a SchemaRegistry has no schema for the task kind.
	ErrUnknownKind = errors.New("task: kind is unknown")
	// ErrUnknownPayloadType means a SchemaRegistry has no task kind for the
	// payload's Go type.
	ErrUnknownPayloadType = errors.New("task: payload type is unknown")
	// ErrEmptyPayloadCodec means no codec name was given, or the task records
	// none: raw tasks from New need WithPayloadCodec before DecodePayload.
	ErrEmptyPayloadCodec = errors.New("task: payload codec is empty")
	// ErrUnknownPayloadCodec means the codec name is not registered.
	ErrUnknownPayloadCodec = errors.New("task: payload codec is unknown")
	// ErrNilPayload means a SchemaRegistry received a nil payload.
	ErrNilPayload = errors.New("task: payload is nil")
	// ErrNilDecodeTarget means a decode function received a nil target.
	ErrNilDecodeTarget = errors.New("task: decode target is nil")
	// ErrNilPayloadFactory means a payload factory or resolver is nil or
	// returned nil.
	ErrNilPayloadFactory = errors.New("task: payload factory is nil or returned nil")
	// ErrInvalidPayloadFactory means a payload factory returned a non-pointer
	// or a generic type parameter was invalid.
	ErrInvalidPayloadFactory = errors.New("task: payload factory returned invalid payload")
	// ErrNilPayloadResolver means a nil PayloadResolverFunc was called.
	ErrNilPayloadResolver = errors.New("task: payload resolver is nil")
	// ErrNilRegistry means RegisterSchema or Bind received a nil
	// SchemaRegistry.
	ErrNilRegistry = errors.New("task: schema registry is nil")
	// ErrNilRegistrar means Bind received a nil Registrar.
	ErrNilRegistrar = errors.New("task: registrar is nil")
	// ErrInvalidPayloadType means a generic payload type argument T is a
	// pointer or interface rather than a concrete value type.
	ErrInvalidPayloadType = errors.New("task: payload type must be a non-pointer concrete type")
	// ErrPanic is wrapped by the error Recover returns for a panic.
	ErrPanic = errors.New("task: handler panicked")
	// ErrInvalidEnqueueOption means EnqueueOptions.Validate rejected the
	// policy.
	ErrInvalidEnqueueOption = errors.New("task: enqueue option is invalid")
	// ErrEmptySchedule means a schedule has no cron spec, a non-positive
	// interval, or no kind.
	ErrEmptySchedule = errors.New("task: schedule is empty")
	// ErrInvalidSchedule means a cron spec does not have five fields.
	ErrInvalidSchedule = errors.New("task: schedule is invalid")
	// ErrInvalidScheduleLocation means WithLocation named an unknown IANA
	// time zone.
	ErrInvalidScheduleLocation = errors.New("task: schedule location is invalid")
	// ErrInvalidScheduleOption means an option does not apply to the
	// schedule kind, such as WithLocation on IntervalSchedule.
	ErrInvalidScheduleOption = errors.New("task: schedule option is invalid")
	// ErrEmptyPeriodicName means a Periodic has an empty name.
	ErrEmptyPeriodicName = errors.New("task: periodic name is empty")
	// ErrInvalidPeriodicPolicy means a Periodic uses an absolute time,
	// WithProcessAt or WithDeadline, that cannot hold on every fire.
	ErrInvalidPeriodicPolicy = errors.New("task: periodic enqueue policy is invalid")
	// ErrDuplicatePeriodic means a registrar already has a periodic task with
	// the same name.
	ErrDuplicatePeriodic = errors.New("task: periodic is already registered")
	// ErrPeriodicID means a Periodic's task sets an ID; periodic tasks use
	// WithUnique instead.
	ErrPeriodicID = errors.New("task: periodic must not set a task ID")

	// ErrDuplicate reports that the provider already holds the work: a task
	// with the same ID is still retained, or WithUnique suppressed a duplicate
	// of the task's content. See "Task ID".
	ErrDuplicate = errors.New("task: duplicate task already exists")

	// ErrPermanent marks a task handler failure as permanent: the provider
	// stops retrying a task whose Handle error wraps it. It aliases
	// retry.ErrPermanent so permanent error classification works uniformly
	// across components. See "Handling".
	ErrPermanent = retry.ErrPermanent
)
