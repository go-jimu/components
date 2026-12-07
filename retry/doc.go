// Package retry provides zero-dependency backoff strategies with jitter and
// predicate-driven conditional retry primitives.
//
// Read by task:
//   - Computing delays for sync or async retries (such as outbox or broker
//     backoff): "Backoff".
//   - Retrying a synchronous operation on classified transient errors:
//     "Conditional retry".
//   - Marking non-retryable failures: "Permanent errors".
//
// # Backoff
//
// Backoff is a pure delay calculator with no sleeping side effects, so both
// synchronous retry loops (Do) and durable schedulers (such as event/outbox or
// broker consumers) share the same algorithm and jitter semantics.
//
// Exponential defaults to JitterFull to prevent thundering herds under
// concurrent conflict or outage recovery. Use JitterEqual for bounded lower
// tails, or JitterNone for deterministic schedules and tests.
//
// # Conditional retry
//
// Do and DoValue execute fn up to WithMaxAttempts times (3 by default) while
// respecting ctx cancellation and optional WithMaxElapsed budgets. When the
// next backoff delay would outlast the deadline, they return at once with
// context.DeadlineExceeded joined with the last error, without calling the
// WithOnRetry callback.
//
// Callers must explicitly classify retryable errors with WithIf or WithErrors;
// calling Do without a predicate returns ErrNoPredicate. Never retry
// transaction.ErrOutcomeUnknown or unclassified errors whose side effects may
// already have committed.
//
// # Permanent errors
//
// ErrPermanent marks a failure that retrying cannot fix. Wrap it with
// Permanent(err) or fmt.Errorf("%w: ...", retry.ErrPermanent). Do stops at
// once on any error matching ErrPermanent, even if the caller's predicate
// would otherwise allow a retry. Async packages (event/outbox, message, task)
// expose the same sentinel so classification works uniformly across layers.
package retry
