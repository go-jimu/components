package idempotency_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/idempotency"
	"github.com/go-jimu/components/idempotency/idempotencytest"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

var payReq = idempotency.Request{Scope: "payment.charge", Key: "k-1", Fingerprint: "fp-1"}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// leaseRecorder records the LeaseUntil of every Acquire.
type leaseRecorder struct {
	*idempotencytest.Store
	mu         sync.Mutex
	leaseUntil time.Time
}

func (s *leaseRecorder) Acquire(ctx context.Context, req idempotency.AcquireRequest) (idempotency.AcquireResult, error) {
	s.mu.Lock()
	s.leaseUntil = req.LeaseUntil
	s.mu.Unlock()
	return s.Store.Acquire(ctx, req)
}

func (s *leaseRecorder) lastLeaseUntil() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leaseUntil
}

// Intent: when fn's ctx ends mid external call (here the caller disconnects),
// the remote side may already have applied the write, so the outcome is
// unknown: the lease stays held for its remaining time and an immediate retry
// must not run fn again.
func TestExecuteKeepsLeaseWhenFnCtxEnds(t *testing.T) {
	guard, err := idempotency.New(&idempotencytest.Store{}, idempotency.WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	ctx, cancel := context.WithCancel(context.Background())
	_, _, err = guard.Execute(ctx, payReq, func(ctx context.Context) ([]byte, error) {
		calls++
		cancel()
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, idempotency.ErrOutcomeUnknown) {
		t.Fatalf("first Execute err = %v, want Canceled and ErrOutcomeUnknown", err)
	}

	_, _, err = guard.Execute(context.Background(), payReq, func(context.Context) ([]byte, error) {
		calls++
		return []byte("ok"), nil
	})
	if !errors.Is(err, idempotency.ErrInProgress) {
		t.Fatalf("retry err = %v, want ErrInProgress", err)
	}
	if calls != 1 {
		t.Fatalf("fn ran %d times, want 1", calls)
	}
}

// Intent: fn must stop before its lease can be reclaimed, so its ctx deadline
// is no later than the LeaseUntil stored by Acquire.
func TestFnDeadlineIsNotAfterLeaseUntil(t *testing.T) {
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	store := &leaseRecorder{Store: &idempotencytest.Store{Manager: manager}}
	guard, err := idempotency.New(store, idempotency.WithTransactor(manager), idempotency.WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}

	check := func(name string, ctx context.Context) {
		t.Helper()
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatalf("%s: fn ctx has no deadline", name)
		}
		if deadline.After(store.lastLeaseUntil()) {
			t.Fatalf("%s: fn deadline %v is after LeaseUntil %v", name, deadline, store.lastLeaseUntil())
		}
	}
	if _, _, err := guard.Execute(context.Background(), payReq, func(ctx context.Context) ([]byte, error) {
		check("Execute", ctx)
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	withinReq := payReq
	withinReq.Key = "k-within"
	if _, _, err := guard.ExecuteWithin(context.Background(), withinReq, func(ctx context.Context) ([]byte, error) {
		check("ExecuteWithin", ctx)
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Intent: fn reports an ambiguous external outcome with ErrOutcomeUnknown from
// this package, without importing transaction.
func TestExecuteKeepsLeaseOnErrOutcomeUnknown(t *testing.T) {
	guard, err := idempotency.New(&idempotencytest.Store{}, idempotency.WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = guard.Execute(context.Background(), payReq, func(context.Context) ([]byte, error) {
		return nil, errors.Join(idempotency.ErrOutcomeUnknown, errors.New("gateway timeout"))
	})
	if !errors.Is(err, idempotency.ErrOutcomeUnknown) || !errors.Is(err, transaction.ErrOutcomeUnknown) {
		t.Fatalf("err = %v, want ErrOutcomeUnknown", err)
	}
	if _, _, err = guard.Execute(context.Background(), payReq, func(context.Context) ([]byte, error) {
		t.Fatal("fn ran again while the outcome is unknown")
		return nil, nil
	}); !errors.Is(err, idempotency.ErrInProgress) {
		t.Fatalf("retry err = %v, want ErrInProgress", err)
	}
}

// Intent: in Do, fn's side effect has happened once the response fails to
// encode, so the lease stays held and the error reports an unknown outcome.
func TestDoKeepsLeaseWhenResponseCannotBeEncoded(t *testing.T) {
	guard, err := idempotency.New(&idempotencytest.Store{}, idempotency.WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	charge := func(context.Context) (float64, error) {
		calls++
		return math.NaN(), nil
	}
	if _, _, err := idempotency.Do(context.Background(), guard, payReq, charge); !errors.Is(err, idempotency.ErrOutcomeUnknown) {
		t.Fatalf("Do err = %v, want ErrOutcomeUnknown", err)
	}
	if _, _, err := idempotency.Do(context.Background(), guard, payReq, charge); !errors.Is(err, idempotency.ErrInProgress) {
		t.Fatalf("retry err = %v, want ErrInProgress", err)
	}
	if calls != 1 {
		t.Fatalf("fn ran %d times, want 1", calls)
	}
}

// Intent: in DoWithin, an encoding failure rolls the transaction back, so
// nothing happened and an immediate retry may run fn again.
func TestDoWithinReleasesWhenResponseCannotBeEncoded(t *testing.T) {
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	guard, err := idempotency.New(&idempotencytest.Store{Manager: manager},
		idempotency.WithTransactor(manager), idempotency.WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	write := func(context.Context) (float64, error) {
		calls++
		return math.NaN(), nil
	}
	if _, _, err := idempotency.DoWithin(context.Background(), guard, payReq, write); err == nil {
		t.Fatal("DoWithin succeeded with an unencodable response")
	}
	if _, _, err := idempotency.DoWithin(context.Background(), guard, payReq, write); err == nil || errors.Is(err, idempotency.ErrInProgress) {
		t.Fatalf("retry err = %v, want fn to run again and fail to encode", err)
	}
	if calls != 2 {
		t.Fatalf("fn ran %d times, want 2", calls)
	}
}

// Intent: the transactional entry points need the Guard's Transactor.
func TestWithinRequiresTransactor(t *testing.T) {
	guard, err := idempotency.New(&idempotencytest.Store{}, idempotency.WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := guard.ExecuteWithin(context.Background(), payReq, func(context.Context) ([]byte, error) {
		return nil, nil
	}); !errors.Is(err, idempotency.ErrNilTransactor) {
		t.Fatalf("ExecuteWithin err = %v, want ErrNilTransactor", err)
	}
	if _, _, err := idempotency.DoWithin(context.Background(), guard, payReq, func(context.Context) (int, error) {
		return 0, nil
	}); !errors.Is(err, idempotency.ErrNilTransactor) {
		t.Fatalf("DoWithin err = %v, want ErrNilTransactor", err)
	}
}

// completeFailStore wraps Store to fail Complete with a configured error while
// leaving the acquired lease intact.
type completeFailStore struct {
	*idempotencytest.Store
	completeErr error
}

func (s *completeFailStore) Complete(context.Context, idempotency.Lease, []byte, time.Time) error {
	return s.completeErr
}

// Intent: when Execute's Store.Complete fails (other than ErrLeaseLost) after
// fn succeeded, fn's external side effect already ran and the lease stays held,
// so the returned error matches ErrOutcomeUnknown as Execute documents.
func TestExecuteCompleteFailureMatchesErrOutcomeUnknownAndKeepsLease(t *testing.T) {
	storeErr := errors.New("db timeout")
	store := &completeFailStore{Store: &idempotencytest.Store{}, completeErr: storeErr}
	guard, err := idempotency.New(store, idempotency.WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, _, err = guard.Execute(context.Background(), payReq, func(context.Context) ([]byte, error) {
		calls++
		return []byte("charged"), nil
	})
	if !errors.Is(err, idempotency.ErrOutcomeUnknown) || !errors.Is(err, storeErr) {
		t.Fatalf("Execute Complete failure err = %v, want ErrOutcomeUnknown and storeErr", err)
	}
	if _, _, err = guard.Execute(context.Background(), payReq, func(context.Context) ([]byte, error) {
		calls++
		return []byte("charged-again"), nil
	}); !errors.Is(err, idempotency.ErrInProgress) {
		t.Fatalf("retry err = %v, want ErrInProgress", err)
	}
	if calls != 1 {
		t.Fatalf("fn ran %d times, want 1", calls)
	}
}

func TestRequestValidation(t *testing.T) {
	guard, err := idempotency.New(&idempotencytest.Store{}, idempotency.WithLogger(quietLogger()))
	if err != nil {
		t.Fatal(err)
	}
	noop := func(context.Context) ([]byte, error) { return nil, nil }
	if _, _, err := guard.Execute(context.Background(), idempotency.Request{Key: "k"}, noop); !errors.Is(err, idempotency.ErrEmptyScope) {
		t.Fatalf("empty scope err = %v, want ErrEmptyScope", err)
	}
	if _, _, err := guard.Execute(context.Background(), idempotency.Request{Scope: "s"}, noop); !errors.Is(err, idempotency.ErrEmptyKey) {
		t.Fatalf("empty key err = %v, want ErrEmptyKey", err)
	}
}
