package retry_test

import (
	"context"
	"fmt"
	"time"

	"github.com/go-jimu/components/retry"
	"github.com/go-jimu/components/transaction"
)

func ExampleDo() {
	attempts := 0
	err := retry.Do(
		context.Background(),
		func(context.Context) error {
			attempts++
			if attempts == 1 {
				return transaction.ErrConflict
			}
			return nil
		},
		retry.WithMaxAttempts(3),
		retry.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: 0, Jitter: retry.JitterNone})),
		retry.WithErrors(transaction.ErrConflict),
	)
	fmt.Println(err, attempts)

	// Output:
	// <nil> 2
}

func ExampleExponential() {
	backoff := retry.Exponential(retry.ExponentialConfig{
		Min:    100 * time.Millisecond,
		Max:    1 * time.Second,
		Factor: 2,
		Jitter: retry.JitterNone,
	})
	fmt.Println(backoff.Next(1), backoff.Next(2), backoff.Next(3), backoff.Next(5))

	// Output:
	// 100ms 200ms 400ms 1s
}
