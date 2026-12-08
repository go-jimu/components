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
	prop := observe.NewPropagator(
		func(ctx context.Context, c observe.Carrier) {
			if id, ok := ctx.Value(taskTraceKey{}).(string); ok {
				c.Set("traceparent", id)
			}
		},
		func(ctx context.Context, c observe.Carrier) context.Context {
			if id := c.Get("traceparent"); id != "" {
				return context.WithValue(ctx, taskTraceKey{}, id)
			}
			return ctx
		},
	)

	var outcomes []observe.Outcome
	var ops []observe.Operation
	obs := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		ops = append(ops, op)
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
	// The row of "Observation" in package observe; ID and Attempt come from
	// the ExecutionInfo this call does not carry.
	if len(ops) != 1 || ops[0].Component != observe.ComponentTask || ops[0].Action != observe.ActionHandle ||
		ops[0].Role != observe.RoleConsumer || ops[0].Kind != "email.welcome.v1" || ops[0].Queue != "mailers" {
		t.Fatalf("ops = %+v, want one task handle consumer of email.welcome.v1 on mailers", ops)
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

type alternatePayload struct {
	Code string `json:"code"`
}

func TestTaskCodecValidationAndNoSilentJSONFallback(t *testing.T) {
	def := task.Definition{Kind: "email.welcome.v1", Queue: "mailers"}

	if _, err := task.NewHandler("k", func(context.Context, task.Task, *welcomeEmail) error { return nil }, task.WithDecodeCodec("unknown")); !errors.Is(err, task.ErrUnknownPayloadCodec) {
		t.Fatalf("unknown WithDecodeCodec = %v, want ErrUnknownPayloadCodec", err)
	}
	if _, err := task.NewHandler("k", func(context.Context, task.Task, *welcomeEmail) error { return nil }, task.WithDecodeCodec("   ")); !errors.Is(err, task.ErrEmptyPayloadCodec) {
		t.Fatalf("empty WithDecodeCodec = %v, want ErrEmptyPayloadCodec", err)
	}

	rawTask, err := task.New(def, []byte(`{"user_id":"u-9"}`))
	if err != nil {
		t.Fatal(err)
	}
	if rawTask.Definition() != def {
		t.Fatalf("Definition() = %+v, want %+v", rawTask.Definition(), def)
	}

	// Without WithDecodeCodec and without WithPayloadCodec on the task, Handle must
	// fail explicitly instead of silently guessing JSON.
	hNoCodec, err := task.NewHandler(def.Kind, func(context.Context, task.Task, *welcomeEmail) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := hNoCodec.Handle(context.Background(), rawTask); !errors.Is(err, task.ErrEmptyPayloadCodec) {
		t.Fatalf("Handle without codec = %v, want ErrEmptyPayloadCodec", err)
	}

	// Explicit WithDecodeCodec overrides missing task PayloadCodec.
	var gotID string
	hJSON, err := task.NewHandler(def.Kind, func(_ context.Context, _ task.Task, p *welcomeEmail) error {
		gotID = p.UserID
		return nil
	}, task.WithDecodeCodec(task.JSONCodec))
	if err != nil {
		t.Fatal(err)
	}
	if err := hJSON.Handle(context.Background(), rawTask); err != nil {
		t.Fatalf("Handle with explicit codec: %v", err)
	}
	if gotID != "u-9" {
		t.Fatalf("gotID = %q, want u-9", gotID)
	}

	// Typed-nil target must be rejected as ErrNilDecodeTarget.
	var typedNil *welcomeEmail
	if err := task.DecodeJSON(rawTask, typedNil); !errors.Is(err, task.ErrNilDecodeTarget) {
		t.Fatalf("DecodeJSON typed-nil = %v, want ErrNilDecodeTarget", err)
	}

	// DecodeProto smoke check.
	protoTask, err := task.NewProto(def, &testdata.TestModel{Id: 7, Name: "p"})
	if err != nil {
		t.Fatal(err)
	}
	var decoded testdata.TestModel
	if err := task.DecodeProto(protoTask, &decoded); err != nil {
		t.Fatalf("DecodeProto: %v", err)
	}
	if decoded.GetName() != "p" {
		t.Fatalf("DecodeProto name = %q, want p", decoded.GetName())
	}
}

func TestTaskBindAtomicityAndDuplicateKind(t *testing.T) {
	reg := task.NewSchemaRegistry()
	router := task.NewRouter()
	def := task.Definition{Kind: "email.welcome.v1", Queue: "mailers"}

	// Pre-register schema, then Bind the exact same kind & Go type (idempotent).
	if err := task.RegisterSchema[welcomeEmail](reg, def); err != nil {
		t.Fatalf("RegisterSchema: %v", err)
	}
	if err := task.Bind(reg, router, def, func(context.Context, task.Task, *welcomeEmail) error { return nil }); err != nil {
		t.Fatalf("Bind idempotent: %v", err)
	}

	// Binding a different Go type under the same Kind must return ErrDuplicateKind
	// without overwriting the existing schema.
	if err := task.Bind(reg, router, def, func(context.Context, task.Task, *alternatePayload) error { return nil }); !errors.Is(err, task.ErrDuplicateKind) {
		t.Fatalf("conflicting Bind = %v, want ErrDuplicateKind", err)
	}
	resolved, err := reg.Resolve(def.Kind)
	if err != nil {
		t.Fatalf("Resolve after conflict: %v", err)
	}
	if _, ok := resolved.(*welcomeEmail); !ok {
		t.Fatalf("Resolve type = %T, want *welcomeEmail", resolved)
	}

	// If registrar rejects registration, Bind must roll back any newly inserted schema.
	rawDef := task.Definition{Kind: "raw.only.v1"}
	if err := router.Register(task.NewRawHandler(rawDef.Kind, func(context.Context, task.Task) error { return nil })); err != nil {
		t.Fatalf("Register raw: %v", err)
	}
	if err := task.Bind(reg, router, rawDef, func(context.Context, task.Task, *alternatePayload) error { return nil }); !errors.Is(err, task.ErrDuplicateHandler) {
		t.Fatalf("Bind over raw handler = %v, want ErrDuplicateHandler", err)
	}
	if _, err := reg.Resolve(rawDef.Kind); !errors.Is(err, task.ErrUnknownKind) {
		t.Fatalf("Resolve rolled-back kind = %v, want ErrUnknownKind", err)
	}
	if _, err := reg.DefinitionOf(alternatePayload{}); !errors.Is(err, task.ErrUnknownPayloadType) {
		t.Fatalf("DefinitionOf rolled-back type = %v, want ErrUnknownPayloadType", err)
	}
}

func TestTaskObservingClosesSpanOnUnrecoveredPanicAndNopPropagating(t *testing.T) {
	var gotRes observe.Result
	var ended bool
	obs := observe.ObserverFunc(func(ctx context.Context, _ observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(res observe.Result) {
			ended = true
			gotRes = res
		}
	})

	h := task.ChainFunc(func(context.Context, task.Task) error {
		panic("unrecovered-task-panic")
	}, task.Propagating(nil), task.Propagating(observe.NopPropagator()), task.Observing(obs))

	tsk, _ := task.New(task.Definition{Kind: "panic.v1"}, nil)
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = h(context.Background(), tsk)
	}()

	if recovered != "unrecovered-task-panic" {
		t.Fatalf("recovered = %v, want unrecovered-task-panic", recovered)
	}
	if !ended || gotRes.Outcome != observe.OutcomePanic || !gotRes.Final {
		t.Fatalf("ended=%v res=%+v, want ended=true OutcomePanic Final=true", ended, gotRes)
	}

	if err := task.Propagating(observe.NopPropagator())(nil)(context.Background(), tsk); !errors.Is(err, task.ErrNilHandler) {
		t.Fatalf("nop Propagating nil next = %v, want ErrNilHandler", err)
	}
	if err := task.Observing(obs)(nil)(context.Background(), tsk); !errors.Is(err, task.ErrNilHandler) {
		t.Fatalf("Observing nil next = %v, want ErrNilHandler", err)
	}
}
