// Package observe defines zero-SDK-dependency contracts for cross-boundary
// context propagation, semantic observation hooks, and canonical attribute
// names shared across go-jimu components and adapters.
//
// Components and provider adapters import only this package (pure Go standard
// library). Application runtime composition bridges Propagator and Observer to
// concrete backends such as OpenTelemetry Tracing and Metrics.
//
// Read by task:
//   - Propagating trace context across async boundaries: "Propagation".
//   - Recording spans, metrics, or alerts from components: "Observation".
//   - Aligning log and metric field names: "Attributes".
//
// # Propagation
//
// Carrier is a flat string map carrying metadata such as W3C traceparent and
// tracestate across transactions, outbox rows, broker headers, and task
// headers. Its Get, Set, and Keys methods match OpenTelemetry's TextMapCarrier
// structurally without importing any telemetry SDK.
//
// Propagator injects metadata from a caller ctx into a Carrier when leaving a
// boundary and extracts it onto a worker ctx when resuming work.
//
// # Observation
//
// Observer has one hook, Start(ctx, op) -> (ctx, end): a tracer derives a span
// ctx and ends the span in end, and a metrics backend counts outcomes and
// records durations. Logs explain what happened; Observer feeds metrics,
// traces, and alerts.
//
// Components fill these Operation fields, named by the Component* and
// Action* constants, and leave the others empty. Role is RoleInternal unless
// the table says otherwise:
//
//	Component      Action    Role      Kind  Key  ID          Handler   Queue  Scope  Attempt
//	event.inmem    dispatch            yes   yes
//	event.inmem    handle              yes   yes              handler
//	event.outbox   handle    consumer  yes        record ID   handler                 yes
//	event.outbox   advance             yes        record ID   handler                 yes
//	event.outbox   retry               yes        record ID   handler                 yes
//	event.outbox   fail                yes        record ID   handler                 yes
//	event.outbox   complete                       record ID   handler                 yes
//	event.outbox   release                        record ID   handler                 yes
//	message        handle    consumer  yes   yes  message ID
//	message.inbox  handle                         message ID  consumer
//	task           handle    consumer  yes        task ID               yes           yes
//	idempotency    execute                   yes                               yes
//
// event.outbox handle is a consumer because the Relay runs records that
// another request committed, on the trace it propagated. Its store updates,
// advance, retry, fail, complete, and release, are observed only when they
// find the lease lost (OutcomeLeaseLost); other store errors are logged.
// event.inmem runs its best-effort event handlers in the dispatching process,
// and message.inbox runs inside the message handle span. No component observes
// the producer side: a broker or task client adapter, such as an
// OpenTelemetry-instrumented client, records the publish.
//
// A failure is OutcomeRetried only where the component knows a retry
// follows: event/outbox, which schedules its own retries, and task, whose
// provider reports the attempt and retry limit. message cannot see the
// broker's redelivery policy, so a failure it observes is OutcomeError
// whether or not the broker redelivers. Result.Final marks a failure the
// component knows ends the work; for message that is only a permanent
// failure or a panic, so a broker's dead-letter metrics cover the rest.
//
// # Attributes
//
// The Attr* constants are the single source of truth for snake_case attribute
// names shared between structured logs (github.com/go-jimu/components/logging)
// and metrics/tracing adapters. Names carry their domain, such as event_kind
// and message_kind, so attributes of nested work never collide in one log
// line. Operation.AttrKeys maps the fields whose name depends on the
// component:
//
//	Component                  Kind          Key              ID          Handler
//	event.inmem, event.outbox  event_kind    event_key        record_id   event_handler
//	message, message.inbox     message_kind  message_key      message_id  consumer
//	task                       task_kind     key              task_id     handler
//	idempotency                kind          idempotency_key  id          handler
//	any other                  kind          key              id          handler
//
// The other fields always map to AttrComponent, AttrOperation (Action),
// AttrQueue, AttrScope, and AttrAttempt. An Observer adapter names attributes
// with AttrKeys and these constants, and maps Role to its span kind, so it
// hardcodes no component.
package observe
