// Package lifecycle defines the uniform startup, two-phase graceful shutdown,
// and fatal-error escalation contracts for long-running go-jimu components
// (such as outbox relays, message consumers, task workers, and dispatchers).
//
// Read by task:
//   - Implementing a Start/Shutdown component: "Services and runners".
//   - Implementing a Run/Shutdown loop component: "Services and runners",
//     "Two-phase shutdown".
//   - Wiring Runners into uber/fx or a plain main loop: "Supervision".
//
// # Services and runners
//
// Components choose one of two interfaces by their execution model:
//
//   - Service (Start + Shutdown): components whose Start validates readiness
//     and spawns background work (such as event/inmem.Dispatcher, task
//     workers, or HTTP/RPC servers).
//   - Runner (Run + Shutdown): components driven by a blocking loop (such as
//     event/outbox.Outbox or broker consumers). Run blocks until Shutdown
//     drains it, or its ctx is canceled (forced stop). It returns nil then,
//     or an error from the drain, such as a failed final flush. Any return
//     before Shutdown, nil included, means the Runner stopped serving.
//
// # Two-phase shutdown
//
// Graceful shutdown MUST call Shutdown(ctx), never cancel Run's ctx:
//
//  1. Phase 1 (drain): stop taking new work immediately while keeping
//     in-flight handler contexts alive so running work finishes and commits.
//  2. Phase 2 (force): if Shutdown's ctx expires before draining finishes,
//     cancel in-flight handler contexts and return ctx.Err().
//
// Gate implements this two-phase state machine for any Runner, eliminating
// duplicated shutdown coordination across components and broker adapters.
//
// # Supervision
//
// Adapt wraps a Runner as a Service and invokes WithOnFatal if Run returns
// before Shutdown: with Run's error, or ErrUnexpectedExit when Run returned
// nil. This lets uber/fx (via fx.Shutdowner) or another supervisor trigger an
// orderly process exit instead of leaving a zombie process. An error Run
// returns after Shutdown began is not fatal; the adapted Shutdown returns it.
//
// Group orchestrates a list of Services and Runners in registration order on
// Start and reverse order (LIFO) on Shutdown, rolling back partial startups
// and escalating fatal Runner failures without requiring any DI framework. A
// Group starts once: after a failed Start it is done.
package lifecycle
