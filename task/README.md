# task

`task` holds provider-neutral background task contracts. The rules live in the
package documentation, which `go doc -all github.com/go-jimu/components/task`
prints: task handler outcomes and `ErrPermanent`, middleware order, enqueue
policy, task IDs and `ErrDuplicate`, periodic tasks, and typed schema binding.
This README walks through the code and holds the provider adapter checklist;
`example_test.go` runs each pattern.

## Typed task handler & one-step binding

Define a payload struct and bind schema + typed task handler in one step:

```go
type WelcomeEmail struct {
	UserID string `json:"user_id"`
}

registry := task.NewSchemaRegistry()
router := task.NewRouter()
def := task.Definition{Kind: "email.welcome", Queue: "mailers"}

err := task.Bind(registry, router, def, func(ctx context.Context, t task.Task, payload *WelcomeEmail) error {
	return sendWelcomeEmail(ctx, payload.UserID)
})
```

For task handlers that need raw `Task` access or custom routing, implement
`Handler` on a struct or use `NewRawHandler`. `ExampleHandler` shows a struct
task handler with `DecodeProto` and `ErrPermanent`.

Create the envelope at the application boundary:

```go
t, err := registry.NewJSON(
	WelcomeEmail{UserID: "user-1"},
	task.WithID("welcome-email:user-1"),
	task.WithTrace(ctx, propagator),
)
```

For protobuf, use the generated struct type (`T`, non-pointer) with
`task.Bind[MyProto]`, `registry.NewProto`, and `DecodeProto`.

Submit it through a provider adapter that implements `Enqueuer`:

```go
err = enqueuer.Enqueue(ctx, t, task.WithMaxRetry(3), task.WithTimeout(time.Minute))
```

`ExampleWithID` treats an ID conflict (`ErrDuplicate`) as "already scheduled";
see "Task ID" in the package documentation.

## Periodic tasks

Build the task without an ID and give the policy relative timing only; see
"Periodic tasks" in the package documentation.

```go
t, err := task.NewJSON(
	task.Definition{Kind: "reports.generate_daily", Queue: "reports"},
	struct {
		Kind string `json:"kind"`
	}{Kind: "daily"},
)
schedule, err := task.CronSchedule("0 2 * * *", task.WithLocation("UTC"))
periodic, err := task.NewPeriodic(
	"reports.daily",
	schedule,
	t,
	task.WithMaxRetry(3),
	task.WithTimeout(2*time.Minute),
)
```

## Provider adapters

An adapter maps these contracts onto its system;
`github.com/go-jimu/contrib/task/asynq` is a complete one. Its documentation is
complete when it answers each item:

- [ ] How `Kind`, `Queue`, `ID`, `Headers`, `PayloadCodec`, and payload bytes
      are encoded.
- [ ] How long a task ID is retained, with ID conflicts returned as
      `ErrDuplicate`.
- [ ] How each enqueue option maps to provider options, including an unset
      `MaxRetry`, and which fields define `WithUnique` duplicates, returned as
      `ErrDuplicate`.
- [ ] How task handler errors are retried, skipped, dead-lettered, or
      recorded, and what `ErrPermanent` does.
- [ ] Which `ExecutionInfo` fields the worker supplies. Without `RetryCount`
      and `MaxRetry`, `Logging` logs every failure at Error.
- [ ] Whether task handlers and periodic tasks can be registered after the
      worker starts, and how duplicate periodic names are detected in one
      registrar.
- [ ] Which one of `lifecycle.Service` or `lifecycle.Runner` the worker and
      scheduler implement (never both), and how they report startup failure
      (`Start`'s error, or `lifecycle.Readier`), two-phase shutdown, and a
      runtime that stops on its own (`lifecycle.Exiter`, or `Run` returning).

The worker side wraps a `Router`: for each delivery it stores `ExecutionInfo`
in ctx, rebuilds the `Task`, and maps `ErrPermanent` to the provider's own
skip-retry error:

```go
func (w *Worker) Register(h task.Handler) error { return w.router.Register(h) }

func (w *Worker) handle(ctx context.Context, msg ProviderMessage) error {
	ctx = task.ContextWithExecutionInfo(ctx, task.NewExecutionInfo(
		task.WithExecutionTaskID(msg.ID),
		task.WithExecutionQueue(msg.Queue),
		task.WithExecutionRetryCount(msg.Retried),
		task.WithExecutionMaxRetry(msg.MaxRetry),
	))
	t, err := task.New(
		task.Definition{Kind: task.Kind(msg.Kind), Queue: msg.Queue},
		msg.Payload,
		task.WithPayloadCodec(msg.Codec), // carried beside the payload at enqueue
		task.WithHeaders(msg.Headers),
	)
	if err != nil {
		return err
	}
	err = w.router.Handle(ctx, t)
	if errors.Is(err, task.ErrPermanent) {
		return fmt.Errorf("%w: %w", provider.SkipRetry, err)
	}
	return err
}
```
