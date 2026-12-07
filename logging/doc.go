// Package logging provides helpers around the standard library log/slog and
// the logging conventions shared by go-jimu components and adapters.
//
// Read by task:
//   - Building an application's logger: New; then Apply with WithHandleFunc to
//     add attributes from ctx, such as a trace ID, to every record.
//   - Adding HandleFuncs to another slog.Handler: NewHandler.
//   - Logging an error: Error, ErrorAttr, see "Logging errors".
//   - Carrying a logger in ctx: NewContext, FromContext.
//   - Writing code that logs for a component or an adapter: "Logging
//     conventions".
//
// # Logging errors
//
// Error(err) picks its shape by where a structured error, one implementing
// slog.LogValuer (such as a github.com/samber/oops error), sits in err's
// errors.Unwrap chain:
//
//   - err is a structured error: it is logged as it renders itself, such as
//     its message, context, and stack.
//   - err wraps a structured error, as fmt.Errorf("load user: %w", oopsErr)
//     does, or a protocol error that carries the text sent to a client: a
//     group of msg, err's message, and cause, the first structured error in
//     the chain as it renders itself.
//   - no structured error in the chain: a group of msg.
//
// The package depends on no error library: any error type that implements
// slog.LogValuer takes part.
//
// # Logging conventions
//
// The go-jimu components and the github.com/go-jimu/contrib adapters log by
// these rules, so one query or alert works across them. Follow them in code
// that logs on their behalf, such as a middleware or a provider adapter.
//
// Layers: a component logs the outcome of the work it runs, such as a task
// completed or a message handled; an adapter logs its infrastructure, such as
// partitions, offsets, commits, and broker connections, and the decisions of
// its failure policy. One failure gets its level in one layer: when only the
// adapter knows whether a failure is retried or lost, the component logs it at
// Debug and the adapter at the level that follows.
//
// Attributes are snake_case, named domain_field, matching the constants in
// github.com/go-jimu/components/observe:
//
//   - event_kind, event_key, event_handler for domain events;
//   - message_kind, message_id, message_key for integration messages;
//   - task_kind, task_id, queue for tasks;
//   - kafka_topic, kafka_partition, kafka_offset, consumer_group for Kafka;
//   - stage, attempt, and final for a failure: final is true when the work is
//     not tried again;
//   - elapsed_ms for a duration, an integer number of milliseconds, and other
//     durations as <name>_ms;
//   - Error(err) for an error, under ErrorKey.
//
// Levels follow what the reader must do:
//
//   - Debug: a unit of work starting or succeeding, batch summaries, pauses
//     and resumes.
//   - Info: a component's lifecycle, such as start and shutdown.
//   - Warn: a failure that is retried, a fallback that failed and is tried
//     again, an infrastructure error that recovers by itself, a timeout
//     warning.
//   - Error: work lost or rejected for good, a panic, a commit failure, a
//     runtime loop that stops.
//
// Injection: a component takes WithLogger(*slog.Logger), slog.Default() by
// default, keeping the default for a nil logger; a middleware takes the logger
// as its parameter. Log with the ctx of the work through Logger.LogAttrs, so a
// HandleFunc can add attributes from ctx, such as a trace ID.
package logging
