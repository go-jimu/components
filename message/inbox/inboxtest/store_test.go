package inboxtest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-jimu/components/message/inbox"
	"github.com/go-jimu/components/message/inbox/inboxtest"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

func TestInMemoryStore(t *testing.T) {
	inboxtest.TestStore(t, func(t *testing.T) inboxtest.Harness {
		t.Helper()
		primary, err := transaction.NewManager(&transactiontest.Driver{})
		if err != nil {
			t.Fatal(err)
		}
		foreign, err := transaction.NewManager(&transactiontest.Driver{})
		if err != nil {
			t.Fatal(err)
		}
		return inboxtest.Harness{
			Store:      &inboxtest.Store{Manager: primary},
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
// tx.Commit), Record must keep holding its simulated row lock so a concurrent
// transaction cannot pass Record and run its handler concurrently.
func TestInMemoryStoreHoldsLockAcrossCommitWindow(t *testing.T) {
	base := time.Now().Truncate(time.Millisecond)
	var store *inboxtest.Store
	var manager *transaction.Manager
	var peerErr error
	var ranPeerHandler bool
	var invoked bool

	driver := &commitHookDriver{
		Driver: &transactiontest.Driver{},
		onCommit: func() {
			if invoked {
				return
			}
			invoked = true
			// Invoked inside tx.Commit() — after scope.end() and before AfterCommit!
			peerErr = manager.Within(context.Background(), func(txCtx context.Context) error {
				if err := store.Record(txCtx, "consumer-a", "commit-window-msg", base); err != nil {
					return err
				}
				ranPeerHandler = true
				return nil
			})
		},
	}
	var err error
	manager, err = transaction.NewManager(driver)
	if err != nil {
		t.Fatal(err)
	}
	store = &inboxtest.Store{Manager: manager}

	if err := manager.Within(context.Background(), func(txCtx context.Context) error {
		return store.Record(txCtx, "consumer-a", "commit-window-msg", base)
	}); err != nil {
		t.Fatalf("Within: %v", err)
	}

	if ranPeerHandler {
		t.Fatal("concurrent tx passed Record during Commit window and executed handler")
	}
	if !errors.Is(peerErr, inbox.ErrDuplicate) && !errors.Is(peerErr, transaction.ErrConflict) {
		t.Fatalf("peer error = %v, want ErrDuplicate or ErrConflict", peerErr)
	}
}
