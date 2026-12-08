package idempotency_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/idempotency"
	"github.com/go-jimu/components/idempotency/idempotencytest"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

type traceKey struct{}

// ctxSpyStore records, per Store method, whether the ctx it got was in a
// transaction and whether it kept the caller's trace value.
type ctxSpyStore struct {
	*idempotencytest.Store

	mu    sync.Mutex
	calls []ctxCall
}

type ctxCall struct {
	method string
	inTx   bool
	traced bool
}

func (s *ctxSpyStore) record(ctx context.Context, method string) {
	_, err := s.Manager.Current(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, ctxCall{
		method: method,
		inTx:   err == nil,
		traced: ctx.Value(traceKey{}) == "trace-1",
	})
}

func (s *ctxSpyStore) Acquire(ctx context.Context, req idempotency.AcquireRequest) (idempotency.AcquireResult, error) {
	s.record(ctx, "Acquire")
	return s.Store.Acquire(ctx, req)
}

func (s *ctxSpyStore) Complete(ctx context.Context, lease idempotency.Lease, response []byte, expiresAt time.Time) error {
	s.record(ctx, "Complete")
	return s.Store.Complete(ctx, lease, response, expiresAt)
}

func (s *ctxSpyStore) Release(ctx context.Context, lease idempotency.Lease) error {
	s.record(ctx, "Release")
	return s.Store.Release(ctx, lease)
}

func (s *ctxSpyStore) snapshot() []ctxCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ctxCall(nil), s.calls...)
}

func newSpyGuard(t *testing.T) (*idempotency.Guard, *ctxSpyStore, *transaction.Manager) {
	t.Helper()
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	store := &ctxSpyStore{Store: &idempotencytest.Store{Manager: manager}}
	guard, err := idempotency.New(store, idempotency.WithTransactor(manager))
	if err != nil {
		t.Fatal(err)
	}
	return guard, store, manager
}

// Intent: Execute called inside a caller's transaction records its snapshot
// outside it, so the caller's rollback cannot erase the evidence that the
// external call happened, and a retry replays instead of calling again.
func TestExecuteInsideCallerTransactionSurvivesRollback(t *testing.T) {
	guard, store, manager := newSpyGuard(t)
	ctx := context.WithValue(context.Background(), traceKey{}, "trace-1")
	req := idempotency.Request{Scope: "payment.charge", Key: "k1", Fingerprint: "fp"}
	charges := 0
	charge := func(fnCtx context.Context) ([]byte, error) {
		if _, err := manager.Current(fnCtx); !errors.Is(err, transaction.ErrNoTransaction) {
			t.Errorf("fn ctx Current = %v, want ErrNoTransaction", err)
		}
		charges++
		if charges > 1 {
			return nil, errors.New("charged twice")
		}
		return []byte("charged"), nil
	}

	rollback := errors.New("caller rolls back")
	err := manager.Within(ctx, func(txCtx context.Context) error {
		if _, _, err := guard.Execute(txCtx, req, charge); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("Within = %v, want the caller's rollback", err)
	}

	resp, replayed, err := guard.Execute(ctx, req, charge)
	if err != nil || !replayed || string(resp) != "charged" || charges != 1 {
		t.Fatalf("retry = %q, %v, %v, charges %d; want replay of the snapshot after one charge", resp, replayed, err, charges)
	}
	for _, c := range store.snapshot() {
		if c.inTx {
			t.Errorf("%s ran in the caller's transaction", c.method)
		}
		if !c.traced {
			t.Errorf("%s lost the caller's trace value", c.method)
		}
	}
}

// Intent: ExecuteWithin owns the write transaction; nested in a caller's
// transaction it fails before touching the store instead of leaving a lease
// behind.
func TestExecuteWithinRejectsCallerTransactionBeforeLease(t *testing.T) {
	guard, store, manager := newSpyGuard(t)
	req := idempotency.Request{Scope: "user.create", Key: "k1", Fingerprint: "fp"}
	ran := false
	err := manager.Within(context.Background(), func(txCtx context.Context) error {
		_, _, err := guard.ExecuteWithin(txCtx, req, func(context.Context) ([]byte, error) {
			ran = true
			return nil, nil
		})
		return err
	})
	if !errors.Is(err, transaction.ErrNested) {
		t.Fatalf("ExecuteWithin in a transaction = %v, want ErrNested", err)
	}
	if ran {
		t.Error("fn ran")
	}
	if calls := store.snapshot(); len(calls) != 0 {
		t.Errorf("store calls = %v, want none", calls)
	}
}

// Intent: the Guard's own flow keeps the caller's trace on every Store call
// and calls Complete in the write transaction only.
func TestExecuteWithinStoreCallsKeepTrace(t *testing.T) {
	guard, store, _ := newSpyGuard(t)
	ctx := context.WithValue(context.Background(), traceKey{}, "trace-1")
	req := idempotency.Request{Scope: "user.create", Key: "k1", Fingerprint: "fp"}
	fail := errors.New("fn fails")
	if _, _, err := guard.ExecuteWithin(ctx, req, func(context.Context) ([]byte, error) { return nil, fail }); !errors.Is(err, fail) {
		t.Fatalf("ExecuteWithin = %v, want %v", err, fail)
	}
	if _, _, err := guard.ExecuteWithin(ctx, req, func(context.Context) ([]byte, error) { return []byte("ok"), nil }); err != nil {
		t.Fatalf("ExecuteWithin = %v", err)
	}
	want := []ctxCall{
		{method: "Acquire", traced: true},
		{method: "Release", traced: true},
		{method: "Acquire", traced: true},
		{method: "Complete", inTx: true, traced: true},
	}
	got := store.snapshot()
	if len(got) != len(want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// sliceCtx is a legal context.Context whose dynamic type is not comparable.
type sliceCtx struct {
	context.Context
	tags []string
}

func TestExecuteWithinAcceptsNonComparableCtx(t *testing.T) {
	guard, _, _ := newSpyGuard(t)
	ctx := sliceCtx{Context: context.Background(), tags: []string{"a"}}
	_, _, err := guard.ExecuteWithin(ctx, idempotency.Request{Scope: "s", Key: "k", Fingerprint: "f"},
		func(context.Context) ([]byte, error) { return []byte("ok"), nil })
	if err != nil {
		t.Fatalf("ExecuteWithin = %v", err)
	}
}
