package idempotency_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/idempotency"
	"github.com/go-jimu/components/idempotency/idempotencytest"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

type createUserCmd struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

type createUserRes struct {
	UserID string `json:"user_id"`
}

func TestDoWithinSuccessReplayAndFingerprintMismatch(t *testing.T) {
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	store := &idempotencytest.Store{Manager: manager}

	var outcomes []observe.Outcome
	var ops []observe.Operation
	obs := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		ops = append(ops, op)
		return ctx, func(res observe.Result) {
			outcomes = append(outcomes, res.Outcome)
		}
	})

	guard, err := idempotency.New(store, idempotency.WithTransactor(manager),
		idempotency.WithOwner("pod-1"),
		idempotency.WithObserver(obs),
		idempotency.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	)
	if err != nil {
		t.Fatal(err)
	}

	fpA, err := idempotency.Fingerprint(createUserCmd{Email: "a@example.com", Name: "Alice"})
	if err != nil {
		t.Fatal(err)
	}
	fpB, err := idempotency.Fingerprint(createUserCmd{Email: "b@example.com", Name: "Bob"})
	if err != nil {
		t.Fatal(err)
	}

	runs := 0
	res1, replayed1, err := idempotency.DoWithin(context.Background(), guard, idempotency.Request{Scope: "user.create", Key: "req-1", Fingerprint: fpA},
		func(txCtx context.Context) (createUserRes, error) {
			if _, txErr := manager.Current(txCtx); txErr != nil {
				t.Errorf("expected live tx inside DoWithin: %v", txErr)
			}
			runs++
			return createUserRes{UserID: "usr-1"}, nil
		},
	)
	if err != nil || replayed1 || res1.UserID != "usr-1" || runs != 1 {
		t.Fatalf("first DoWithin = (%+v, %v, %v) runs=%d", res1, replayed1, err, runs)
	}

	// Retry with same key and fingerprint replays cached response without re-running fn.
	res2, replayed2, err := idempotency.DoWithin(context.Background(), guard, idempotency.Request{Scope: "user.create", Key: "req-1", Fingerprint: fpA},
		func(context.Context) (createUserRes, error) {
			runs++
			return createUserRes{UserID: "usr-2"}, nil
		},
	)
	if err != nil || !replayed2 || res2.UserID != "usr-1" || runs != 1 {
		t.Fatalf("replay DoWithin = (%+v, %v, %v) runs=%d", res2, replayed2, err, runs)
	}

	// Reusing same key with different request fingerprint fails with ErrFingerprintMismatch.
	_, _, err = idempotency.DoWithin(context.Background(), guard, idempotency.Request{Scope: "user.create", Key: "req-1", Fingerprint: fpB},
		func(context.Context) (createUserRes, error) {
			runs++
			return createUserRes{}, nil
		},
	)
	if !errors.Is(err, idempotency.ErrFingerprintMismatch) {
		t.Fatalf("mismatch err = %v, want ErrFingerprintMismatch", err)
	}

	// The row of "Observation" in package observe.
	wantOp := observe.Operation{Component: observe.ComponentIdempotency, Action: observe.ActionExecute, Scope: "user.create", Key: "req-1"}
	if len(ops) == 0 || ops[0] != wantOp {
		t.Fatalf("ops = %+v, want first %+v", ops, wantOp)
	}
	want := []observe.Outcome{observe.OutcomeSuccess, observe.OutcomeDuplicate, observe.OutcomeConflict}
	if len(outcomes) != len(want) {
		t.Fatalf("outcomes = %v, want %v", outcomes, want)
	}
	for i := range want {
		if outcomes[i] != want[i] {
			t.Fatalf("outcomes[%d] = %v, want %v", i, outcomes[i], want[i])
		}
	}
}

func TestDoWithinReleasesOnKnownErrorAndPreservesOnErrOutcomeUnknown(t *testing.T) {
	t.Run("known rollback error releases lease for immediate retry", func(t *testing.T) {
		manager, _ := transaction.NewManager(&transactiontest.Driver{})
		store := &idempotencytest.Store{Manager: manager}
		guard, _ := idempotency.New(store, idempotency.WithTransactor(manager))

		boom := errors.New("validation failed")
		_, _, err := idempotency.DoWithin(context.Background(), guard, idempotency.Request{Scope: "order.create", Key: "req-1", Fingerprint: "fp-1"},
			func(context.Context) (createUserRes, error) {
				return createUserRes{}, boom
			},
		)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want boom", err)
		}
		if store.Count() != 0 {
			t.Fatalf("store count after known error = %d, want 0 (released)", store.Count())
		}

		// Immediate retry succeeds.
		res, replayed, err := idempotency.DoWithin(context.Background(), guard, idempotency.Request{Scope: "order.create", Key: "req-1", Fingerprint: "fp-1"},
			func(context.Context) (createUserRes, error) {
				return createUserRes{UserID: "ok"}, nil
			},
		)
		if err != nil || replayed || res.UserID != "ok" {
			t.Fatalf("retry = (%+v, %v, %v)", res, replayed, err)
		}
	})

	t.Run("commit the driver reports rolled back releases lease", func(t *testing.T) {
		deferred := errors.New("deferred constraint violated at commit")
		driver := &transactiontest.Driver{}
		driver.FailNextCommit(errors.Join(transactiontest.ErrRolledBack, deferred))
		manager, _ := transaction.NewManager(driver)
		store := &idempotencytest.Store{Manager: manager}
		guard, _ := idempotency.New(store, idempotency.WithTransactor(manager))

		_, _, err := idempotency.DoWithin(context.Background(), guard, idempotency.Request{Scope: "order.create", Key: "req-rolled-back", Fingerprint: "fp-1"},
			func(context.Context) (createUserRes, error) {
				return createUserRes{UserID: "u-1"}, nil
			},
		)
		if !errors.Is(err, deferred) || errors.Is(err, transaction.ErrOutcomeUnknown) {
			t.Fatalf("err = %v, want the commit error without ErrOutcomeUnknown", err)
		}
		if store.Count() != 0 {
			t.Fatalf("store count after rolled-back commit = %d, want 0 (released)", store.Count())
		}
	})

	t.Run("ErrOutcomeUnknown does NOT release lease", func(t *testing.T) {
		commitErr := errors.New("connection reset after commit")
		driver := &transactiontest.Driver{}
		driver.FailNextCommit(commitErr)
		manager, _ := transaction.NewManager(driver)
		store := &idempotencytest.Store{Manager: manager}

		var mu sync.Mutex
		now := time.Now()
		guard, _ := idempotency.New(store, idempotency.WithTransactor(manager),
			idempotency.WithLease(30*time.Second),
			idempotency.WithClock(func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			}),
		)

		_, _, err := idempotency.DoWithin(context.Background(), guard, idempotency.Request{Scope: "order.create", Key: "req-unknown", Fingerprint: "fp-1"},
			func(context.Context) (createUserRes, error) {
				return createUserRes{UserID: "u-1"}, nil
			},
		)
		if !errors.Is(err, transaction.ErrOutcomeUnknown) {
			t.Fatalf("err = %v, want ErrOutcomeUnknown", err)
		}
		// Record MUST remain (not released!) while lease is active.
		if store.Count() != 1 {
			t.Fatalf("store count after ErrOutcomeUnknown = %d, want 1", store.Count())
		}

		// Immediate retry sees ErrInProgress while lease holds.
		_, _, err = idempotency.DoWithin(context.Background(), guard, idempotency.Request{Scope: "order.create", Key: "req-unknown", Fingerprint: "fp-1"},
			func(context.Context) (createUserRes, error) {
				return createUserRes{UserID: "u-2"}, nil
			},
		)
		if !errors.Is(err, idempotency.ErrInProgress) {
			t.Fatalf("immediate retry = %v, want ErrInProgress", err)
		}

		// Once lease expires, retry reclaims and completes cleanly.
		mu.Lock()
		now = now.Add(time.Minute)
		mu.Unlock()
		res, replayed, err := idempotency.DoWithin(context.Background(), guard, idempotency.Request{Scope: "order.create", Key: "req-unknown", Fingerprint: "fp-1"},
			func(context.Context) (createUserRes, error) {
				return createUserRes{UserID: "u-2"}, nil
			},
		)
		if err != nil || replayed || res.UserID != "u-2" {
			t.Fatalf("after lease expiry = (%+v, %v, %v)", res, replayed, err)
		}
	})
}

func TestDoNonTransactionalAndConcurrentInProgress(t *testing.T) {
	store := &idempotencytest.Store{}
	guard, err := idempotency.New(store)
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, _, execErr := idempotency.Do(context.Background(), guard, idempotency.Request{Scope: "charge", Key: "k-1", Fingerprint: "fp"}, func(context.Context) (string, error) {
			close(entered)
			<-release
			return "ch_123", nil
		})
		done <- execErr
	}()

	<-entered
	// Concurrent caller receives ErrInProgress.
	if _, _, err := idempotency.Do(context.Background(), guard, idempotency.Request{Scope: "charge", Key: "k-1", Fingerprint: "fp"}, func(context.Context) (string, error) {
		return "ch_dup", nil
	}); !errors.Is(err, idempotency.ErrInProgress) {
		t.Fatalf("concurrent call = %v, want ErrInProgress", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first call = %v", err)
	}

	got, replayed, err := idempotency.Do(context.Background(), guard, idempotency.Request{Scope: "charge", Key: "k-1", Fingerprint: "fp"}, func(context.Context) (string, error) {
		return "ch_other", nil
	})
	if err != nil || !replayed || got != "ch_123" {
		t.Fatalf("replay = (%q, %v, %v), want (ch_123, true, nil)", got, replayed, err)
	}
}

func TestGuardRunPurgesExpired(t *testing.T) {
	store := &idempotencytest.Store{}
	var mu sync.Mutex
	now := time.Now()

	guard, err := idempotency.New(store,
		idempotency.WithTTL(time.Hour),
		idempotency.WithPurgeInterval(5*time.Millisecond),
		idempotency.WithClock(func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}),
		idempotency.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := guard.Execute(context.Background(), idempotency.Request{Scope: "s", Key: "k1", Fingerprint: "f"}, func(context.Context) ([]byte, error) {
		return []byte("v"), nil
	}); err != nil {
		t.Fatal(err)
	}
	if store.Count() != 1 {
		t.Fatalf("count = %d, want 1", store.Count())
	}

	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()

	runDone := make(chan error, 1)
	go func() { runDone <- guard.Run(context.Background()) }()

	deadline := time.Now().Add(time.Second)
	for store.Count() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if store.Count() != 0 {
		t.Fatalf("expired record not purged; count = %d", store.Count())
	}
	if err := guard.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := <-runDone; err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Run after Shutdown returns nil cleanly.
	if err := guard.Run(context.Background()); err != nil {
		t.Fatalf("Run after Shutdown = %v, want nil", err)
	}
}

func TestGuardValidationAndFingerprint(t *testing.T) {
	if _, err := idempotency.New(nil); !errors.Is(err, idempotency.ErrNilStore) {
		t.Fatalf("New(nil) = %v, want ErrNilStore", err)
	}
	store := &idempotencytest.Store{}
	guard, _ := idempotency.New(store)
	if _, _, err := guard.Execute(context.Background(), idempotency.Request{Scope: "", Key: "k", Fingerprint: "f"}, func(context.Context) ([]byte, error) { return nil, nil }); !errors.Is(err, idempotency.ErrEmptyScope) {
		t.Fatalf("empty scope = %v", err)
	}
	if _, _, err := guard.Execute(context.Background(), idempotency.Request{Scope: "s", Key: "", Fingerprint: "f"}, func(context.Context) ([]byte, error) { return nil, nil }); !errors.Is(err, idempotency.ErrEmptyKey) {
		t.Fatalf("empty key = %v", err)
	}
	if _, _, err := guard.Execute(context.Background(), idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"}, nil); !errors.Is(err, idempotency.ErrNilFunc) {
		t.Fatalf("nil fn = %v", err)
	}
	if _, _, err := guard.ExecuteWithin(context.Background(), idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"}, func(context.Context) ([]byte, error) { return nil, nil }); !errors.Is(err, idempotency.ErrNilTransactor) {
		t.Fatalf("nil tx = %v", err)
	}
	if _, _, err := idempotency.Do(context.Background(), nil, idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"}, func(context.Context) (string, error) { return "", nil }); !errors.Is(err, idempotency.ErrNilGuard) {
		t.Fatalf("Do nil guard = %v, want ErrNilGuard", err)
	}
	if _, _, err := idempotency.DoWithin(context.Background(), nil, idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"}, func(context.Context) (string, error) { return "", nil }); !errors.Is(err, idempotency.ErrNilGuard) {
		t.Fatalf("DoWithin nil guard = %v, want ErrNilGuard", err)
	}
	if _, _, err := idempotency.Do[string](context.Background(), guard, idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"}, nil); !errors.Is(err, idempotency.ErrNilFunc) {
		t.Fatalf("Do nil fn = %v, want ErrNilFunc", err)
	}
	if _, _, err := idempotency.DoWithin[string](context.Background(), guard, idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"}, nil); !errors.Is(err, idempotency.ErrNilFunc) {
		t.Fatalf("DoWithin nil fn = %v, want ErrNilFunc", err)
	}
	if idempotency.StatusInProgress.String() != "in_progress" || idempotency.StatusCompleted.String() != "completed" || idempotency.Status(99).String() != "unknown" {
		t.Fatal("unexpected status string")
	}

	fp1, err := idempotency.Fingerprint(map[string]int{"b": 2, "a": 1})
	if err != nil {
		t.Fatal(err)
	}
	fp2, err := idempotency.Fingerprint(map[string]int{"a": 1, "b": 2})
	if err != nil {
		t.Fatal(err)
	}
	if fp1 == "" || fp1 != fp2 {
		t.Fatalf("deterministic map fingerprints differ: %q vs %q", fp1, fp2)
	}
	if _, err := idempotency.Fingerprint(make(chan int)); err == nil {
		t.Fatal("expected error marshaling unsupported channel type")
	}
}

func TestGuardPastClockDoesNotPrematurelyCancelWorkCtx(t *testing.T) {
	manager, _ := transaction.NewManager(&transactiontest.Driver{})
	store := &idempotencytest.Store{Manager: manager}
	// Deterministic past clock (year 2020) must NOT cause workCtx to expire immediately!
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	guard, _ := idempotency.New(store, idempotency.WithTransactor(manager),
		idempotency.WithLease(5*time.Second),
		idempotency.WithTTL(time.Second), // TTL < lease tests acquireExpiresAt clamping
		idempotency.WithClock(func() time.Time { return past }),
	)

	_, _, err := guard.Execute(context.Background(), idempotency.Request{Scope: "s", Key: "past-exec", Fingerprint: "fp"}, func(ctx context.Context) ([]byte, error) {
		if ctx.Err() != nil {
			t.Fatalf("Execute workCtx prematurely canceled under past clock: %v", ctx.Err())
		}
		return []byte("ok"), nil
	})
	if err != nil {
		t.Fatalf("Execute under past clock: %v", err)
	}

	_, _, err = guard.ExecuteWithin(context.Background(), idempotency.Request{Scope: "s", Key: "past-within", Fingerprint: "fp"}, func(ctx context.Context) ([]byte, error) {
		if ctx.Err() != nil {
			t.Fatalf("ExecuteWithin workCtx prematurely canceled under past clock: %v", ctx.Err())
		}
		return []byte("ok"), nil
	})
	if err != nil {
		t.Fatalf("ExecuteWithin under past clock: %v", err)
	}
}

func TestGuardPanicSemanticsExecuteVsExecuteWithin(t *testing.T) {
	manager, _ := transaction.NewManager(&transactiontest.Driver{})
	store := &idempotencytest.Store{Manager: manager}

	var outcomes []observe.Outcome
	obs := observe.ObserverFunc(func(ctx context.Context, _ observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(res observe.Result) {
			outcomes = append(outcomes, res.Outcome)
		}
	})
	guard, _ := idempotency.New(store, idempotency.WithTransactor(manager), idempotency.WithObserver(obs))

	// 1. Non-transactional Execute panic: records OutcomePanic, does NOT release lease.
	var rec1 any
	func() {
		defer func() { rec1 = recover() }()
		_, _, _ = guard.Execute(context.Background(), idempotency.Request{Scope: "pay", Key: "panic-non-tx", Fingerprint: "fp"}, func(context.Context) ([]byte, error) {
			panic("external-boom")
		})
	}()
	if rec1 != "external-boom" {
		t.Fatalf("Execute panic = %v, want external-boom", rec1)
	}
	if store.Count() != 1 {
		t.Fatalf("non-tx panic released lease! count = %d, want 1", store.Count())
	}

	// 2. Transactional ExecuteWithin panic: rolls back tx, releases lease, records OutcomePanic.
	var rec2 any
	func() {
		defer func() { rec2 = recover() }()
		_, _, _ = guard.ExecuteWithin(context.Background(), idempotency.Request{Scope: "order", Key: "panic-tx", Fingerprint: "fp"}, func(context.Context) ([]byte, error) {
			panic("tx-boom")
		})
	}()
	if rec2 != "tx-boom" {
		t.Fatalf("ExecuteWithin panic = %v, want tx-boom", rec2)
	}
	// Only the non-tx record remains; the tx record was released.
	if store.Count() != 1 {
		t.Fatalf("tx panic did not release lease! count = %d, want 1", store.Count())
	}

	if len(outcomes) != 2 || outcomes[0] != observe.OutcomePanic || outcomes[1] != observe.OutcomePanic {
		t.Fatalf("outcomes = %v, want [panic panic]", outcomes)
	}
}

type stubStore struct {
	idempotency.Store
	acquireOutcome idempotency.AcquireOutcome
	completeErr    error
}

func (s stubStore) Acquire(context.Context, idempotency.AcquireRequest) (idempotency.AcquireResult, error) {
	if s.acquireOutcome != 0 {
		return idempotency.AcquireResult{Outcome: s.acquireOutcome}, nil
	}
	return idempotency.AcquireResult{Outcome: idempotency.AcquireNew}, nil
}

func (s stubStore) Complete(context.Context, idempotency.Lease, []byte, time.Time) error {
	return s.completeErr
}

func (s stubStore) Release(context.Context, idempotency.Lease) error { return nil }
func (s stubStore) Purge(context.Context, time.Time) (int64, error)  { return 0, nil }

func TestGuardUnknownOutcomeAndCompleteLeaseLost(t *testing.T) {
	manager, _ := transaction.NewManager(&transactiontest.Driver{})

	badGuard, _ := idempotency.New(stubStore{acquireOutcome: idempotency.AcquireOutcome(99)}, idempotency.WithTransactor(manager))
	if _, _, err := badGuard.Execute(context.Background(), idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"}, func(context.Context) ([]byte, error) {
		return nil, nil
	}); !errors.Is(err, idempotency.ErrInvalidOutcome) {
		t.Fatalf("Execute unknown outcome = %v, want ErrInvalidOutcome", err)
	}
	if _, _, err := badGuard.ExecuteWithin(context.Background(), idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"}, func(context.Context) ([]byte, error) {
		return nil, nil
	}); !errors.Is(err, idempotency.ErrInvalidOutcome) {
		t.Fatalf("ExecuteWithin unknown outcome = %v, want ErrInvalidOutcome", err)
	}

	var gotOutcome observe.Outcome
	obs := observe.ObserverFunc(func(ctx context.Context, _ observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(res observe.Result) { gotOutcome = res.Outcome }
	})
	lostGuard, _ := idempotency.New(stubStore{completeErr: idempotency.ErrLeaseLost}, idempotency.WithObserver(obs))
	if _, _, err := lostGuard.Execute(context.Background(), idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"}, func(context.Context) ([]byte, error) {
		return []byte("v"), nil
	}); !errors.Is(err, idempotency.ErrLeaseLost) {
		t.Fatalf("Execute Complete ErrLeaseLost = %v", err)
	}
	if gotOutcome != observe.OutcomeLeaseLost {
		t.Fatalf("outcome = %v, want OutcomeLeaseLost", gotOutcome)
	}
}

func TestDoDecodeErrorReturnsZeroAndNotReplayed(t *testing.T) {
	store := &idempotencytest.Store{}
	guard, _ := idempotency.New(store)

	// Seed a completed record whose response cannot unmarshal into an int.
	if _, _, err := guard.Execute(context.Background(), idempotency.Request{Scope: "s", Key: "bad-json", Fingerprint: "fp"}, func(context.Context) ([]byte, error) {
		return []byte(`"not-an-int"`), nil
	}); err != nil {
		t.Fatal(err)
	}

	got, replayed, err := idempotency.Do(context.Background(), guard, idempotency.Request{Scope: "s", Key: "bad-json", Fingerprint: "fp"}, func(context.Context) (int, error) {
		return 42, nil
	})
	if err == nil {
		t.Fatal("expected decode error")
	}
	if got != 0 || replayed {
		t.Fatalf("on decode error got=(%d, replayed=%v), want (0, false)", got, replayed)
	}
}
