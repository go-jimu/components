package idempotencytest_test

import (
	"context"
	"testing"
	"time"

	"github.com/go-jimu/components/idempotency"
	"github.com/go-jimu/components/idempotency/idempotencytest"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

func TestInMemoryStore(t *testing.T) {
	idempotencytest.TestStore(t, func(t *testing.T) idempotencytest.Harness {
		t.Helper()
		primary, err := transaction.NewManager(&transactiontest.Driver{})
		if err != nil {
			t.Fatal(err)
		}
		foreign, err := transaction.NewManager(&transactiontest.Driver{})
		if err != nil {
			t.Fatal(err)
		}
		return idempotencytest.Harness{
			Store:      &idempotencytest.Store{Manager: primary},
			Transactor: primary,
			Foreign:    foreign,
		}
	})
}

type commitHookDriver struct {
	*transactiontest.Driver
	onCommit func()
}

type commitHookTx struct {
	*transactiontest.Tx
	onCommit func()
}

func (d *commitHookDriver) Begin(ctx context.Context) (transaction.Tx, error) {
	tx, err := d.Driver.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &commitHookTx{Tx: tx.(*transactiontest.Tx), onCommit: d.onCommit}, nil
}

func (t *commitHookTx) Commit() error {
	if t.onCommit != nil {
		t.onCommit()
	}
	return t.Tx.Commit()
}

// Intent: between transaction.Manager's scope.end() and AfterCommit (during
// tx.Commit), an in-tx Complete must still hold its simulated row lock so a
// concurrent Acquire past LeaseUntil cannot steal the lease and drop the commit.
func TestInMemoryStoreHoldsLockAcrossCommitWindow(t *testing.T) {
	base := time.Now().Truncate(time.Millisecond)
	req := idempotency.AcquireRequest{
		Scope:       "order.create",
		Key:         "commit-window-key",
		Fingerprint: "fp-1",
		Owner:       "pod-a",
		Now:         base,
		LeaseUntil:  base.Add(10 * time.Second),
		ExpiresAt:   base.Add(time.Hour),
	}

	var store *idempotencytest.Store
	var peerOutcome idempotency.AcquireOutcome
	var peerErr error
	driver := &commitHookDriver{
		Driver: &transactiontest.Driver{},
		onCommit: func() {
			// Invoked inside tx.Commit() — after scope.end() and before AfterCommit!
			peerReq := req
			peerReq.Owner = "pod-b"
			peerReq.Now = base.Add(15 * time.Second)
			peerReq.LeaseUntil = peerReq.Now.Add(10 * time.Second)
			res, err := store.Acquire(context.Background(), peerReq)
			peerOutcome = res.Outcome
			peerErr = err
		},
	}
	manager, err := transaction.NewManager(driver)
	if err != nil {
		t.Fatal(err)
	}
	store = &idempotencytest.Store{Manager: manager}

	r1, err := store.Acquire(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Within(context.Background(), func(txCtx context.Context) error {
		return store.Complete(txCtx, r1.Lease, []byte("committed"), base.Add(time.Hour))
	}); err != nil {
		t.Fatalf("Within: %v", err)
	}

	if peerErr != nil || peerOutcome != idempotency.AcquireInProgress {
		t.Fatalf("concurrent Acquire during Commit = (%v, %v), want (AcquireInProgress, nil)", peerOutcome, peerErr)
	}
	final, err := store.Acquire(context.Background(), req)
	if err != nil || final.Outcome != idempotency.AcquireCompleted || string(final.Record.Response) != "committed" {
		t.Fatalf("final Acquire = (%+v, %v), want AcquireCompleted committed", final, err)
	}
}
