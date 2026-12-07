# components

[![Go Report Card](https://goreportcard.com/badge/github.com/go-jimu/components)](https://goreportcard.com/report/github.com/go-jimu/components) 
[![codecov](https://codecov.io/gh/go-jimu/components/branch/master/graph/badge.svg?token=MF9UZOAMUN)](https://codecov.io/gh/go-jimu/components)
[![Go Reference](https://pkg.go.dev/badge/github.com/go-jimu/components.svg)](https://pkg.go.dev/github.com/go-jimu/components)
[![CI](https://github.com/go-jimu/components/actions/workflows/ci.yml/badge.svg)](https://github.com/go-jimu/components/actions/workflows/ci.yml)

This module is a provider-neutral Go component library. Import subpackages
directly; the root package has no runtime API.

Dependencies flow strictly downward (`L2 → L1 → L0`), enforced by
`architecture_test.go`. L0 packages depend only on the Go standard library; no
package imports telemetry, database, broker, or DI SDKs. See
[`docs/architecture.md`](docs/architecture.md) for the full architecture and
contract overview.

## Package map

### Layer 0 — Pure stdlib primitives & domain contracts

| Need | Package | Notes |
|---|---|---|
| Uniform background startup, two-phase shutdown, and fatal escalation | `github.com/go-jimu/components/lifecycle` | `Service`, `Runner`, reusable `Gate`, `Adapt`, and LIFO `Group`. |
| Backoff with jitter and predicate-driven conditional retry | `github.com/go-jimu/components/retry` | Pure `Backoff` calculators (`Exponential`, `Constant`, Full/Equal/None jitter), `Do`/`DoValue`, and shared `ErrPermanent`. |
| Zero-SDK trace propagation and semantic observation hooks | `github.com/go-jimu/components/observe` | `Carrier`/`Propagator`, `Observer` (`Start -> end`), and canonical `Attr*` keys. |
| Run a use case in one local transaction | `github.com/go-jimu/components/transaction` | One `Manager` per database carries the transaction in ctx; `transaction/transactiontest` provides an in-memory driver. |
| Same bounded-context domain event contracts | `github.com/go-jimu/components/event` | `Event`, `Kind`, `Events`, `Dispatcher`, `Handler`, and `NewHandler[E]`. |
| Model polymorphic states | `github.com/go-jimu/components/fsm` | State polymorphism; behavior first, transition second. Walkthrough in [`fsm/README.md`](fsm/README.md). |
| Notification/specification validation helpers | `github.com/go-jimu/components/validation` | Specification combinators and error notification collection. |
| Codec registry contract | `github.com/go-jimu/components/encoding` | Blank import `encoding/json`, `encoding/yaml`, `encoding/toml`, or `encoding/proto` to register built-in codecs. |

### Layer 1 — Foundation runtime

| Need | Package | Notes |
|---|---|---|
| `log/slog` helpers and conventions | `github.com/go-jimu/components/logging` | Logger construction (`New`), ctx storage, `oops` error rendering (`Error`), and handler hooks. |
| Load, merge, watch, and scan configuration | `github.com/go-jimu/components/config` | Application code starts at `config/loader`. See [`config/README.md`](config/README.md). |
| Built-in codec implementations | `github.com/go-jimu/components/encoding/{json,proto,toml,yaml}` | Register codecs with `encoding`. |

### Layer 2 — Async collaboration & transactional reliability

| Need | Package | Notes |
|---|---|---|
| In-memory best-effort domain event dispatch | `github.com/go-jimu/components/event/inmem` | Worker pool ordered per key; implements `lifecycle.Service`. |
| Must-run domain event handlers (transactional outbox) | `github.com/go-jimu/components/event/outbox` | Records events in the use case's transaction and runs them after commit via `lifecycle.Runner`. `outboxtest` provides an in-memory store and conformance suite. |
| Cross-boundary integration messages | `github.com/go-jimu/components/message` | Protobuf-first message DTOs, `NewHandler[P]`/`Bind[P]`, routing, and middleware. |
| Transactional consumer deduplication (inbox) | `github.com/go-jimu/components/message/inbox` | Atomically deduplicates `(consumer, message_id)` inside the consumer's local transaction. `inboxtest` provides an in-memory store and conformance suite. |
| Write-endpoint idempotency state machine | `github.com/go-jimu/components/idempotency` | Lease-fenced `in_progress` → `completed` snapshots, request fingerprints, and `transaction.ErrOutcomeUnknown` safety. `idempotencytest` provides an in-memory store and conformance suite. |
| Provider-neutral background task contracts | `github.com/go-jimu/components/task` | Task envelopes, typed handlers (`NewHandler[T]`/`Bind[T]`), routing, schedules, and middleware. Walkthrough in [`task/README.md`](task/README.md). |

Each package's `doc.go` states its contract, and `example_test.go` shows the
usage shape. `CHANGELOG.md` lists the changes of each release.

## Verification

Run the repository test suite and linter with:

```sh
make test
make lint
```
