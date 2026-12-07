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
// # Attributes
//
// The Attr* constants are the single source of truth for snake_case attribute
// names shared between structured logs (github.com/go-jimu/components/logging)
// and metrics/tracing adapters.
package observe
