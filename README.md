# go-jimu/components

[![Go Report Card](https://goreportcard.com/badge/github.com/go-jimu/components)](https://goreportcard.com/report/github.com/go-jimu/components)
[![codecov](https://codecov.io/gh/go-jimu/components/branch/master/graph/badge.svg?token=MF9UZOAMUN)](https://codecov.io/gh/go-jimu/components)
[![Go Reference](https://pkg.go.dev/badge/github.com/go-jimu/components.svg)](https://pkg.go.dev/github.com/go-jimu/components)
[![CI](https://github.com/go-jimu/components/actions/workflows/ci.yml/badge.svg)](https://github.com/go-jimu/components/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)

Provider-neutral Go contracts and runtime primitives for reliable backend services. Application and domain code import only this module; concrete databases, brokers, telemetry SDKs, and DI wiring live outside in [`go-jimu/contrib`](https://github.com/go-jimu/contrib) and [`go-jimu/template`](https://github.com/go-jimu/template).

## Why go-jimu/components

- **Contracts over frameworks** — Small, orthogonal Go primitives with zero lock-in to any DI container, ORM, broker, HTTP/RPC framework, or telemetry SDK.
- **Machine-enforced layering** — Dependencies flow strictly downward (`L2 → L1 → L0`) with a pure-stdlib L0 kernel, verified by [`architecture_test.go`](architecture_test.go) on every test run.
- **Explicit failure semantics** — Separates retryable conflicts (`transaction.ErrConflict`), permanent errors (`retry.ErrPermanent`), and unknown commit outcomes (`transaction.ErrOutcomeUnknown`).
- **Executable store contracts** — `event/outbox`, `message/inbox`, and `idempotency` each ship a `<pkg>test` in-memory store and a `TestStore` conformance suite for verifying real database adapters.

## Install

Requires **Go 1.26+**.

```sh
go get github.com/go-jimu/components
```

Import subpackages directly — the root package has no runtime API.

## Quick Start

### Transactional write with idempotency and outbox

Protect a write use case against client retries and `transaction.ErrOutcomeUnknown`, while recording domain events in the same local transaction:

```go
fp, err := idempotency.Fingerprint(cmd)
if err != nil {
	return OrderResult{}, err
}

req := idempotency.Request{Scope: "order.create", Key: reqKey, Fingerprint: fp}
res, replayed, err := idempotency.DoWithin(ctx, guard, req,
	func(txCtx context.Context) (OrderResult, error) {
		if err := repo.Save(txCtx, order); err != nil {
			return OrderResult{}, err
		}
		if err := dispatcher.DispatchAll(txCtx, order.Events.Drain()); err != nil {
			return OrderResult{}, err
		}
		return OrderResult{ID: order.ID}, nil
	},
)
```

### Typed consumer with transactional inbox and managed lifecycle

Bind a protobuf message handler in one step with trace extraction, observation hooks, and transactional deduplication, then supervise background runners with LIFO graceful shutdown:

```go
err := message.Bind(registry, subscriber,
	func(ctx context.Context, msg message.Message, p *orderv1.OrderCreatedV1) error {
		return billingRepo.RecordInvoice(ctx, p.GetOrderId())
	},
	message.WithMiddleware(
		message.Propagating(propagator),
		message.Observing(observer),
		inboxGuard.Middleware("billing.invoice"),
	),
)

group := lifecycle.NewGroup(lifecycle.WithShutdownTimeout(30 * time.Second))
_ = group.AddRunner("outbox-relay", ob)
_ = group.AddRunner("inbox-purge", inboxGuard)
_ = group.Run(ctx) // starts in order; drains in reverse (LIFO) on shutdown
```

## Architecture & Package Map

```text
L2  Async & Reliability   event/inmem · event/outbox · event/outbox/publish · message · message/inbox · idempotency · task
        │
L1  Foundation Runtime    logging · config/* · encoding/{json,proto,toml,yaml}
        │
L0  Pure-Stdlib Kernel    lifecycle · retry · sweep · observe · transaction · event · fsm · validation · encoding
```

See [`docs/architecture.md`](docs/architecture.md) for full layering rules, invariants, and cross-package vocabulary.

### Layer 0 — Pure stdlib kernel & domain primitives

| Package | Purpose | Highlights |
|---|---|---|
| [`lifecycle`](lifecycle) | Startup, graceful shutdown, fatal escalation | `Service`, `Runner`, two-phase `Gate`, `Adapt`, LIFO `Group` |
| [`retry`](retry) | Backoff with jitter & conditional retry | `Exponential` / `Constant` backoff (Full/Equal/None jitter), `Do`/`DoValue`, shared `ErrPermanent` |
| [`sweep`](sweep) | One pass over the items persisted state lists as due | `Each` runs each item in isolation, `WithConcurrency`, `*Failures` holds every failed item's error |
| [`observe`](observe) | Zero-SDK propagation & observation hooks | `Carrier`/`Propagator` (OTel `TextMapCarrier`-compatible), `Observer`, `Start`/`Inject`/`Extract`, `Attr*` |
| [`transaction`](transaction) | Local transaction boundary | `Manager.Within`/`WithinOrJoin`, hooks, tx-scoped `Value`, [`transactiontest`](transaction/transactiontest) |
| [`event`](event) | Same-context domain event contracts | `Event`, `Kind`, `Events`, `Dispatcher`, `Handler`, `NewHandler[E]` |
| [`fsm`](fsm) | Polymorphic finite state machine | Behavior-first state transitions ([walkthrough](fsm/README.md)) |
| [`validation`](validation) | Specification & notification helpers | Composable predicates and collected `ErrChain` |
| [`encoding`](encoding) | Codec registry contract | Format-neutral `Codec` registry ([walkthrough](encoding/README.md)) |

### Layer 1 — Foundation runtime

| Package | Purpose | Highlights |
|---|---|---|
| [`logging`](logging) | `log/slog` helpers & conventions | `New`, ctx storage, `slog.LogValuer` error rendering (`Error`), slog handler hooks |
| [`config`](config) | Layered config loading & hot reload | Merge, `${ENV:default}` placeholders, watch, typed `Scan` ([walkthrough](config/README.md)) |
| [`encoding/{json,proto,toml,yaml}`](encoding) | Built-in codecs | Explicit blank-import codec registration |

### Layer 2 — Async collaboration & transactional reliability

| Package | Purpose | Highlights |
|---|---|---|
| [`event/inmem`](event/inmem) | Best-effort in-process event dispatch | Per-key ordered worker pool implementing `lifecycle.Service` |
| [`event/outbox`](event/outbox) | Transactional outbox & relay | Atomic dispatch with aggregate writes, `Bind[E]`, `MarkDone`, [`outboxtest`](event/outbox/outboxtest) |
| [`event/outbox/publish`](event/outbox/publish) | Reliable message publishing | `Bind[E]` publishes an integration message keyed by its `Delivery`, the same on every retry |
| [`message`](message) | Cross-boundary integration messages | Protobuf-first DTOs, `NewHandler[P]`/`Bind[P]`, `Router`, middleware |
| [`message/inbox`](message/inbox) | Transactional consumer deduplication | `Within`/`JoinTx`/`Middleware`, retention purge, [`inboxtest`](message/inbox/inboxtest) |
| [`idempotency`](idempotency) | Write-endpoint idempotency guard | Lease-fenced snapshots, SHA-256 `Fingerprint`, `Do`/`DoWithin`, [`idempotencytest`](idempotency/idempotencytest) |
| [`task`](task) | Provider-neutral background tasks | `NewHandler[T]`/`Bind[T]`, `SchemaRegistry`, `Periodic`, middleware ([walkthrough](task/README.md)) |

## Ecosystem

| Repository | Role |
|---|---|
| [`go-jimu/components`](https://github.com/go-jimu/components) | Provider-neutral contracts and runtime primitives (this repo) |
| [`go-jimu/contrib`](https://github.com/go-jimu/contrib) | Independent technology adapters (xorm, Kafka, asynq, etcd, Nacos, Apollo, Kubernetes) |
| [`go-jimu/template`](https://github.com/go-jimu/template) | Executable DDD reference service wiring `components` and `contrib` together |

## Documentation & Verification

Each package documents its full contract in `doc.go` (`go doc github.com/go-jimu/components/<pkg>`) and runnable usage in `example_test.go`. Release history lives in [`CHANGELOG.md`](CHANGELOG.md).

Run tests, benchmarks, and linter locally:

```sh
make test
make benchmark extend=-benchtime=1x
make lint
```

## License

Licensed under the [Apache License 2.0](LICENSE).
