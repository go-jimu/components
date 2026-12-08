package outbox_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/outbox"
	"github.com/go-jimu/components/event/outbox/outboxtest"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/retry"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

type conflictingOrderPaid struct {
	ID string `json:"id"`
}

func (conflictingOrderPaid) Kind() event.Kind { return "order.paid" }

func TestRegisterIdempotentSameTypeAndRejectsConflict(t *testing.T) {
	reg := outbox.NewRegistry()
	if err := outbox.Register[OrderPaid](reg); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	if err := outbox.Register[OrderPaid](reg); err != nil {
		t.Fatalf("repeat Register same type: %v", err)
	}
	if err := outbox.Register[conflictingOrderPaid](reg); !errors.Is(err, outbox.ErrDuplicateKind) {
		t.Fatalf("Register conflicting type = %v, want ErrDuplicateKind", err)
	}
}

func TestTypedNewHandlerAndOneStepSubscribe(t *testing.T) {
	driver := &transactiontest.Driver{}
	manager, err := transaction.NewManager(driver)
	if err != nil {
		t.Fatal(err)
	}
	reg := outbox.NewRegistry()
	store := &outboxtest.Store{Manager: manager}

	var mu sync.Mutex
	var outcomes []observe.Outcome
	obs := observe.ObserverFunc(func(ctx context.Context, _ observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(res observe.Result) {
			mu.Lock()
			outcomes = append(outcomes, res.Outcome)
			mu.Unlock()
		}
	})

	ob, err := outbox.New(store, reg,
		outbox.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		outbox.WithPollInterval(5*time.Millisecond),
		outbox.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: time.Millisecond, Jitter: retry.JitterNone})),
		outbox.WithObserver(obs),
	)
	if err != nil {
		t.Fatal(err)
	}

	var mwCalls []string
	mw := func(next outbox.HandleFunc) outbox.HandleFunc {
		return func(ctx context.Context, e event.Event) error {
			mu.Lock()
			mwCalls = append(mwCalls, string(e.Kind()))
			mu.Unlock()
			return next(ctx, e)
		}
	}

	gotA := make(chan string, 1)
	gotB := make(chan string, 1)
	// Two separate handlers both one-step subscribe to OrderPaid without pre-registering.
	if err := outbox.Bind(ob, "handler-a", func(_ context.Context, e OrderPaid) error {
		gotA <- e.OrderID
		return nil
	}, outbox.WithMiddleware(mw)); err != nil {
		t.Fatalf("Subscribe handler-a: %v", err)
	}
	if err := outbox.Bind(ob, "handler-b", func(_ context.Context, e OrderPaid) error {
		gotB <- e.OrderID
		return nil
	}); err != nil {
		t.Fatalf("Subscribe handler-b: %v", err)
	}
	// Subscribing a conflicting Go type with the same Kind fails immediately.
	if err := outbox.Bind(ob, "handler-conflict", func(_ context.Context, _ conflictingOrderPaid) error {
		return nil
	}); !errors.Is(err, outbox.ErrDuplicateKind) {
		t.Fatalf("Subscribe conflicting type = %v, want ErrDuplicateKind", err)
	}

	runDone := make(chan error, 1)
	go func() { runDone <- ob.Run(context.Background()) }()
	t.Cleanup(func() {
		if err := ob.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
		if err := <-runDone; err != nil {
			t.Errorf("Run: %v", err)
		}
	})

	err = manager.Within(context.Background(), func(ctx context.Context) error {
		return ob.Dispatch(ctx, OrderPaid{OrderID: "ord-99"})
	})
	if err != nil {
		t.Fatalf("Within: %v", err)
	}

	select {
	case id := <-gotA:
		if id != "ord-99" {
			t.Fatalf("handler-a got %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for handler-a")
	}
	select {
	case id := <-gotB:
		if id != "ord-99" {
			t.Fatalf("handler-b got %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for handler-b")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(mwCalls) != 1 || mwCalls[0] != "order.paid" {
		t.Fatalf("middleware calls = %v, want [order.paid]", mwCalls)
	}
	if len(outcomes) < 2 {
		t.Fatalf("observer outcomes = %v, want at least 2", outcomes)
	}
}

func TestNewHandlerValidationAndTypeMismatch(t *testing.T) {
	if _, err := outbox.NewHandler("", func(context.Context, OrderPaid) error { return nil }); !errors.Is(err, outbox.ErrInvalidHandler) {
		t.Fatalf("empty name = %v, want ErrInvalidHandler", err)
	}
	if _, err := outbox.NewHandler[OrderPaid]("h", nil); !errors.Is(err, outbox.ErrNilHandler) {
		t.Fatalf("nil fn = %v, want ErrNilHandler", err)
	}
	if _, err := outbox.NewHandler("h", func(context.Context, pointerValidated) error { return nil }); !errors.Is(err, outbox.ErrInvalidEvent) {
		t.Fatalf("pointer-only Validate = %v, want ErrInvalidEvent", err)
	}
	h, err := outbox.NewHandler("h", func(context.Context, OrderPaid) error { return nil })
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	// Passing wrong concrete Go type returns ErrPermanent (unified with retry.ErrPermanent).
	err = h.Handle(context.Background(), conflictingOrderPaid{ID: "x"})
	if !errors.Is(err, outbox.ErrPermanent) || !errors.Is(err, retry.ErrPermanent) {
		t.Fatalf("mismatch err = %v, want ErrPermanent", err)
	}
}

type retryCaptureStore struct {
	*outboxtest.Store
	retried chan time.Time
}

func (s retryCaptureStore) Retry(ctx context.Context, lease outbox.Lease, nextAttemptAt time.Time, cause string) error {
	err := s.Store.Retry(ctx, lease, nextAttemptAt, cause)
	if err == nil {
		select {
		case s.retried <- nextAttemptAt:
		default:
		}
	}
	return err
}

// Intent: when a slow handler expires its lease (not a Shutdown interruption),
// retry must honor WithBackoff instead of resetting delay to 0.
func TestLeaseExpirationHonorsBackoff(t *testing.T) {
	driver := &transactiontest.Driver{}
	manager, err := transaction.NewManager(driver)
	if err != nil {
		t.Fatal(err)
	}
	reg := outbox.NewRegistry()
	baseStore := &outboxtest.Store{Manager: manager}
	retried := make(chan time.Time, 1)
	store := retryCaptureStore{Store: baseStore, retried: retried}
	ob, err := outbox.New(store, reg,
		outbox.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		outbox.WithLease(25*time.Millisecond),
		outbox.WithPollInterval(time.Hour),
		outbox.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: time.Hour, Jitter: retry.JitterNone})),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := outbox.Bind(ob, "slow-handler", func(ctx context.Context, _ OrderPaid) error {
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}

	runDone := make(chan error, 1)
	go func() { runDone <- ob.Run(context.Background()) }()
	t.Cleanup(func() {
		if err := ob.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
		if err := <-runDone; err != nil {
			t.Errorf("Run: %v", err)
		}
	})

	if err := manager.Within(context.Background(), func(ctx context.Context) error {
		return ob.Dispatch(ctx, OrderPaid{OrderID: "slow-1"})
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case nextAt := <-retried:
		if remaining := time.Until(nextAt); remaining < 30*time.Minute {
			t.Fatalf("NextAttemptAt scheduled in %v, want ~1h backoff", remaining)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for lease-expired handler to record backoff retry")
	}

	// Claiming right now must return nothing because NextAttemptAt is ~1h away.
	claimed, err := baseStore.Claim(context.Background(), outbox.ClaimRequest{
		Handlers:   []string{"slow-handler"},
		Owner:      "peer",
		Now:        time.Now(),
		LeaseUntil: time.Now().Add(time.Minute),
		Limit:      10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 0 {
		t.Fatalf("claimed %d records immediately after lease expiry, want 0", len(claimed))
	}
}

type unsubscribedEvent struct {
	ID string `json:"id"`
}

func (unsubscribedEvent) Kind() event.Kind { return "order.unsubscribed" }

func TestSubscribeRollsBackRegistryOnDuplicateHandler(t *testing.T) {
	reg := outbox.NewRegistry()
	ob, err := outbox.New(&outboxtest.Store{}, reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := outbox.Bind(ob, "dup-name", func(context.Context, OrderPaid) error { return nil }); err != nil {
		t.Fatalf("first Subscribe: %v", err)
	}
	err = outbox.Bind(ob, "dup-name", func(context.Context, unsubscribedEvent) error { return nil })
	if !errors.Is(err, outbox.ErrDuplicateHandler) {
		t.Fatalf("duplicate Subscribe = %v, want ErrDuplicateHandler", err)
	}
	if reg.Registered(unsubscribedEvent{}.Kind()) {
		t.Fatal("failed Subscribe left unsubscribedEvent registered in Registry")
	}
}

type leaseLostRetryStore struct {
	*outboxtest.Store
}

func (s leaseLostRetryStore) Retry(context.Context, outbox.Lease, time.Time, string) error {
	return outbox.ErrLeaseLost
}

func TestLeaseLostOnRetryDoesNotDoubleCountHandleAction(t *testing.T) {
	driver := &transactiontest.Driver{}
	manager, err := transaction.NewManager(driver)
	if err != nil {
		t.Fatal(err)
	}
	reg := outbox.NewRegistry()
	store := leaseLostRetryStore{Store: &outboxtest.Store{Manager: manager}}

	var mu sync.Mutex
	var ops []observe.Operation
	obs := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(observe.Result) {
			mu.Lock()
			ops = append(ops, op)
			mu.Unlock()
		}
	})

	ob, err := outbox.New(store, reg,
		outbox.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		outbox.WithObserver(obs),
		outbox.WithPollInterval(time.Hour),
	)
	if err != nil {
		t.Fatal(err)
	}
	handled := make(chan struct{}, 1)
	if err := outbox.Bind(ob, "retry-lost", func(context.Context, OrderPaid) error {
		select {
		case handled <- struct{}{}:
		default:
		}
		return errors.New("boom")
	}); err != nil {
		t.Fatal(err)
	}

	runDone := make(chan error, 1)
	go func() { runDone <- ob.Run(context.Background()) }()
	t.Cleanup(func() {
		if err := ob.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
		if err := <-runDone; err != nil {
			t.Errorf("Run: %v", err)
		}
	})

	if err := manager.Within(context.Background(), func(ctx context.Context) error {
		return ob.Dispatch(ctx, OrderPaid{OrderID: "ll-1"})
	}); err != nil {
		t.Fatal(err)
	}
	<-handled
	// Wait briefly for o.retry -> store.Retry(ErrLeaseLost) to finish.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(ops)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(ops) < 2 {
		t.Fatalf("ops = %+v, want at least 2 observations", ops)
	}
	if ops[0].Action != observe.ActionHandle || ops[1].Action != observe.ActionRetry {
		t.Fatalf("ops actions = [%q, %q], want [\"handle\", \"retry\"]", ops[0].Action, ops[1].Action)
	}
	// handle continues the dispatcher's trace; retry stores its outcome.
	if ops[0].Role != observe.RoleConsumer || ops[1].Role != observe.RoleInternal {
		t.Fatalf("ops roles = [%v, %v], want [consumer, internal]", ops[0].Role, ops[1].Role)
	}
}
