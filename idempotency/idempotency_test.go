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

func TestDoInTxSuccessReplayAndFingerprintMismatch(t *testing.T) {
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	store := &idempotencytest.Store{Manager: manager}

	var outcomes []observe.Outcome
	obs := observe.ObserverFunc(func(ctx context.Context, _ observe.Operation) (context.Context, func(observe.Result)) {
		return ctx, func(res observe.Result) {
			outcomes = append(outcomes, res.Outcome)
		}
	})

	guard, err := idempotency.New(store,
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
	res1, replayed1, err := idempotency.DoInTx(context.Background(), guard, manager, "user.create", "req-1", fpA,
		func(txCtx context.Context) (createUserRes, error) {
			if _, txErr := manager.Current(txCtx); txErr != nil {
				t.Errorf("expected live tx inside DoInTx: %v", txErr)
			}
			runs++
			return createUserRes{UserID: "usr-1"}, nil
		},
	)
	if err != nil || replayed1 || res1.UserID != "usr-1" || runs != 1 {
		t.Fatalf("first DoInTx = (%+v, %v, %v) runs=%d", res1, replayed1, err, runs)
	}

	// Retry with same key and fingerprint replays cached response without re-running fn.
	res2, replayed2, err := idempotency.DoInTx(context.Background(), guard, manager, "user.create", "req-1", fpA,
		func(context.Context) (createUserRes, error) {
			runs++
			return createUserRes{UserID: "usr-2"}, nil
		},
	)
	if err != nil || !replayed2 || res2.UserID != "usr-1" || runs != 1 {
		t.Fatalf("replay DoInTx = (%+v, %v, %v) runs=%d", res2, replayed2, err, runs)
	}

	// Reusing same key with different request fingerprint fails with ErrFingerprintMismatch.
	_, _, err = idempotency.DoInTx(context.Background(), guard, manager, "user.create", "req-1", fpB,
		func(context.Context) (createUserRes, error) {
			runs++
			return createUserRes{}, nil
		},
	)
	if !errors.Is(err, idempotency.ErrFingerprintMismatch) {
		t.Fatalf("mismatch err = %v, want ErrFingerprintMismatch", err)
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

func TestDoInTxReleasesOnKnownErrorAndPreservesOnErrOutcomeUnknown(t *testing.T) {
	t.Run("known rollback error releases lease for immediate retry", func(t *testing.T) {
		manager, _ := transaction.NewManager(&transactiontest.Driver{})
		store := &idempotencytest.Store{Manager: manager}
		guard, _ := idempotency.New(store)

		boom := errors.New("validation failed")
		_, _, err := idempotency.DoInTx(context.Background(), guard, manager, "order.create", "req-1", "fp-1",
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
		res, replayed, err := idempotency.DoInTx(context.Background(), guard, manager, "order.create", "req-1", "fp-1",
			func(context.Context) (createUserRes, error) {
				return createUserRes{UserID: "ok"}, nil
			},
		)
		if err != nil || replayed || res.UserID != "ok" {
			t.Fatalf("retry = (%+v, %v, %v)", res, replayed, err)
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
		guard, _ := idempotency.New(store,
			idempotency.WithLease(30*time.Second),
			idempotency.WithClock(func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			}),
		)

		_, _, err := idempotency.DoInTx(context.Background(), guard, manager, "order.create", "req-unknown", "fp-1",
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
		_, _, err = idempotency.DoInTx(context.Background(), guard, manager, "order.create", "req-unknown", "fp-1",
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
		res, replayed, err := idempotency.DoInTx(context.Background(), guard, manager, "order.create", "req-unknown", "fp-1",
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
		_, _, execErr := idempotency.Do(context.Background(), guard, "charge", "k-1", "fp", func(context.Context) (string, error) {
			close(entered)
			<-release
			return "ch_123", nil
		})
		done <- execErr
	}()

	<-entered
	// Concurrent caller receives ErrInProgress.
	if _, _, err := idempotency.Do(context.Background(), guard, "charge", "k-1", "fp", func(context.Context) (string, error) {
		return "ch_dup", nil
	}); !errors.Is(err, idempotency.ErrInProgress) {
		t.Fatalf("concurrent call = %v, want ErrInProgress", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first call = %v", err)
	}

	got, replayed, err := idempotency.Do(context.Background(), guard, "charge", "k-1", "fp", func(context.Context) (string, error) {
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
	if _, _, err := guard.Execute(context.Background(), "s", "k1", "f", func(context.Context) ([]byte, error) {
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
}

func TestGuardValidationAndFingerprint(t *testing.T) {
	if _, err := idempotency.New(nil); !errors.Is(err, idempotency.ErrNilStore) {
		t.Fatalf("New(nil) = %v, want ErrNilStore", err)
	}
	store := &idempotencytest.Store{}
	guard, _ := idempotency.New(store)
	if _, _, err := guard.Execute(context.Background(), "", "k", "f", func(context.Context) ([]byte, error) { return nil, nil }); !errors.Is(err, idempotency.ErrEmptyScope) {
		t.Fatalf("empty scope = %v", err)
	}
	if _, _, err := guard.Execute(context.Background(), "s", "", "f", func(context.Context) ([]byte, error) { return nil, nil }); !errors.Is(err, idempotency.ErrEmptyKey) {
		t.Fatalf("empty key = %v", err)
	}
	if _, _, err := guard.Execute(context.Background(), "s", "k", "f", nil); !errors.Is(err, idempotency.ErrNilFunc) {
		t.Fatalf("nil fn = %v", err)
	}
	if _, _, err := guard.ExecuteInTx(context.Background(), nil, "s", "k", "f", func(context.Context) ([]byte, error) { return nil, nil }); !errors.Is(err, idempotency.ErrNilTransactor) {
		t.Fatalf("nil tx = %v", err)
	}
	if idempotency.StatusInProgress.String() != "in_progress" || idempotency.StatusCompleted.String() != "completed" {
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
}
