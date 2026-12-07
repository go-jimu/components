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
// Observer provides a single Start(ctx, op) -> (ctx, end) hook so both tracing
// (which derives a child span ctx and ends the span on finish) and metrics
// (which counts outcomes and records durations) plug into every component
// uniformly. Logs explain what happened; Observer feeds metrics, traces, and
// alerts.
//
// Components fill these Operation fields; an empty cell is left empty:
//
//	Component      Action    Kind  Key  ID                Handler   Queue  Scope  Attempt
//	event.inmem    dispatch  yes   yes
//	event.inmem    handle    yes   yes                    handler
//	event.outbox   handle    yes        record ID         handler                 yes
//	event.outbox   complete             record ID         handler                 yes
//	event.outbox   release              record ID         handler                 yes
//	message        handle    yes   yes  message ID
//	message.inbox  handle               message ID        consumer
//	task           handle    yes        task ID                     yes           yes
//	idempotency    execute         yes                                     yes
//
// A failure is OutcomeRetried only where the component knows a retry
// follows: event/outbox, which schedules its own retries, and task, whose
// provider reports the attempt and retry limit. message cannot see the
// broker's redelivery policy, so a failure it observes is OutcomeError
// whether or not the broker redelivers. Result.Final marks a failure the
// component knows ends the work; for message that is only a permanent
// failure or a panic, so a broker's dead-letter metrics cover the rest.
//
// MultiObserver composes several observers, such as one for tracing and one
// for metrics. NewPropagator and MultiPropagator do the same for propagation.
//
// # Attributes
//
// The Attr* constants are the single source of truth for snake_case attribute
// names shared between structured logs (github.com/go-jimu/components/logging)
// and metrics/tracing adapters.
package observe
