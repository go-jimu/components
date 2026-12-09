# AGENTS.md

Verify changes with `make test`, `make benchmark extend=-benchtime=1x`, and `make lint` (`architecture_test.go` and `.golangci.yml` enforce layering, dependency redlines, and style). Read `docs/architecture.md`, `go doc -all <pkg>`, and `<pkg>/example_test.go` before editing a package.

## Design intent

`go-jimu/components` is the provider-neutral contract and runtime-primitive layer of the `template → contrib → components` triad. Application code depends on this repository alone; concrete brokers, ORMs, telemetry SDKs, and DI wiring stay outside in `contrib` and `template`.

## Principles

- **Contracts over frameworks**: Ship small, orthogonal Go primitives rather than an application framework. Never couple packages to a DI container, web/RPC stack, ORM, broker, or telemetry SDK.
- **Explicit failure semantics**: Keep transient conflicts, permanent failures (`retry.ErrPermanent`), and unknown outcomes (`transaction.ErrOutcomeUnknown`) distinct. Never blindly retry unknown errors or silently drop failures.
- **One kernel, one vocabulary**: Reuse `lifecycle`, `retry`, and `observe` instead of inventing package-local lifecycle, backoff, or trace hooks; keep `Close`/`Shutdown` off application-facing ports; speak one vocabulary (`Kind`, `Handler`, `ErrPermanent`) across async packages.
- **Safe defaults, zero magic**: Constructors start no background goroutines until `Start`/`Run`; retries require explicit predicates and jitter by default; avoid `init()` registration (except explicit blank-imported codecs in `encoding/*`).
- **Pragmatic generics**: Preserve non-generic `Handler` interfaces for multi-kind event, message, and task handlers and middleware; add single-type-parameter generic adapters and one-step binding for single-type cases without complex type gymnastics.
- **Executable contracts**: Pair every persistence `Store` interface with a `<pkg>test` in-memory store and `TestStore` conformance suite so downstream adapters are verified against the exact contract.
