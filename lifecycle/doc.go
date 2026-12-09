// Package lifecycle defines the uniform startup, two-phase graceful shutdown,
// and fatal-error escalation contracts for long-running go-jimu components
// (such as outbox relays, message consumers, task workers, and dispatchers).
//
// Read by task:
//   - Implementing a component: "Choosing Service or Runner", then
//     "Readiness" or "Two-phase shutdown".
//   - Running components in a process, with uber/fx or a plain main:
//     "Supervision".
//
// # Choosing Service or Runner
//
// A supervisor needs three signals from a component: Start succeeded or
// failed, which it learns before starting the next one; Shutdown drained it;
// and it stopped serving on its own, which ends the process. A component
// implements one of two interfaces by its execution model, never both:
//
//   - Service (Start + Shutdown): Start sets up, spawns background work, and
//     returns once the component serves (such as event/inmem.Dispatcher, an
//     HTTP/RPC server, or a task worker wrapping a library server). When the
//     background work can stop on its own, such as a server whose accept loop
//     fails, the Service also implements Exiter.
//   - Runner (Run + Shutdown): a blocking loop (such as event/outbox.Outbox or
//     a broker consumer). Run returns nil once drained, or the error of the
//     drain, such as a failed final flush; any return before Shutdown, nil
//     included, means it stopped serving. When Run sets up before it serves,
//     such as joining a consumer group, the Runner also implements Readier.
//
// Either way, validate configuration in the constructor, which starts no
// goroutines, and do the setup that needs the outside world, such as
// connecting, in Start or before the Readier signal.
//
// # Readiness
//
// A Readier Runner reports when Run serves, so Adapt's Start returns only
// then and a setup failure fails Start, rolls a Group back, and keeps the
// next components from starting. Gate provides the signal:
//
//  1. Ready returns the Gate's Ready().
//  2. Run calls Gate.MarkReady once its setup succeeded.
//  3. Setup honors stopCtx, so a Start whose ctx ends can stop it.
//
// # Two-phase shutdown
//
// Shutdown(ctx) drains in two phases:
//
//  1. Phase 1 (drain): stop taking new work immediately while keeping the
//     contexts of in-flight work alive so running work finishes and commits.
//  2. Phase 2 (force): if Shutdown's ctx expires before draining finishes,
//     cancel the contexts of in-flight work and return ctx.Err().
//
// Run's ctx carries values, such as a component-scoped logger. Ending it
// starts the same drain as Shutdown: for a Gate-based Runner with no bound,
// since only Shutdown's ctx forces in-flight work to stop, and for Group.Run
// within WithShutdownTimeout. Gate implements this state machine for any
// Runner.
//
// # Supervision
//
// Group runs a process's components: it starts them in registration order,
// shuts them down in reverse order (LIFO), and rolls back a partial startup.
// It fails when an entry stops serving on its own before the Group begins
// shutting down: a Runner added with AddRunner whose Run returns (with Run's
// error, or ErrUnexpectedExit for nil), or a Service added with Add that
// implements Exiter and exits. An entry that stops on its own after the Group
// began shutting down or rolling back adds that error to the Shutdown or
// Start error instead, so no failure is dropped. Group.Run is the process
// entry: it
// returns after such a failure or when its ctx ends, such as one from
// signal.NotifyContext, shutting down within WithShutdownTimeout. A Group
// starts once: after a failed Start it is done. A Group is itself an Exiter
// and a Readier, so a Group nested in another with Add or AddRunner fails the
// outer one's Start or reports its fatal errors to it.
//
// Adapt wraps a Runner as a Service that implements Exiter, for uber/fx hooks
// or another supervisor: its Start waits for a Readier, and WithOnFatal is
// called when Run returns before Shutdown, so fx.Shutdowner can trigger an
// orderly exit instead of leaving a zombie process. An error Run returns
// after Shutdown began is not fatal; the adapted Shutdown returns it.
package lifecycle
