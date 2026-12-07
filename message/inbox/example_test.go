package inbox_test

import (
	"context"
	"fmt"

	"github.com/go-jimu/components/message/inbox"
	"github.com/go-jimu/components/message/inbox/inboxtest"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

func ExampleInbox_Within() {
	manager, _ := transaction.NewManager(&transactiontest.Driver{})
	store := &inboxtest.Store{Manager: manager}
	ib, _ := inbox.New(store, manager)

	handled := 0
	for range 2 {
		_, _ = ib.Within(context.Background(), "billing.invoice", "msg-100", func(context.Context) error {
			handled++
			return nil
		})
	}
	fmt.Println("handled count:", handled)

	// Output:
	// handled count: 1
}
