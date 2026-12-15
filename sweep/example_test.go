package sweep_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-jimu/components/sweep"
)

func ExampleEach() {
	// The persisted state: orders past their deadline and not yet expired.
	due := map[string]bool{"o-1": true, "o-2": true, "o-3": true}
	list := func(context.Context) ([]string, error) {
		return []string{"o-1", "o-2", "o-3"}, nil
	}
	expire := func(_ context.Context, id string) error {
		if id == "o-2" {
			return fmt.Errorf("expire %s: locked", id)
		}
		// The item's own transaction takes it out of what list returns.
		delete(due, id)
		return nil
	}

	err := sweep.Each(context.Background(), list, expire)

	var failures *sweep.Failures
	if errors.As(err, &failures) {
		fmt.Println(len(failures.Errs), "of", failures.Listed, "failed:", failures.Errs[0])
	}
	fmt.Println("left for the next sweep:", len(due))

	// Output:
	// 1 of 3 failed: expire o-2: locked
	// left for the next sweep: 1
}
