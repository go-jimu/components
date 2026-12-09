// Package task defines provider-neutral background task contracts: Task
// envelopes, task handlers and routing, enqueue policy, periodic schedules,
// and middleware. A provider adapter, such as
// github.com/go-jimu/contrib/task/asynq, maps them onto a concrete system and
// owns storage, acknowledgement, retry, dead-letter, and locking behavior.
// Runtime lifecycle belongs to github.com/go-jimu/components/lifecycle.
//
// Application code imports only this package: it builds Task values, enqueues
// them through an Enqueuer, and registers Handler values. Runtime composition
// alone imports the adapter and its SDK.
//
// Read by task:
//   - Writing a task handler: "Handling", "Middleware".
//   - Enqueueing a task: "Creating and enqueueing tasks", "Task ID".
//   - Defining a periodic task: "Periodic tasks".
//   - Writing a provider adapter: "Provider adapters".
//
// # Vocabulary
//
// Kind is the semantic contract that routes a task to its task handler and
// names its payload schema; providers map it to their own topics, streams, or
// keys.
// Queue is an optional provider-facing lane name. The payload schema is Kind
// plus the registered Go payload type; PayloadCodec (JSON, protobuf, YAML,
// TOML) is only the byte encoding. ID is a caller-assigned identity for one
// unit of work. ExecutionInfo carries provider worker metadata for the current
// attempt through context; payloads carry only business data.
//
// # Handling
//
// A Router holds at most one Handler per Kind. Choose how to write a task
// handler:
//
//   - Single-payload typed task handlers: prefer Bind[T] (one-step schema
//     registration + task handler registration) or NewHandler[T], which
//     decode into *T automatically and reject malformed bytes with
//     ErrPermanent.
//   - Raw Task handlers or multi-dependency structs: implement Handler (Kind
//     plus Handle) directly, or use NewRawHandler for a closure.
//
// Handle reports the outcome:
//
//   - nil: the task is done.
//   - an error: the attempt failed and the provider retries it within the
//     task's retry budget (WithMaxRetry or the provider default), then keeps
//     or discards it as the provider documents.
//   - an error wrapping ErrPermanent (aliased to retry.ErrPermanent), for
//     example fmt.Errorf("%w: account closed", task.ErrPermanent): the failure
//     is permanent and the provider stops retrying at once. DecodeJSON,
//     DecodeProto, DecodePayload, DecodePayloadWithCodec, and SchemaRegistry
//     Decode methods already wrap codec errors, and a missing or unknown
//     codec, with ErrPermanent.
//
// A provider may deliver a task more than once and run Handle concurrently, so
// make task handlers idempotent and safe for concurrent use.
//
// # Middleware
//
// Middleware wraps a HandleFunc; Chain wraps a Handler (keeping its Kind), and
// ChainFunc wraps a bare HandleFunc. Built-in middleware includes Recover
// (turns a panic into ErrPanic), Logging, Observing (observe.Observer), and
// Propagating (observe.Propagator). Place Logging and Observing outside
// Recover so recovered panics are logged and observed as OutcomePanic:
//
//	router.Register(task.Chain(handler,
//		task.Propagating(prop),
//		task.Observing(obs),
//		task.Logging(logger),
//		task.Recover()))
//
// # Creating and enqueueing tasks
//
// Create the envelope at the application boundary. New takes raw bytes,
// NewJSON and NewProto encode one format, NewEncoded takes any registered
// codec, and SchemaRegistry derives the Definition from the payload's Go type.
// Task metadata (WithID, WithHeader, WithTrace) is passed as Option values.
// Runtime composition wraps the provider's Enqueuer once with
// PropagatingEnqueuer(enq, propagator), so every task carries the trace of its
// Enqueue ctx without each enqueue site passing WithTrace; a header the task
// already carries wins.
//
// Enqueue policy is EnqueueOption values passed to Enqueuer.Enqueue. Validate
// policies originating from configuration or input before Enqueue:
//
//	if err := task.NewEnqueueOptions(opts...).Validate(); err != nil {
//		return err // matches ErrInvalidEnqueueOption
//	}
//	err := enqueuer.Enqueue(ctx, t, opts...)
//
// # Task ID
//
// WithID names one unit of work ("welcome-email:user-1"). Enqueue returns an
// error matching ErrDuplicate when an ID is still retained or when
// WithUnique(ttl) suppresses a content duplicate.
//
// # Periodic tasks
//
// A Periodic enqueues the same static envelope with the same policy on every
// schedule fire:
//
//   - Timing is relative: use WithDelay and WithTimeout. NewPeriodic rejects
//     WithProcessAt and WithDeadline with ErrInvalidPeriodicPolicy.
//   - The task has no ID: NewPeriodic returns ErrPeriodicID when Task.ID() is
//     set; use WithUnique to suppress overlapping fires.
//
// Periodic.Name is the registration key within one PeriodicRegistrar.
//
// # Provider adapters
//
// An adapter implements Enqueuer, Registrar (usually by wrapping a Router),
// one of lifecycle.Service (with lifecycle.Exiter when its server can stop on
// its own) or lifecycle.Runner, and optionally PeriodicRegistrar. Its
// worker stores ExecutionInfo in the task handler's ctx with
// ContextWithExecutionInfo. task/README.md holds the adapter checklist.
package task
