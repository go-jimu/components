package inboxtest_test

import (
	"testing"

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
