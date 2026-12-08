package inbox_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/message"
	"github.com/go-jimu/components/message/inbox"
	"github.com/go-jimu/components/message/inbox/inboxtest"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestInboxWithinAndMiddleware(t *testing.T) {
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	store := &inboxtest.Store{Manager: manager}

	var mu sync.Mutex
	var outcomes []observe.Outcome
	var ops []observe.Operation
	obs := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		mu.Lock()
		ops = append(ops, op)
		mu.Unlock()
		return ctx, func(res observe.Result) {
			mu.Lock()
			outcomes = append(outcomes, res.Outcome)
			mu.Unlock()
		}
	})

	ib, err := inbox.New(store, manager,
		inbox.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		inbox.WithObserver(obs),
	)
	if err != nil {
		t.Fatal(err)
	}

	reg := message.NewPayloadRegistry()
	router := message.NewRouter()
	var runs int
	failFirst := true
	if err := message.Bind(reg, router, func(ctx context.Context, _ message.Message, _ *wrapperspb.StringValue) error {
		// Verify we are inside the transaction opened by Inbox.Middleware.
		if _, txErr := manager.Current(ctx); txErr != nil {
			t.Errorf("expected active transaction in handler: %v", txErr)
		}
		if failFirst {
			failFirst = false
			return errors.New("transient failure")
		}
		runs++
		return nil
	}, message.WithMiddleware(ib.Middleware("notification.welcome"))); err != nil {
		t.Fatalf("Bind: %v", err)
	}

	kind := message.KindOf(&wrapperspb.StringValue{})
	msg, err := message.New(kind, wrapperspb.String("u-1"), message.WithID("msg-1"))
	if err != nil {
		t.Fatal(err)
	}

	// Attempt 1: handler fails -> inbox record rolls back.
	if err := router.Handle(context.Background(), msg); err == nil {
		t.Fatal("attempt 1 should fail")
	}
	if store.Count() != 0 {
		t.Fatalf("store count after rollback = %d, want 0", store.Count())
	}

	// Attempt 2: handler succeeds -> inbox record commits.
	if err := router.Handle(context.Background(), msg); err != nil {
		t.Fatalf("attempt 2: %v", err)
	}
	if runs != 1 || store.Count() != 1 {
		t.Fatalf("runs=%d count=%d, want 1, 1", runs, store.Count())
	}

	// Attempt 3: redelivery short-circuits cleanly without running handler again.
	if err := router.Handle(context.Background(), msg); err != nil {
		t.Fatalf("attempt 3 (duplicate): %v", err)
	}
	if runs != 1 {
		t.Fatalf("runs after duplicate = %d, want 1", runs)
	}

	mu.Lock()
	defer mu.Unlock()
	// The row of "Observation" in package observe.
	wantOp := observe.Operation{Component: observe.ComponentMessageInbox, Action: observe.ActionHandle, ID: "msg-1", Handler: "notification.welcome"}
	for _, op := range ops {
		if op != wantOp {
			t.Fatalf("op = %+v, want %+v", op, wantOp)
		}
	}
	want := []observe.Outcome{observe.OutcomeError, observe.OutcomeSuccess, observe.OutcomeDuplicate}
	if len(outcomes) != len(want) {
		t.Fatalf("outcomes = %v, want %v", outcomes, want)
	}
	for i := range want {
		if outcomes[i] != want[i] {
			t.Fatalf("outcomes[%d] = %v, want %v", i, outcomes[i], want[i])
		}
	}
}

func TestInboxJoinTx(t *testing.T) {
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	store := &inboxtest.Store{Manager: manager}
	ib, err := inbox.New(store, manager)
	if err != nil {
		t.Fatal(err)
	}

	// Calling JoinTx outside a transaction fails with ErrNoTransaction.
	if _, err := ib.JoinTx(context.Background(), "c", "m1", func(context.Context) error { return nil }); !errors.Is(err, transaction.ErrNoTransaction) {
		t.Fatalf("JoinTx outside tx = %v, want ErrNoTransaction", err)
	}

	// Calling JoinTx inside caller's Within works and deduplicates on redelivery.
	var count int
	for range 2 {
		err := manager.Within(context.Background(), func(txCtx context.Context) error {
			_, err := ib.JoinTx(txCtx, "consumer-a", "msg-1", func(context.Context) error {
				count++
				return nil
			})
			return err
		})
		if err != nil {
			t.Fatalf("Within/JoinTx: %v", err)
		}
	}
	if count != 1 {
		t.Fatalf("count = %d, want 1", count)
	}
}

func TestInboxValidationAndPanicObservation(t *testing.T) {
	if _, err := inbox.New(nil, nil); !errors.Is(err, inbox.ErrNilStore) {
		t.Fatalf("New nil store = %v, want ErrNilStore", err)
	}
	manager, _ := transaction.NewManager(&transactiontest.Driver{})

	var outcomes []observe.Outcome
	obs := observe.ObserverFunc(func(ctx context.Context, _ observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(res observe.Result) {
			outcomes = append(outcomes, res.Outcome)
		}
	})
	ib, _ := inbox.New(&inboxtest.Store{Manager: manager}, manager, inbox.WithObserver(obs))

	if _, err := ib.Within(context.Background(), "", "m1", func(context.Context) error { return nil }); !errors.Is(err, inbox.ErrEmptyConsumer) {
		t.Fatalf("empty consumer = %v, want ErrEmptyConsumer", err)
	}
	if _, err := ib.Within(context.Background(), "c", "", func(context.Context) error { return nil }); !errors.Is(err, inbox.ErrEmptyMessageID) {
		t.Fatalf("empty messageID = %v, want ErrEmptyMessageID", err)
	}
	if _, err := ib.Within(context.Background(), "c", "m1", nil); !errors.Is(err, inbox.ErrNilFunc) {
		t.Fatalf("nil fn = %v, want ErrNilFunc", err)
	}
	if _, err := ib.JoinTx(context.Background(), "", "m1", func(context.Context) error { return nil }); !errors.Is(err, inbox.ErrEmptyConsumer) {
		t.Fatalf("JoinTx empty consumer = %v", err)
	}
	if err := ib.Middleware("c")(nil)(context.Background(), message.Message{}); !errors.Is(err, message.ErrNilHandler) {
		t.Fatalf("Middleware nil next = %v, want ErrNilHandler", err)
	}

	// Permanent and conflict outcomes classify accurately.
	if _, err := ib.Within(context.Background(), "c", "perm-1", func(context.Context) error {
		return message.ErrPermanent
	}); !errors.Is(err, message.ErrPermanent) {
		t.Fatalf("permanent err = %v", err)
	}
	if _, err := ib.Within(context.Background(), "c", "conflict-1", func(context.Context) error {
		return transaction.ErrConflict
	}); !errors.Is(err, transaction.ErrConflict) {
		t.Fatalf("conflict err = %v", err)
	}

	// Panics inside Within and JoinTx close observation with OutcomePanic and re-panic.
	var rec1 any
	func() {
		defer func() { rec1 = recover() }()
		_, _ = ib.Within(context.Background(), "c", "panic-1", func(context.Context) error {
			panic("within-boom")
		})
	}()
	if rec1 != "within-boom" {
		t.Fatalf("Within recovered = %v, want within-boom", rec1)
	}

	var rec2 any
	func() {
		defer func() { rec2 = recover() }()
		_ = manager.Within(context.Background(), func(txCtx context.Context) error {
			_, err := ib.JoinTx(txCtx, "c", "panic-2", func(context.Context) error {
				panic("jointx-boom")
			})
			return err
		})
	}()
	if rec2 != "jointx-boom" {
		t.Fatalf("JoinTx recovered = %v, want jointx-boom", rec2)
	}

	want := []observe.Outcome{
		observe.OutcomePermanent,
		observe.OutcomeConflict,
		observe.OutcomePanic,
		observe.OutcomePanic,
	}
	if len(outcomes) != len(want) {
		t.Fatalf("outcomes = %v, want %v", outcomes, want)
	}
	for i := range want {
		if outcomes[i] != want[i] {
			t.Fatalf("outcomes[%d] = %v, want %v", i, outcomes[i], want[i])
		}
	}
}

func TestInboxRunPurgesAndShutsDown(t *testing.T) {
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	store := &inboxtest.Store{Manager: manager}
	now := time.Now()
	var clockMu sync.Mutex
	current := now

	ib, err := inbox.New(store, manager,
		inbox.WithRetention(time.Hour),
		inbox.WithPurgeInterval(5*time.Millisecond),
		inbox.WithClock(func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return current
		}),
		inbox.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Insert an old record.
	if _, err := ib.Within(context.Background(), "c", "old-msg", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if store.Count() != 1 {
		t.Fatalf("count = %d, want 1", store.Count())
	}

	// Advance clock past retention and run purge loop.
	clockMu.Lock()
	current = now.Add(2 * time.Hour)
	clockMu.Unlock()

	runDone := make(chan error, 1)
	go func() { runDone <- ib.Run(context.Background()) }()

	deadline := time.Now().Add(time.Second)
	for store.Count() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if store.Count() != 0 {
		t.Fatalf("old record was not purged; count = %d", store.Count())
	}

	if err := ib.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := <-runDone; err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Calling Run after Shutdown is a clean no-op.
	if err := ib.Run(context.Background()); err != nil {
		t.Fatalf("Run after Shutdown = %v, want nil", err)
	}
}
