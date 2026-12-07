package idempotency_test

import (
	"context"
	"fmt"

	"github.com/go-jimu/components/idempotency"
	"github.com/go-jimu/components/idempotency/idempotencytest"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

func ExampleDoWithin() {
	manager, _ := transaction.NewManager(&transactiontest.Driver{})
	store := &idempotencytest.Store{Manager: manager}
	guard, _ := idempotency.New(store)

	fp, _ := idempotency.Fingerprint(struct{ Email string }{"ada@example.com"})
	executions := 0
	for range 2 {
		res, replayed, _ := idempotency.DoWithin(context.Background(), guard, manager, "user.create", "key-1", fp,
			func(context.Context) (string, error) {
				executions++
				return "user-1", nil
			},
		)
		fmt.Println(res, replayed)
	}
	fmt.Println("executions:", executions)

	// Output:
	// user-1 false
	// user-1 true
	// executions: 1
}
