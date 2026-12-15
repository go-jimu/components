# Change log

## v1.1.1

- Removed: package `sweep`, and v1.1.0 is retracted. `sweep.Each` was a loop
  with failure collection: nothing in it was specific to a sweep, and the
  conditions that make a sweep recoverable (handling an item takes it out of
  the query that lists it, handling is idempotent, the sweep runs again) are
  the caller's either way. A service writes that loop over the result of its
  own query.

## v1.1.0

- Added: package `sweep` (go-jimu/jimu#72). `sweep.Each` calls `due` once
  and `work` for each item it listed: an item's failure stays with that
  item, `WithConcurrency` bounds how many run at once, and every failure
  comes back together as `*sweep.Failures`. It is the form for work that
  commits once for each item when the caller's own persisted state lists
  the items left; the package doc states the conditions the caller meets
  (`work` takes its item out of what `due` lists, `work` is idempotent, the
  sweep runs again) and when a task for each item is the form instead.

## v1.0.7

- Docs: prose names the kind of every handler: event handler (best-effort or
  must-run), message handler, task handler, or slog handler, so "handler" on
  its own no longer leaves the reader guessing. The doc headings "Handlers"
  are now "Event handlers" in `event`, "Must-run event handlers" in
  `event/outbox`, and "Message handlers" in `message`.

## v1.0.6

- Added: `event/outbox/publish.Outgoing.FactID` (go-jimu/components#118).
  translate sets it to the identity of the fact the event records, the same
  on every dispatch of that fact, and `Bind` derives the message ID from a
  fixed-length hash of the binding's name and the FactID instead of the
  Delivery key. A consumer's Inbox then drops the same fact dispatched again
  in another transaction, such as by a sweep that re-asserts it, while two
  bindings of one fact still publish different IDs and a long FactID still
  fits an Inbox key. An empty FactID keeps the Delivery key.

## v1.0.5

- Changed (breaking for `outbox.Store` adapters): `event/outbox.Store` gains
  `CheckTransaction(ctx)`, which returns nil when `Insert` can write in the
  transaction ctx is in, and otherwise the error `Insert` would return
  (go-jimu/components#116). `DispatchAll` calls it once per transaction, on
  the first dispatch of an event a must-run handler listens to, so a dispatch
  in another database's transaction returns
  `transaction.ErrForeignTransaction` at the dispatch instead of failing
  `Within` at commit. `outboxtest.Store` implements it, and
  `outboxtest.TestStore` checks it in and out of transactions.
- Fixed: a failed `DispatchAll` rolls back the transaction ctx is in even
  when the caller drops the error: it registers a `BeforeCommit` hook that
  returns the same error. A dropped `ErrInvalidEvent` or
  `ErrUnregisteredKind` used to let the transaction commit without that
  dispatch's events, which broke "an event is recorded exactly when the
  business change commits".
- Docs: `event/outbox` "Runtime composition" says one Outbox per table, not
  per database; several Outboxes on one database need their own tables.

## v1.0.4

- Added: `event/outbox/publish` (go-jimu/components#114). `Bind` subscribes a
  must-run handler that publishes `translate(e)` through a
  `message.Publisher`, with the event's `Delivery` key as the message ID, so
  every Relay retry publishes the same message and the consumer's Inbox
  drops the repeats. `Outgoing` is a `message.Message` without its ID. A
  handler run outside a Relay, a nil payload, or a zero `OccurredAt` fails
  the record with `outbox.ErrPermanent`; a `Publish` error is retried. The
  "Handlers" doc of `event/outbox` and "Publishing" of `message` point to it.

## v1.0.3

- Fixed: `config/loader.Load` starts no source watcher. It used to start one
  per source and stop it on return, which left the line "config watcher
  stopped" in every process's startup log, in slog's default format since it
  runs before the application's logger exists.
- Added: `config.WithoutWatch` makes `Load` read the sources without watching
  them, for a configuration read once; `loader.Load` sets it.

## v1.0.2

- Changed (breaking): `transaction.Driver` gains `RolledBack(commitErr)`
  (go-jimu/components#110). A Driver reports whether a failed Commit left
  the transaction rolled back; `Within` then returns the Commit error, wrapped,
  as it returns fn's error, instead of `ErrOutcomeUnknown`, so
  `idempotency.ExecuteWithin` and `DoWithin` release the lease at once. A
  Commit error matches `ErrConflict` only when `RolledBack` and `IsConflict`
  both report true; `IsConflict` no longer implies the rollback. Drivers
  implement the method, reporting false when unsure.
  `transactiontest.ErrRolledBack` exercises the path.
- Added: the conformance suites `inboxtest`, `idempotencytest`, and
  `outboxtest` check that keys compare byte for byte
  (go-jimu/components#111): inbox consumers and message IDs, idempotency
  scopes, keys, and owners, and outbox record IDs, handlers, and lease owners
  differing only in case, a trailing space, an accent, or Unicode
  normalization stay apart. "Writing a store" in each package states the rule
  and asks for an error, never a cut, for a key a column cannot hold.

## v1.0.1

- Added: `transaction.Detach` (go-jimu/components#108) returns a ctx in no
  transaction that keeps every other value, the deadline, and the
  cancellation, for work that must commit on its own ("Independent work").
  A Store adapter calls it instead of rebuilding ctx from
  `context.Background()`, which dropped the trace and the logger.
- Fixed: `idempotency.Execute` and `Do` run on `transaction.Detach(ctx)`.
  Inside a caller's transaction their snapshot used to join it, so a
  rollback after an external call let a retry call the API again once the
  lease expired.
- Changed: `idempotency.ExecuteWithin` and `DoWithin` return
  `transaction.ErrNested` before taking the lease for a ctx already in a
  transaction. The Guard calls `Store.Acquire`, `Release`, and `Purge` on a
  ctx in no transaction, and `idempotencytest.TestStore` checks that they
  commit outside a caller's transaction.
- Added: `lifecycle.Exiter` and `lifecycle.Readier` (go-jimu/components#107)
  complete both models: a Service reports an exit after Start, and a Runner
  reports when Run serves. `Group` fails on an Exiter's exit before
  Shutdown; `Adapt`'s Start waits for a Readier and fails when Run returns
  first; `Gate.Ready` and `Gate.MarkReady` provide the signal. `Adapt`'s
  Service implements `Exiter`, and `Group` implements both, so a nested
  Group escalates whether added with `Add` or `AddRunner`.
- Added: `transaction.InTransaction` reports whether a ctx is in a
  transaction; `ExecuteWithin` uses it to fail before taking the lease.
- Changed: ending a Gate-based Runner's Run ctx drains like Shutdown instead
  of canceling in-flight work, as `Group.Run` already drained; `workCtx`
  keeps Run's values but not its cancellation, and only Shutdown's ctx forces
  a stop. The purge loops of `event/outbox`, `message/inbox`, and
  `idempotency` bound each purge by its interval, so a hung store cannot
  hold up the drain.
- Fixed: an entry that stops on its own while a `Group` shuts down or rolls
  back adds its error to the Shutdown or Start error; a fatal error recorded
  while `Group.Run`'s ctx ends is returned; `Group.Start` returns
  `ErrStopped` when a concurrent Shutdown cancels a Readier's Start; a
  nested Group's shutdown error is reported once.
  `ErrUnexpectedExit` reads "lifecycle: exited before shutdown".
- Added: `observe.Operation.Role` (go-jimu/components#106), set by each
  component (`RoleConsumer` on message, task, and event/outbox handle), so a
  tracer no longer guesses its span kind from Action; `Operation.AttrKeys`
  names the component-specific attributes; `Component*` and `Action*`
  constants; `AttrKind`, `AttrKey`, `AttrID`, `AttrHandler`, and
  `AttrIdempotencyKey`. The "Observation" table now lists event/outbox
  advance, retry, and fail, observed like complete and release only on a
  lost lease, and they stay `RoleInternal`.

## v1.0.0

### Migrating from v0.12

| v0.12 | v1.0 |
|---|---|
| `ddd/event.Event`, `Kind`, `Events`, `Collection`, `Keyed`, `Handler`, `Dispatcher`, `Subscriber`, `ErrDispatcherClosed` | `event` (same names) |
| `ddd/event.InMemoryDispatcher`, `NewDispatcher` | `event/inmem.Dispatcher`, `inmem.New`; call `Start` before dispatching |
| `InMemoryDispatcher.Close` | `inmem.Dispatcher.Shutdown` |
| `ddd/event.ErrAdmissionTimeout`, `SourceContext`, `PanicContext`, `UnhandledContext`, and the dispatcher options | `event/inmem` (same names) |
| `CloseInterruptedContext`, `WithCloseInterruptedHandler` | `inmem.ShutdownInterruptedContext`, `inmem.WithShutdownInterruptedHandler` |
| `Subscriber.Subscribe(h)` | `Subscriber.Subscribe(h) error`; `event.Bind[E](sub, fn)` for one event type |
| `DispatchAll` outside a transaction, handlers run at once | in `transaction.Within`, `inmem` runs handlers after commit |
| `ddd/event/outbox` | `event/outbox` |
| `outbox.Close` | `outbox.Shutdown` |
| `outbox.WithBackoff(min, max)` | `outbox.WithBackoff(retry.Exponential(retry.ExponentialConfig{Min: min, Max: max}))` |
| `outbox.WithTrace(capture, restore)` | `outbox.WithPropagator(observe.NewPropagator(inject, extract))` |
| `outbox.ErrPermanent` | unchanged, now an alias of `retry.ErrPermanent` |
| `ddd/message` | `message` |
| `message.Runner` | removed; provider runtimes implement `lifecycle.Runner` |
| `PayloadRegistry.Register` on a registered kind replaced it | returns `ErrDuplicateKind` |
| `sloghelper` | `logging` |
| `sloghelper.NewLog` | `logging.New` |
| `sloghelper.ErrorKey` (var) | `logging.ErrorKey` (const); `logging.ErrorAttr(key, err)` for another key |
| `sloghelper.StackTracer` | removed; `logging.Error` renders any error implementing `slog.LogValuer` |
| `taskqueue` | `task` |
| `TaskType`, `ErrEmptyType` | `task.Kind`, `task.ErrEmptyKind` |
| `Processor`, `ProcessorFunc`, `NewProcessor(kind, fn)` | `task.Handler`, `task.HandleFunc`, `task.NewRawHandler(kind, fn)`; `task.NewHandler[T]` / `task.Bind[T]` for typed payloads |
| `Chain(ProcessorFunc, ...)` | `task.ChainFunc(HandleFunc, ...)`; `task.Chain(Handler, ...)` |
| `NewEncodedTask` | `task.NewEncoded`; `task.NewJSON`, `task.NewProto` |
| `PeriodicTask`, `NewPeriodicTask`, `PeriodicTaskRegistrar` | `task.Periodic`, `task.NewPeriodic`, `task.PeriodicRegistrar` |
| `PeriodicTaskScheduler`, `Runner`, `Worker` | removed; provider runtimes implement `lifecycle.Runner` or `lifecycle.Service` |
| `idempotency`, `message/inbox`, `lifecycle`, `observe`, `retry` | new packages |

- Changed: flattened the repository layout, enforced by root
  `architecture_test.go` (`L2 → L1 → L0`, a pure-stdlib L0 kernel, and no
  heavy SDK among the transitive dependencies of non-test code); see the
  migration table above. `Close` left the application-facing ports: runtime
  lifecycle lives in `lifecycle`.
- Added: `retry` (go-jimu/components#102) — `Backoff` strategies
  (`Exponential` and `Constant`, Full/Equal/None jitter, injectable `Rand`),
  predicate-required conditional retry (`Do` / `DoValue[T]`), and the shared
  `ErrPermanent` that `event/outbox`, `message`, and `task` alias.
- Added: `lifecycle` (go-jimu/components#103) — `Service` (`Start`/`Shutdown`)
  and `Runner` (`Run`/`Shutdown`), the two-phase shutdown `Gate`, `Adapt`,
  which escalates a Runner that stops before `Shutdown` (`ErrUnexpectedExit`
  for a nil return), and the LIFO `Group`.
- Added: `observe` (go-jimu/components#101) — `Carrier`, `Propagator`
  (`NewPropagator`, `MultiPropagator`), `Observer` (`MultiObserver`), and
  `Attr*` keys, used by `event/inmem`, `event/outbox`, `message`, and `task`.
  `message.PropagatingPublisher` and `task.PropagatingEnqueuer` inject the
  trace at composition.
- Added: typed handlers and one-step binding (go-jimu/components#99):
  `event.NewHandler[E]` / `event.Bind[E]`, `outbox.NewHandler[E]` /
  `outbox.Bind[E]`, `message.NewHandler[P]` / `message.Bind[P]`, and
  `task.RegisterSchema[T]` / `task.NewHandler[T]` / `task.Bind[T]`.
- Added: `message/inbox` and `idempotency` (go-jimu/components#100), each with
  an in-memory store and a `TestStore` conformance suite: transactional
  `(consumer, message_id)` deduplication that reports duplicates, and
  lease-fenced response replay keyed by `Request{Scope, Key, Fingerprint}`
  that holds the lease on an unknown outcome (`ErrOutcomeUnknown`).
- Changed: `event/inmem` dispatches inside `transaction.Within` after commit
  and drops the events of a rolled-back transaction.
- Changed: `event/outbox.DispatchAll` keeps recording after `Shutdown`
  instead of returning `event.ErrDispatcherClosed`.
- Changed: a missing or unknown task payload codec fails decoding with
  `task.ErrPermanent`.
- Changed: `logging.Error` renders any error implementing `slog.LogValuer`;
  `github.com/samber/oops`, and the `go.opentelemetry.io/otel/trace` it
  brought in, are no longer dependencies.
- Fixed: an outbox record committed while its Relay was starting waited for
  the next poll; the Relay now claims it at once.
- Changed: `event/outbox.Store.Purge` now returns `(int64, error)` matching
  `inbox.Store.Purge` and `idempotency.Store.Purge`; `Outbox.Shutdown` no
  longer implicitly shuts down a dispatcher passed via `WithBestEffort` (the
  caller owns its lifecycle).
- Changed: replaced archived `gopkg.in/yaml.v3` in `encoding/yaml` with
  `go.yaml.in/yaml/v3` and updated direct/indirect dependencies (`fsnotify`,
  `go-toml/v2`, `protobuf`, `x/sys`) to resolve `GO-2026-6629` and
  `GO-2026-5024`.
- Docs: refreshed `README.md`, `AGENTS.md`, `task/README.md`, and package
  `doc.go` contracts to reflect the unified v1.0 layout and conventions.

## v0.12.14

- Fixed: a starting outbox Relay put back to pending the failed records of
  every handler, including those of other Outboxes sharing the records
  (go-jimu/components#96). It now resets only the failed records of the
  handlers it subscribed; records of other handlers stay failed and keep
  counting in `Store.Counts`. `Store.RetryFailed` takes the handler names:
  `RetryFailed(ctx, handlers, now)`, and with no handlers resets none.
  Store adapters add the handler filter; `outboxtest.TestStore` checks it.
- Fixed: `config.Config.Close` stopped at the first watcher whose `Stop`
  failed, leaving the later watchers running (go-jimu/components#97). It
  now stops every watcher and returns the `Stop` errors joined; a second
  `Close` returns the same error without stopping them again.

## v0.12.13

- Changed: the module requires Go 1.26; Go 1.25 is past its support
  window. `go.opentelemetry.io/otel/trace`, an indirect dependency through
  `samber/oops`, moves from v1.44.0 to v1.47.0, which fixes
  GHSA-q7gw-24fr-5p69 (span attribute value length limit bypass) and
  requires Go 1.26. CI tests Go 1.26 and 1.27 and reports coverage from
  1.26.

## v0.12.12

- Added: `message.ErrPermanent` marks a `Handle` error that retrying cannot
  fix, the integration-message counterpart of `outbox.ErrPermanent`. A
  handler wraps it to stop retries without importing a provider package,
  which application layers forbid. "Failures" and "Providers" in
  `ddd/message` state that a provider's default failure policy does not
  retry it; a policy the application configures may.

## v0.12.11

- Added: an outbox event type may implement `Validate() error`
  (go-jimu/components#91). It runs when a must-run handler's event is
  dispatched, so `DispatchAll` returns `ErrInvalidEvent` wrapped and the
  transaction rolls back, and after decoding a record, so an older
  record that lacks a now-required field fails with the error in
  `LastError` instead of running the handler with a zero value. Types
  without `Validate` behave as before. `Register` rejects a type whose
  `Validate` is on its pointer only.
- Docs: "Events" in `ddd/event/outbox` states what JSON decoding catches
  (only type conflicts; missing or renamed fields decode as zero values),
  that pending records must stay compatible in both directions during a
  rolling deploy, and that an incompatible change takes a new Kind.
- Removed: `config.ErrTypeAssert`, which nothing returned, and the
  `config.Reader` interface, which no API accepted or returned. A `Value`
  accessor that cannot convert still returns a descriptive error; match
  `config.ErrNotFound` to tell an absent key apart.
- Docs: every package's documentation is revised for agent readers. Each
  rule now lives once in `doc.go`, which opens with a "Read by task" list.
  Symbol comments state their own contracts and point to sections, and the
  READMEs keep walkthroughs only. Fixed stale claims include what
  `config/file` loads, `loader.Load` with `WithEnvOverrides`, `fsm.MustFreeze`'s
  panic value, `outbox.Close`'s wait, and `Dispatcher`'s error contract.
  `AGENTS.md` now covers verification, changelog entries, and how to write
  docs.

## v0.12.10

- Changed: the ctx a must-run handler's Handle receives now ends when the
  record's lease expires. A handler blocked on a hung dependency, such as a
  publish to unreachable brokers, gives its worker back and the record is
  retried, instead of holding the worker forever while another Relay claims
  the record. A handler that passes ctx to its blocking calls needs no
  change; size `WithLease` above the slowest record, as before.

## v0.12.9

- Added: `outbox.ContextWithDelivery` returns a ctx carrying a Delivery, so
  a unit test of a must-run handler can exercise code that reads
  `DeliveryFrom`, such as a message ID derived from `Delivery.Key`.

## v0.12.8

- Added: `outbox.MarkDone` makes a must-run handler's writes in the Store's
  database take effect exactly once (go-jimu/components#84). Called inside
  the handler's transaction on that database, it stores the event's progress
  in that transaction, so the writes and the progress commit together, even
  when the commit's reply is lost; see "Handlers" in `ddd/event/outbox`.
  Handlers that do not call it run at least once, as before.
- Changed: `outbox.Store.Advance` writes in the transaction ctx is in,
  returns `transaction.ErrForeignTransaction` in another database's, and
  never lowers Progress, and holds the record until that transaction ends.
  Store adapters must follow; `outboxtest.TestStore` checks all four and now
  requires `Harness.Foreign`.
  `outboxtest.Store.Manager` ties the in-memory Store to one database.

## v0.12.7

- Added: package `ddd/event/outbox` runs the domain event handlers that must
  not lose an event (go-jimu/components#84). The `Outbox` is an
  `event.Dispatcher` used inside `Within`: it writes the transaction's events
  as one outbox record per subscribed `Handler`, in that transaction, and its
  Relay (`Run`) runs each record after commit, in dispatch order, retrying
  with backoff until the handler succeeds. A handler error wrapping
  `ErrPermanent` fails the record; failed records retry when a Relay starts,
  and an operator lists them with `Store.Failed` and skips the one event that
  must not run with `Store.Skip`. A dispatch from a BeforeCommit hook
  registered after the transaction's first dispatch returns
  `ErrDispatchAfterFlush`, keeping one record per handler per transaction.
  Relays of several processes share records through fenced leases. Technology adapters implement `Store`;
  `ddd/event/outbox/outboxtest` provides an in-memory one and `TestStore`, the
  conformance suite.
- Added: `transaction.Value` keeps one value per key for the life of a
  transaction, for hooks that buffer work until commit.

## v0.12.6

- Added: package `transaction` runs a use case in one local transaction and
  carries it in ctx (go-jimu/components#84). `Within` commits or rolls back
  and rejects nesting with `ErrNested`. It reports a conflict, from a
  statement or from Commit, as `ErrConflict` (rolled back, safe to rerun) and
  any other Commit failure as `ErrOutcomeUnknown`. Repository adapters resolve
  the transaction with `Manager.Current`, which reports `ErrTransactionDone`
  for a ctx kept past its transaction and `ErrForeignTransaction` for another
  resource's transaction; a repository write that must be atomic on its own
  runs in `Manager.WithinOrJoin`. `BeforeCommit` and `AfterCommit` attach work
  to the transaction. Technology adapters implement `Driver`;
  `transaction/transactiontest` provides an in-memory one for unit tests.

## v0.12.5

- Changed: the ctx of `ddd/event` `Dispatch` and `DispatchAll` carries values
  only, such as the caller's trace. Its cancellation and deadline no longer
  reject events: a committed transaction's events used to be dropped, with no
  log, when the request ended while the queue was full (go-jimu/components#81,
  #82). A full queue now holds the caller up to `WithAdmissionTimeout`, 5s by
  default, then rejects the events with the new `ErrAdmissionTimeout`.
- Changed: the dispatcher logs every rejected event at Error with its kind,
  key, and error, on the caller's ctx. Use cases ignore the `DispatchAll`
  error and return their saved state, as the package example now shows; drop
  any log of your own for it.
- Fixed: a handler that dispatches follow-up events with its ctx no longer
  waits for queue space, which only the workers free, so workers can no
  longer wait on each other on a full queue.

## v0.12.3

- Fixed: `sloghelper.Error` keeps the context and stack of an oops error
  wrapped by another error, such as `fmt.Errorf("...: %w", oopsErr)` or a
  Connect error carrying a client message. It logs a group of `msg`, the
  outer message, and `cause`, the oops error; it used to log only the outer
  message. A log query on the `error` field of such errors now sees a group.

## v0.12.1

- Fixed: `config.Value.Int` returns an error for a `uint` or `uint64` above
  `math.MaxInt64`, as it already did for such a string; it used to wrap the
  value to a negative number.
- Changed: the `fsm` README and example check the errors that
  `RegisterStateBuilder` and `AddTransition` return.

- Changed: CI runs golangci-lint v2 (`make lint` locally) on a short
  `.golangci.yml` that extends the `standard` linters, and the existing
  issues are fixed. The `ci-ok` job passes only when every other job does;
  it is the check to require in branch protection.

## v0.12.0

This release aligns the logs of `ddd/event`, `ddd/message`, and `taskqueue`
on the conventions now written in the `sloghelper` package documentation
(go-jimu/components#73). The `taskqueue.Logging` and `ddd/event` changes alter
log levels, messages, and attributes: update log queries and alerts that rely
on the old ones.

- Added: the `sloghelper` package documentation states the logging
  conventions shared by components and contrib adapters: snake_case
  attribute names, `elapsed_ms`, `sloghelper.Error` for errors, the meaning
  of each level, `WithLogger` injection, and logging with ctx.
- Added: `message.Middleware`, `message.HandleFunc`, `message.Chain`, and
  `message.Logging`. `Logging` logs each `Handle` call at Debug, failures
  included, since the provider logs a failure at the level its policy implies.

- Changed: `taskqueue.Logging` logs "started" and "completed" at Debug instead
  of Info. A failure is Warn when the provider retries the task, and Error on
  the last attempt, with `ErrSkipRetry`, after a panic, or when
  `ExecutionInfo` lacks the retry budget; it was always Error. Failures carry
  `final` when the retry budget is known. `elapsed` (a string) is replaced by
  `elapsed_ms` (an integer), errors use `sloghelper.Error`, every log is
  written with the processor's ctx, and `task_id` is no longer logged twice.
- Changed: the documented middleware order is now
  `Chain(p.Process, Logging(logger), Recover())`, so `Logging` sees a
  recovered panic.
- Changed: `ddd/event` logs `event_kind` as a string, logs with the ctx
  passed to `Dispatch` or `Close`, and logs the close-interrupted error with
  `sloghelper.Error`. A handler panic without `WithPanicHandler` is logged as
  "domain event handler panicked" (was "panic occurred while handling event"),
  with `event_handler` (was `handler`).

- Changed: CI releases a merged pull request with `jacexh/action-autotag` and
  creates a GitHub release: `release/*` branches bump the minor version, other
  branches the patch version. Direct pushes to master are tested, not
  released, and a newer master push no longer cancels a running release.

## v0.11.2

- Fixed: a key removed from its source on reload now reads as `ErrNotFound`
  from `config.Value`, and `Watch` observers are notified with a Value whose
  `Load` is nil. The cache used to keep serving the removed value, and the
  observers were not told.

## v0.11.0

This release contains breaking changes to `ddd/event`, `ddd/message`, `fsm`,
`taskqueue`, `config`, and `config/loader`, and removes `ddd/message/outbox`,
`logger`, and `mediator`. See the Changed and Removed entries below.

- Changed: CI tests Go 1.25 through 1.27. Go 1.25 is the minimum `go.mod`
  requires; Go 1.24 is no longer supported.

- Added: `event.Events`, the `Collection` implementation, is exported and
  ready at its zero value, so an aggregate can hold it as a plain field instead
  of an interface that must be initialized with `NewCollection`.

- Fixed: `config.Watch` keeps every observer registered for a key; a later
  `Watch` used to replace the earlier one. Observers are also notified when a
  reloaded value changes type, which used to be skipped.
- Fixed: a failing config watcher retries with exponential backoff from one
  second up to 30 seconds, logs before waiting, and stops waiting when the
  config is closed.

- Removed: the deprecated `logger` and `mediator` packages. Use the standard
  library `log/slog` with `sloghelper`, and `ddd/event` for domain events.

- Changed: `config` merges sources with its own deep merge, ported from
  go-kratos, instead of `dario.cat/mergo`. Nested maps merge key by key, other
  values from later sources replace earlier ones, and merged values are copied
  rather than shared with the source.

- Changed: `fsm.State` is only `Label()`. `SetContext` and `Context` are
  removed, and `Transit` no longer wires the next state to the business object.
  State behavior methods now take the business object as a parameter. The back
  reference had to be wired by hand when restoring an object from storage, and
  a copied object kept states pointing at the original.
- Added: `fsm.MustFreeze` checks and freezes a machine for a package-level
  variable.
- Deprecated: `fsm.RegisterStateMachine`, `GetStateMachine`, and
  `MustGetStateMachine`. Keep the machine in a package-level variable built
  with `MustFreeze`.

- Fixed: `validation.Notification` keeps the original errors instead of their
  messages, so `errors.Is` and `errors.As` match errors inside the returned
  `*ErrChain`. The message format is unchanged.
- Added: `validation.ErrChain.Errors` returns the collected errors in order.

- Changed: `taskqueue.Task.Key` and `WithKey` are renamed to `ID` and `WithID`,
  and now mean a caller-assigned task identity. The old docs called it an
  "idempotency or ordering" key, but providers such as asynq map it to a task
  ID that rejects any enqueue while a task with that ID is retained, including
  archived failures. Nothing ordered tasks by it. The `Logging` attribute `key`
  is now `task_id`.
- Added: `taskqueue.ErrDuplicateTask`, which provider adapters return on an
  ID conflict.
- Changed: `NewPeriodicTask` rejects tasks with an ID (`ErrPeriodicTaskID`).
  A fixed ID made every later fire conflict once one run was archived, which
  silently stopped the schedule. The README examples that used fixed keys are
  fixed.

- Changed: `event.InMemoryDispatcher` handles events concurrently on five
  workers by default and no longer has a batch concept. **Events are no longer
  handled in a single global order.** Events with the same key are handled one
  at a time in acceptance order; events with different keys, or without a key,
  run concurrently. To keep the old global order, use `event.WithWorkers(1)`;
  to keep per-aggregate order without changing existing events, use
  `event.WithKeyFunc`. **Handlers and the hooks set by options now run on
  several goroutines at once**, so they must be safe for concurrent use; with
  one worker they ran on a single goroutine.
- Added: `event.Keyed`, `event.WithWorkers`, and `event.WithKeyFunc`.
- Changed: dispatcher diagnostics are per event. `UnhandledContext` and
  `PanicContext` drop `BatchID`, `PanicContext` gains `Handler`,
  `CloseInterruptedContext` reports `InFlight` and `Pending` events instead of
  `InFlightBatchID` and `PendingBatches`, and `PendingBatch` is removed. Log
  attributes `batch_id`, `in_flight_batch_id`, `pending_batch_count`, and
  `pending_batch_ids` are replaced by `event_kind`, `event_key`,
  `in_flight_event_count`, and `pending_event_count`.
- Changed: `event.WithBufferSize` limits queued events instead of batches.
  `DispatchAll` accepts all of its events or none; a call larger than the
  buffer is accepted once the queue is empty. Calls waiting for queue space are
  admitted in arrival order, so steady single-event traffic cannot starve a
  larger call. Event keys are computed before the dispatcher takes its lock, so
  a panicking `Key` or key function reaches the caller and queues nothing.

- Changed: `event.Collection.Add` no longer returns a bool. It always returned
  true since collections became reusable across `Drain`, so the result only
  invited dead error handling. `Add(nil)` is now ignored instead of putting nil
  into the batch. Calls that use `Add` as a statement compile unchanged.

- Fixed: `sloghelper.Error` no longer races when called concurrently; it used
  to write every checked error into a shared package variable. `Error(nil)`
  and `ErrorValue(nil)` no longer panic, and oops errors use `ErrorKey`.
- Changed: `sloghelper.Error` no longer captures the logging call site's stack
  with `debug.Stack()` for errors that carry no stack trace. That stack was
  costly on every error log and did not show where the error came from; the
  `source` attribute already records the call site.
- Fixed: `sloghelper.NewLog` sets the rotation size from `MaxSize`; it used
  `MaxAge`. Levels are case-insensitive, and an unknown level is reported with
  a warning instead of silently becoming info.
- Fixed: `sloghelper.Handler.Apply` is safe to call while logging, reaches
  loggers already derived with `With` or `WithGroup`, and the package-level
  `Apply` no longer panics before `NewLog`; such options take effect on the
  next `NewLog`.

- Fixed: `encoding.GetCodec` is case-insensitive, matching `RegisterCodec`, so a
  format taken from a file extension such as `app.YAML` finds the codec.
- Fixed: the `encoding` registry is guarded by a lock, so registering a codec
  at runtime no longer races with concurrent lookups.
- Fixed: the `encoding/proto` codec returns an error instead of panicking on
  non-proto values, nil, and nil pointers, including a nil message passed to
  `Marshal`, which used to encode as empty bytes. `Marshal` accepts a pointer to a
  message like `Unmarshal`, and `Unmarshal` allocates a nil message that its
  argument points to.

- Changed: `event.Dispatcher.Dispatch` and `DispatchAll` take a
  `context.Context`. When the in-memory queue is full, the caller waits only
  until ctx is done and gets `ctx.Err()`; before, it blocked indefinitely.
  Handlers still run detached from the caller: they do not inherit its
  cancellation, deadline, or values.
- Added: `event.SourceContext` returns the caller's context, without its
  cancellation, from a handler context, so selected values such as trace or
  request IDs can be copied explicitly, for example in `WithContextFactory`.

- Changed: `fsm.Transit` returns a `*TransitionError` with `Guarded` set when
  transitions exist but no condition matches. It used to return nil, so a
  behavior could change the aggregate while the state silently stayed the same.
  Register an explicit self-transition to stay in the current state.

- Changed: `message.Runner.Run` returns nil when ctx is canceled or expires,
  matching `taskqueue.Runner`. A non-nil error now always means the provider
  runtime stopped abnormally. Providers that returned `ctx.Err()` must return
  nil instead; callers that filtered `context.Canceled` keep working.

- Removed: `ddd/message/outbox`. It was never validated in production, and its
  relay could not renew claim locks: `RunOptions.Claim.LockedUntil` was an
  absolute time reused on every run, so `Relay.Run` failed once it passed.

- Changed: `config/loader` no longer merges environment variables as an override
  layer. Reference them from configuration files with `${NAME:default}`
  placeholders, resolved from `<prefix>NAME`. The old layer could not address
  nested keys and leaked unrelated variables into top-level fields.
- Added: `config.WithLookup` resolves placeholders from an external source, such
  as environment variables, before configuration paths.
- Fixed: `config.Scan` converts string values to the target field kind, so
  placeholder values fill `int`, `bool`, `float` and `time.Duration` fields, and
  durations accept strings such as `"5s"`. Fields tagged `,string` keep working,
  and a field shadowing a promoted field of the same name is matched as
  `encoding/json` matches it.
- Changed: `config.Scan` converts numbers and booleans into `string` fields;
  it used to return an error for them.
- Fixed: calling `config.Load` again, such as a retry after an error, replaces
  the configuration and keeps hot reload working. Before, every call stacked
  another copy of each source and started more watchers, so stale copies hid
  later reloads. A second `Load` also notifies observers of changed values.
- Fixed: config observers run one change at a time instead of concurrently
  from each source watcher, and a cached value can no longer be overwritten by
  an older one. An observer registered with `Watch` also receives a change
  that lands while it is being registered.
- Fixed: `config.Value.Duration` accepts duration strings such as `"5s"`, like
  `Scan`. Before, it only parsed integer nanoseconds.
- Fixed: config hot reload rebuilds the configuration from every source in its
  original order. Before, a changed lower-priority source was merged on top and
  overrode higher-priority sources, and readers could briefly see unresolved
  placeholders between merge and resolve.
- Fixed: with `config.WithResolveActualTypes(true)`, a placeholder embedded in
  a longer string such as `${HOST}:${PORT}` is interpolated instead of
  replacing the whole value with the first placeholder.
- Fixed: `config/loader.Load` stops source watchers after loading instead of
  leaking goroutines and file watches on every call.

## v0.3.1

- added support for `golang.org/x/exp/slog`

## v0.3.0

- redefine `EventHandler.Handle`

## v0.2.9

- bump package github.com/fsnotify/fsnotify from v1.5.4 to v1.6.0
- bump package github.com/imdario/mergo from v0.3.13 to v0.3.15
- bump package github.com/pelletier/go-toml/v2 from v2.0.5 to v2.0.7


## v0.2.7

- Fixed: 解除logger.Helper、logger.logger对`WithContext`使用顺序要求

## v0.2.5

- Fixed: bad method name
- Fixed: `FromContextAsHelper`

## v0.2.3

### Changes

- Updated: Golang to version 1.19
- Enhanced: Add `FromContextAsHelper` to convert `Logger` from context as `Helper`
- Enhanced: Add `SetDefault` to change `Default` behavior

## v0.2.2

### Fixed

- 移除了`Mediator.Dispatch`中的`context.Context`参数：我们意识到Mediator一般是异步模式，而`Context`的生成一个同步请求当中，当同步请求完成时则触发`CancelFunc`，这就导致异步处理的事件不一定可以完成

## v0.2.1

### Fixed

- 修复`logger.Warn/Warnf`的调用深度不一致的问题
- `config`模块调整默认日志打印等级
