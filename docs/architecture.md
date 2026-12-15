# `go-jimu/components` Architecture & v1.0 Contract Design

> This document records the repository-wide design intent, package layout,
> dependency layering, cross-cutting contracts (`retry`, `lifecycle`,
> `observe`), unified async ergonomics, and transactional reliability
> primitives (`event/outbox`, `message/inbox`, `idempotency`) established for
> `v1.0.0`.

## 0. Design Intent & Principles

`go-jimu/components` is the provider-neutral contract and runtime-primitive
layer of the `template → contrib → components` triad. Business layers import
only this module; concrete databases, brokers, telemetry SDKs, and DI wiring
live in `contrib` and `template`.

1. **Contracts over frameworks**: Small, orthogonal Go primitives instead of an
   application framework; zero lock-in to DI, ORM, broker, HTTP/RPC, or
   telemetry SDKs.
2. **Explicit failure semantics**: Separate retryable conflicts, permanent
   failures (`retry.ErrPermanent`), and unknown outcomes
   (`transaction.ErrOutcomeUnknown`); never blindly retry unknown effects.
3. **One kernel, one vocabulary**: Cross-cutting mechanics (`lifecycle`,
   `retry`, `observe`) live once in pure-stdlib L0 packages; business ports
   carry no `Close`/`Shutdown`; async packages share one vocabulary (`Kind`,
   `Handler`, `ErrPermanent`).
4. **Safe defaults, zero magic**: Constructors spawn no goroutines until
   `Start`/`Run`; retries require explicit predicates and default to jitter;
   avoid `init()` global registration (outside blank-imported `encoding/*`
   codecs).
5. **Pragmatic generics**: Keep non-generic `Handler` interfaces as the
   extension seam; offer single-type-parameter generic adapters and one-step
   binding for single-type event, message, and task handlers.
6. **Executable contracts**: Every `Store` interface ships with a `<pkg>test`
   in-memory store and `TestStore` conformance suite.

---

## 1. Directory Layout & Layering Model

Top-level packages are flat and capability-named (mirroring
`github.com/go-jimu/contrib` 1:1), with dependency direction enforced by
[architecture_test.go](../architecture_test.go) during `make test`.

```text
components/
├── architecture_test.go          # Enforces L2 -> L1 -> L0 layering & zero heavy SDKs
├── docs/
│   └── architecture.md           # This document
├── doc.go
├── README.md
├── CHANGELOG.md
├── AGENTS.md
├── Makefile
├── go.mod
├── go.sum
│
├── config/                       # [L1] Layered config load, merge, placeholders, watch
│   ├── env/
│   ├── file/
│   ├── inmem/
│   └── loader/
├── encoding/                     # [L0 core / L1 built-in codecs]
│   ├── json/
│   ├── proto/
│   ├── toml/
│   └── yaml/
├── event/                        # [L0] Pure domain event contracts (Event/Kind/Events/Handler/Dispatcher)
│   ├── inmem/                    # [L2] In-memory best-effort worker pool (lifecycle.Service)
│   └── outbox/                   # [L2] Transactional outbox + Relay (lifecycle.Runner)
│       ├── outboxtest/           # In-memory store + Store conformance suite
│       └── publish/              # [L2] Must-run event handler publishing a message keyed by its Delivery
├── fsm/                          # [L0] Polymorphic finite state machine
├── idempotency/                  # [L2] Write-endpoint idempotency state machine
│   └── idempotencytest/          # In-memory store + Store conformance suite
├── lifecycle/                    # [L0] Startup, two-phase shutdown, fatal escalation
├── logging/                      # [L1] log/slog helpers, ctx logger, slog.LogValuer error rendering
├── message/                      # [L2] Protobuf-first cross-boundary integration messages
│   └── inbox/                    # [L2] Transactional consumer deduplication (symmetric to outbox)
│       └── inboxtest/            # In-memory store + Store conformance suite
├── observe/                      # [L0] Zero-SDK trace propagation & semantic observation hooks
├── retry/                        # [L0] General-purpose backoff (with jitter) & conditional retry
├── sweep/                        # [L0] One pass over the items persisted state lists as due, each in isolation
├── task/                         # [L2] Provider-neutral background & periodic task contracts
├── transaction/                  # [L0] Local transaction boundary (Within / Detach / Hooks / Value)
│   └── transactiontest/          # In-memory driver
└── validation/                   # [L0] Specification & Notification helpers
```

### Dependency Rules (Machine-Checked by `architecture_test.go`)

```mermaid
flowchart TD
    L2["L2 · Async Collaboration & Transactional Reliability<br/>event/inmem, event/outbox, event/outbox/publish, message, message/inbox, task, idempotency"]
    L1["L1 · Foundation Runtime<br/>logging, encoding/*, config/*"]
    L0["L0 · Pure stdlib Kernel & Domain Primitives<br/>lifecycle, retry, sweep, observe, transaction, event, fsm, validation, encoding"]

    L2 --> L1
    L2 --> L0
    L1 --> L0
```

- **L0 pure-stdlib rule**: L0 non-test packages import **only Go standard library
  packages** and stay independent of each other (except `transactiontest` →
  `transaction`).
- **One-way layering**: `L0` never imports `L1`/`L2`; `L1` never imports `L2`;
  `L2` sideways edges are allowlisted (`event/outbox/outboxtest` →
  `event/outbox`, `event/outbox/publish` → `event/outbox` & `message`,
  `message/inbox` → `message`, `message/inbox/inboxtest` →
  `message` & `message/inbox`, `idempotency/idempotencytest` → `idempotency`).
- **Zero heavy SDK redline**: non-test code never imports (directly or transitively)
  `go.opentelemetry.io/*`, `github.com/prometheus/*`, `database/sql`,
  `xorm.io/*`, `github.com/twmb/franz-go/*`, `github.com/hibiken/asynq`,
  `go.uber.org/fx`, `net/http`, `google.golang.org/grpc`, `connectrpc.com/*`,
  or archived `github.com/pkg/errors`.

### Mirror with `github.com/go-jimu/contrib`

| `components` contract | `contrib` adapter |
|---|---|
| `components/config` | `contrib/config/{apollo,etcd,kubernetes,nacos}` |
| `components/transaction` | `contrib/transaction/xorm` |
| `components/event/outbox` | `contrib/event/outbox/xorm` |
| `components/message` | `contrib/message/kafka` |
| `components/message/inbox` | `contrib/message/inbox/xorm` |
| `components/idempotency` | `contrib/idempotency/xorm` |
| `components/task` | `contrib/task/asynq` |

---

## 2. Cross-Package Vocabulary Alignment

| Dimension | Legacy | Unified v1.0 |
|---|---|---|
| Namespace | `ddd/event`, `ddd/event/outbox`, `ddd/message` | `event`, `event/inmem`, `event/outbox`, `message`, `message/inbox` |
| Logging | `sloghelper` (`NewLog`, mutable `ErrorKey`, `pkg/errors`) | `logging` (`New`, `const ErrorKey`, `ErrorAttr`, `pkg/errors` removed) |
| Background tasks | `taskqueue` (`TaskType`, `Processor`, `ErrSkipRetry`, `NewJSONTask`, `PeriodicTask`) | `task` (`Kind`, `Handler`, `ErrPermanent`, `NewJSON`, `Periodic`) |
| Routing key | `event.Kind`, `message.Kind`, `taskqueue.TaskType` | Unified **`Kind`** |
| Handler contract | `event.Handler`, `outbox.Handler`, `message.Handler`, `taskqueue.Processor` | Unified **`Handler`** (`Handle`) |
| Permanent failure | `outbox.ErrPermanent`, `message.ErrPermanent`, `taskqueue.ErrSkipRetry` | Unified **`ErrPermanent`** aliased to `retry.ErrPermanent` (`errors.Is` interoperable) |
| Lifecycle | `event.Dispatcher.Close`, `outbox.Close`, `message.Runner`, `taskqueue.Runner`/`Worker` | Unified **`lifecycle.Service`** and **`lifecycle.Runner`**; business ports carry no `Close` |
| Trace & metrics | `outbox.WithTrace`, `event.WithContextFactory`, `kafka.WithRecordContext`/`WithErrorObserver` | Unified **`observe.Propagator`** and **`observe.Observer`** |
| Backoff & retry | Hand-rolled loops across `config`, `outbox`, `kafka`, and business callers | Unified **`retry.Backoff`** (with jitter) and **`retry.Do`/`DoValue`** |

---

## 3. L0 Core Contracts

### 3.1 `retry` (go-jimu/components#102)

General-purpose, pure-stdlib backoff and predicate-driven conditional retry.

```go
package retry

var (
    ErrPermanent   = errors.New("permanent failure")
    ErrNoPredicate = errors.New("retry: retry predicate is required")
    ErrNilFunc     = errors.New("retry: function is nil")
)

func Permanent(err error) error
func IsPermanent(err error) bool

type Backoff interface {
    Next(attempt int) time.Duration // 1-indexed attempt
}
type BackoffFunc func(attempt int) time.Duration

type Jitter int
const (
    JitterFull  Jitter = iota // default: [0, delay]
    JitterEqual               // [delay/2, delay]
    JitterNone                // deterministic delay
)

type ExponentialConfig struct {
    Min    time.Duration     // default 100ms
    Max    time.Duration     // default 30s
    Factor float64           // default 2.0
    Jitter Jitter            // default JitterFull
    Rand   func(n int64) int64
}

func Exponential(cfg ExponentialConfig) Backoff
type ConstantConfig struct {
    Delay  time.Duration
    Jitter Jitter
    Rand   func(n int64) int64
}
func Constant(cfg ConstantConfig) Backoff

type Attempt struct {
    Number int
    Err    error
    Delay  time.Duration
}

func WithMaxAttempts(n int) Option            // default 3 (n >= 1)
func WithUnlimitedAttempts() Option           // bound via ctx / WithMaxElapsed
func WithMaxElapsed(d time.Duration) Option
func WithBackoff(b Backoff) Option            // default Exponential(ExponentialConfig{})
func WithIf(pred func(error) bool) Option     // required (or WithErrors)
func WithErrors(targets ...error) Option
func WithOnRetry(fn func(Attempt)) Option

func Do(ctx context.Context, fn func(context.Context) error, opts ...Option) error
func DoValue[T any](ctx context.Context, fn func(context.Context) (T, error), opts ...Option) (T, error)
```

Safety rules:
- `Do` / `DoValue` return `ErrNoPredicate` unless `WithIf` or `WithErrors` is
  explicitly provided; callers never blindly retry `transaction.ErrOutcomeUnknown`.
- Any error matching `ErrPermanent` stops retries immediately even if the
  predicate returns true.
- `Backoff` is pure (no sleep side effects), so `config` watcher retries,
  `event/outbox` `NextAttemptAt` scheduling, and broker consumers reuse the
  same jittered algorithm.

### 3.2 `lifecycle` (go-jimu/components#103)

Uniform startup, two-phase graceful shutdown, and fatal-error escalation
without coupling to any DI container.

```go
package lifecycle

var (
    ErrAlreadyRunning = errors.New("lifecycle: already running")
    ErrStopped        = errors.New("lifecycle: already stopped")
    ErrNilRunner      = errors.New("lifecycle: runner is nil")
    ErrNilService     = errors.New("lifecycle: service is nil")
    // ErrUnexpectedExit: a component stopped serving before Shutdown without
    // an error (Run returned nil, or an Exiter exited with nil ExitErr).
    ErrUnexpectedExit = errors.New("lifecycle: exited before shutdown")
)

// A supervisor needs three signals: Start succeeded or failed, Shutdown
// drained, and the component stopped serving on its own. A component picks
// one model and gets all three.
type Service interface {
    Start(ctx context.Context) error // returns once serving, or the setup error
    Shutdown(ctx context.Context) error
}
type Exiter interface { // optional on Service: background work can stop on its own
    Exited() <-chan struct{}
    ExitErr() error
}

type Runner interface {
    Run(ctx context.Context) error // any return before Shutdown is an exit
    Shutdown(ctx context.Context) error
}
type Readier interface { // optional on Runner: Run sets up before it serves
    Ready() <-chan struct{}
}

// Gate coordinates two-phase shutdown between Run and Shutdown:
//   - stopCtx cancels when Shutdown begins or Run's ctx ends (stop taking work);
//   - workCtx keeps Run's values, not its cancellation, so in-flight work
//     finishes; it is canceled only when Shutdown's ctx expires or Run exits.
type Gate struct { /* ... */ }
func (g *Gate) Begin(ctx context.Context) (stopCtx, workCtx context.Context, done func(), err error)
func (g *Gate) Shutdown(ctx context.Context) error
func (g *Gate) Ready() <-chan struct{}
func (g *Gate) MarkReady()
func (g *Gate) Stopped() bool

// Adapt wraps a Runner as a Service that implements Exiter (for uber/fx hooks
// or lifecycle.Group). Start waits for a Readier, and fails if Run returns
// first; an exit after Start escalates through WithOnFatal (nil as
// ErrUnexpectedExit); a Run error during draining is returned by Shutdown.
func Adapt(name string, runner Runner, opts ...AdaptOption) Service
func WithOnFatal(fn func(name string, err error)) AdaptOption
func WithRunContext(fn func() context.Context) AdaptOption

// Group starts entries in order, rolls back partial startups, shuts down in
// reverse order (LIFO), and fails when a Runner or an Exiter Service stops
// serving on its own. Group.Run(signalCtx) is the process entry: ending its
// ctx shuts down within WithShutdownTimeout. A failed Start is terminal.
// Group is also an Exiter and a Readier, so nested Groups escalate.
func NewGroup(opts ...GroupOption) *Group
func WithShutdownTimeout(d time.Duration) GroupOption
func WithGroupOnFatal(fn func(name string, err error)) GroupOption
func (g *Group) Add(name string, svc Service) error
func (g *Group) AddRunner(name string, runner Runner, opts ...AdaptOption) error
func (g *Group) Start(ctx context.Context) error
func (g *Group) Shutdown(ctx context.Context) error
func (g *Group) Run(ctx context.Context) error
```

### 3.3 `observe` (go-jimu/components#101)

Zero-SDK-dependency propagation, semantic observation hooks, and canonical
attribute names.

```go
package observe

// Carrier structurally satisfies OpenTelemetry's propagation.TextMapCarrier
// without importing any OpenTelemetry package.
type Carrier map[string]string
func (c Carrier) Get(key string) string
func (c Carrier) Set(key, value string)
func (c Carrier) Keys() []string
func (c Carrier) Clone() Carrier

type Propagator interface {
    Inject(ctx context.Context, carrier Carrier)
    Extract(ctx context.Context, carrier Carrier) context.Context
}
func NewPropagator(inject func(context.Context, Carrier), extract func(context.Context, Carrier) context.Context) Propagator
func NopPropagator() Propagator
func MultiPropagator(propagators ...Propagator) Propagator
func Inject(ctx context.Context, propagator Propagator, carrier Carrier)
func Extract(ctx context.Context, propagator Propagator, carrier Carrier) context.Context

type Operation struct {
    Component, Action string // ComponentMessage, ActionHandle, ...
    Role              Role   // RoleInternal (zero), RoleProducer, RoleConsumer
    // Kind, Handler, Queue, Scope: few values, metric labels.
    // Key, ID, Attempt: one piece of work, spans and logs only.
    Kind, Key, ID, Handler, Queue, Scope string
    Attempt int
}

// AttrKeys names Kind, Key, ID, and Handler for op.Component (event_kind,
// message_id, ...), so Observer adapters hardcode no component.
type AttrKeys struct{ Kind, Key, ID, Handler string }
func (op Operation) AttrKeys() AttrKeys

type Outcome string // success, retried, permanent, dropped, duplicate, conflict, panic, lease_lost, error
type Result struct {
    Outcome  Outcome
    Err      error
    Duration time.Duration
    Final    bool
}

type Observer interface {
    Start(ctx context.Context, op Operation) (context.Context, func(Result))
}
type ObserverFunc func(ctx context.Context, op Operation) (context.Context, func(Result))
func NopObserver() Observer
func MultiObserver(observers ...Observer) Observer
func Start(ctx context.Context, observer Observer, op Operation) (context.Context, func(Result))
```

### 3.4 `sweep` (go-jimu/jimu#72)

One pass over the items persisted state lists as due, each in isolation.

```go
package sweep

var ErrNilFunc = errors.New("sweep: function is nil")

type Failures struct {
    Listed int      // items due listed
    Errs   []error  // each failed item's error, in listing order
}

func WithConcurrency(n int) Option  // default 1

func Each[T any](ctx context.Context, due func(context.Context) ([]T, error), work func(context.Context, T) error, opts ...Option) error
```

A loop that commits once for each item is recoverable only when something
persisted says which items are left. `sweep.Each` is the form for the case
where the caller's own state says so: `due` reads it, and `work` changes it
so the item is no longer listed. It keeps no record of its own, so the
conditions it relies on are the caller's, stated in the package doc: `work`
takes its item out of what `due` lists, `work` is idempotent, and the sweep
runs again. When no persisted state lists the items left, as with the items
of one request or one event, the caller enqueues a `task` for each instead.

Safety rules:
- `due` is called once per sweep, and its error is returned without calling
  `work`.
- An item's failure never stops the other items; every failure is returned
  together as `*Failures`, which `errors.Is`/`errors.As` look through.
- When `ctx` ends, no further item starts; started items finish before
  `Each` returns, with or without `WithConcurrency`.
- `Each` starts goroutines only while it runs and returns after all of them.

---

## 4. Async Ergonomics & Generic Adapters (go-jimu/components#99)

Boundary rule across all async packages: **single-type event, message, and
task handlers prefer the single-type-parameter generic adapter and one-step
binding helper; multi-kind aggregators (projectors, forwarders, generic
middleware) implement the non-generic `Handler` interface directly.** No multi-parameter pointer tricks,
no `init()` global registration.

- **`event`**: `event.NewHandler[E event.Event](fn func(context.Context, E)) (Handler, error)` (accepts both `E` and `*E` at dispatch) and `event.Bind[E event.Event](sub Subscriber, fn func(context.Context, E)) error`; `Subscriber.Subscribe(Handler) error`.
- **`event/outbox`**:
  - `outbox.NewHandler[E event.Event](name string, fn func(context.Context, E) error, opts ...HandlerOption) (Handler, error)`
  - `outbox.Bind[E event.Event](ob *Outbox, name string, fn func(context.Context, E) error, opts ...HandlerOption) error` (idempotent registration when same `Kind` binds the same Go type; `ErrDuplicateKind` on conflicting Go type)
  - `outbox.HandleFunc`, `outbox.Middleware`, `outbox.Chain`, `outbox.WithMiddleware`.
- **`message`**:
  - `message.NewHandler[P proto.Message](fn func(context.Context, Message, P) error, opts ...HandlerOption) (Handler, error)` (`WithKind`, `WithMiddleware`; validates concrete protobuf pointer at construction; rejects unexpected runtime type with `ErrPermanent`)
  - `message.Bind[P proto.Message](registry *PayloadRegistry, subscriber Subscriber, fn func(context.Context, Message, P) error, opts ...HandlerOption) error`
  - `message.WithTrace`, `message.PropagatingPublisher` (producer), `message.Propagating` (consumer), `message.Observing`.
- **`task`**:
  - `task.RegisterSchema[T any](r *SchemaRegistry, def Definition) error` (`T` is a concrete non-pointer value type; allocates `new(T)` cleanly for both JSON structs and protobuf structs)
  - `task.NewHandler[T any](kind Kind, fn func(context.Context, Task, *T) error, opts ...HandlerOption) (Handler, error)` (`WithDecodeCodec`, `WithMiddleware`)
  - `task.Bind[T any](registry *SchemaRegistry, registrar Registrar, def Definition, fn func(context.Context, Task, *T) error, opts ...HandlerOption) error`
  - `task.WithTrace`, `task.PropagatingEnqueuer` (producer), `task.Propagating` (consumer), `task.Observing`.

---

## 5. Transactional Reliability Closure (go-jimu/components#100)

Around `transaction.Manager`, three symmetric primitives close the write-side
and read-side reliability loop, each with a `<pkg>test` in-memory store and
`TestStore` conformance suite; `event/outbox/publish` joins the outbox to a
consumer's inbox:

| Pattern | Package | Responsibility |
|---|---|---|
| Transactional Outbox | `event/outbox` (+ `outboxtest`) | Record must-run domain events atomically with aggregate writes and relay them after commit |
| Reliable Publish | `event/outbox/publish` | Bind a must-run event handler that publishes an integration message whose ID is the event's `Delivery` key, so every Relay retry publishes the same message |
| Transactional Inbox | `message/inbox` (+ `inboxtest`) | Deduplicate `(consumer, message_id)` inside the consumer's local transaction (`Within`, `JoinTx`, `Middleware`, `lifecycle.Runner` purge) |
| Write Idempotency | `idempotency` (+ `idempotencytest`) | Lease-fenced `in_progress` → `completed` response snapshot state machine with SHA-256 request `Fingerprint` (`Execute`, `ExecuteWithin`, `Do`, `DoWithin`, `lifecycle.Runner` purge) |

### Key Safety Invariants

The package documentation holds each rule; these are the ones the design
rests on:

- **`event/outbox/publish`**: the message ID is the `Delivery` key and
  `Outgoing` has no ID field, so every Relay retry of an event publishes the
  same message, and an Inbox drops the repeats and nothing else. `translate`
  is a plain function of the stored event, and a zero `OccurredAt` fails the
  record instead of taking the time of each attempt.
- **`message/inbox`**: `Store.Record` and `fn` share one transaction, and
  `ErrDuplicate` leaves it committable. `JoinTx` reports the duplicate so the
  use case skips its later writes, and its error fails the whole use case:
  on PostgreSQL a failed statement aborts the transaction, which is why
  `WithinOrJoin` stays off `transaction.Transactor` ("Repositories" in
  `transaction`).
- **`idempotency`**: `fn` runs under a deadline no later than its lease, and
  an unknown outcome holds the lease: the record is replayed if the write
  committed and reclaimed after the lease expires if it did not ("Leases" in
  `idempotency`). `ExecuteWithin` / `DoWithin` commit `Store.Complete` with
  the business writes. The lease and the `Execute` / `Do` snapshot commit on
  their own through `transaction.Detach`, which leaves the caller's
  transaction behind but keeps the trace, logger, deadline, and cancellation
  ("Independent work" in `transaction`), so a caller's rollback never erases
  the evidence of an external call.
