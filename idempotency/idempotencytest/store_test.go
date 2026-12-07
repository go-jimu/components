package idempotencytest_test

import (
	"testing"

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
