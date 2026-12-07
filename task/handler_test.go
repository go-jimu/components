package task_test

import (
	"context"
	"errors"
	"testing"

	testdata "github.com/go-jimu/components/encoding/testdata"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/retry"
	"github.com/go-jimu/components/task"
)

type taskTraceKey struct{}

func TestRegisterSchemaNewHandlerAndBind(t *testing.T) {
	reg := task.NewSchemaRegistry()
	router := task.NewRouter()
	def := task.Definition{Kind: "email.welcome.v1", Queue: "mailers"}

	var gotUser string
	if err := task.Bind(reg, router, def, func(_ context.Context, _ task.Task, p *welcomeEmail) error {
		gotUser = p.UserID
		return nil
	}); err != nil {
		t.Fatalf("Bind: %v", err)
	}

	tsk, err := reg.NewJSON(welcomeEmail{UserID: "u-42"})
	if err != nil {
		t.Fatalf("NewJSON: %v", err)
	}
	if err := router.Handle(context.Background(), tsk); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gotUser != "u-42" {
		t.Fatalf("gotUser = %q, want u-42", gotUser)
	}

	// Protobuf concrete struct also works cleanly via new(T) without copying MessageState.
	protoDef := task.Definition{Kind: "model.index.v1", Queue: "indexers"}
	var gotName string
	if err := task.Bind(reg, router, protoDef, func(_ context.Context, _ task.Task, p *testdata.TestModel) error {
		gotName = p.GetName()
		return nil
	}); err != nil {
		t.Fatalf("Bind proto: %v", err)
	}
	protoTask, err := reg.NewProto(&testdata.TestModel{Id: 1, Name: "alpha"})
	if err != nil {
		t.Fatalf("NewProto: %v", err)
	}
	if err := router.Handle(context.Background(), protoTask); err != nil {
		t.Fatalf("Handle proto: %v", err)
	}
	if gotName != "alpha" {
		t.Fatalf("gotName = %q, want alpha", gotName)
	}
}

func TestTypedHandlerValidationAndDecodePermanent(t *testing.T) {
	reg := task.NewSchemaRegistry()
	router := task.NewRouter()
	def := task.Definition{Kind: "email.welcome.v1"}

	if err := task.RegisterSchema[*welcomeEmail](reg, def); !errors.Is(err, task.ErrInvalidPayloadType) {
		t.Fatalf("pointer T = %v, want ErrInvalidPayloadType", err)
	}
	if _, err := task.NewHandler[any]("k", func(context.Context, task.Task, *any) error { return nil }); !errors.Is(err, task.ErrInvalidPayloadType) {
		t.Fatalf("interface T = %v, want ErrInvalidPayloadType", err)
	}
	if _, err := task.NewHandler("", func(context.Context, task.Task, *welcomeEmail) error { return nil }); !errors.Is(err, task.ErrEmptyKind) {
		t.Fatalf("empty kind = %v, want ErrEmptyKind", err)
	}
	if _, err := task.NewHandler[welcomeEmail]("k", nil); !errors.Is(err, task.ErrNilHandler) {
		t.Fatalf("nil fn = %v, want ErrNilHandler", err)
	}
	if err := task.Bind(nil, router, def, func(context.Context, task.Task, *welcomeEmail) error { return nil }); !errors.Is(err, task.ErrNilRegistry) {
		t.Fatalf("nil registry = %v, want ErrNilRegistry", err)
	}
	if err := task.Bind(reg, nil, def, func(context.Context, task.Task, *welcomeEmail) error { return nil }); !errors.Is(err, task.ErrNilRegistrar) {
		t.Fatalf("nil registrar = %v, want ErrNilRegistrar", err)
	}

	// Malformed payload decodes as ErrPermanent (unified with retry.ErrPermanent).
	h, err := task.NewHandler("email.welcome.v1", func(context.Context, task.Task, *welcomeEmail) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	badTask, err := task.New(def, []byte("{not-json"), task.WithPayloadCodec(task.JSONCodec))
	if err != nil {
		t.Fatal(err)
	}
	err = h.Handle(context.Background(), badTask)
	if !errors.Is(err, task.ErrPermanent) || !errors.Is(err, retry.ErrPermanent) {
		t.Fatalf("bad JSON err = %v, want ErrPermanent", err)
	}
}

func TestTaskTracePropagationAndObservingMiddleware(t *testing.T) {
	prop := observe.PropagatorFunc{
		InjectFunc: func(ctx context.Context, c observe.Carrier) {
			if id, ok := ctx.Value(taskTraceKey{}).(string); ok {
				c.Set("traceparent", id)
			}
		},
		ExtractFunc: func(ctx context.Context, c observe.Carrier) context.Context {
			if id := c.Get("traceparent"); id != "" {
				return context.WithValue(ctx, taskTraceKey{}, id)
			}
			return ctx
		},
	}

	var outcomes []observe.Outcome
	obs := observe.ObserverFunc(func(ctx context.Context, _ observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(res observe.Result) {
			outcomes = append(outcomes, res.Outcome)
		}
	})

	reg := task.NewSchemaRegistry()
	router := task.NewRouter()
	def := task.Definition{Kind: "email.welcome.v1", Queue: "mailers"}

	var seenTrace any
	if err := task.Bind(reg, router, def, func(ctx context.Context, _ task.Task, p *welcomeEmail) error {
		seenTrace = ctx.Value(taskTraceKey{})
		switch p.UserID {
		case "retry":
			return errors.New("temporary smtp error")
		case "panic":
			panic("boom")
		case "perm":
			return retry.Permanent(errors.New("bounced"))
		default:
			return nil
		}
	}, task.WithMiddleware(task.Propagating(prop), task.Observing(obs), task.Recover())); err != nil {
		t.Fatalf("Bind: %v", err)
	}

	pubCtx := context.WithValue(context.Background(), taskTraceKey{}, "00-task-trace-7")
	okTask, err := reg.NewJSON(welcomeEmail{UserID: "ok"}, task.WithTrace(pubCtx, prop))
	if err != nil {
		t.Fatal(err)
	}
	if err := router.Handle(context.Background(), okTask); err != nil {
		t.Fatalf("Handle ok: %v", err)
	}
	if seenTrace != "00-task-trace-7" {
		t.Fatalf("seenTrace = %v, want 00-task-trace-7", seenTrace)
	}

	retryCtx := task.ContextWithExecutionInfo(context.Background(), task.NewExecutionInfo(
		task.WithExecutionRetryCount(0),
		task.WithExecutionMaxRetry(3),
	))
	retryTask, _ := reg.NewJSON(welcomeEmail{UserID: "retry"})
	_ = router.Handle(retryCtx, retryTask)

	panicTask, _ := reg.NewJSON(welcomeEmail{UserID: "panic"})
	_ = router.Handle(retryCtx, panicTask)

	permTask, _ := reg.NewJSON(welcomeEmail{UserID: "perm"})
	_ = router.Handle(retryCtx, permTask)

	want := []observe.Outcome{
		observe.OutcomeSuccess,
		observe.OutcomeRetried,
		observe.OutcomePanic,
		observe.OutcomePermanent,
	}
	if len(outcomes) != len(want) {
		t.Fatalf("outcomes = %v, want %v", outcomes, want)
	}
	for i := range want {
		if outcomes[i] != want[i] {
			t.Fatalf("outcomes[%d] = %v, want %v (all: %v)", i, outcomes[i], want[i], outcomes)
		}
	}
}
