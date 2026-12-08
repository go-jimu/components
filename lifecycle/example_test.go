package lifecycle_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-jimu/components/lifecycle"
)

// consumer is a Readier Runner: Run joins its group, then serves until it is
// drained.
type consumer struct {
	gate lifecycle.Gate
}

func (c *consumer) Ready() <-chan struct{} { return c.gate.Ready() }

func (c *consumer) Run(ctx context.Context) error {
	stopCtx, workCtx, done, err := c.gate.Begin(ctx)
	if err != nil {
		if errors.Is(err, lifecycle.ErrStopped) {
			return nil
		}
		return err
	}
	defer done()
	// Join the consumer group on stopCtx here; return its error on failure.
	fmt.Println("consumer joined")
	c.gate.MarkReady()
	<-stopCtx.Done() // poll on stopCtx, handle records on workCtx
	_ = workCtx
	fmt.Println("consumer drained")
	return nil
}

func (c *consumer) Shutdown(ctx context.Context) error {
	return c.gate.Shutdown(ctx)
}

func ExampleGroup() {
	// In a real main: signal.NotifyContext(context.Background(), syscall.SIGTERM).
	ctx, stop := context.WithCancel(context.Background())
	worker := &consumer{}
	group := lifecycle.NewGroup()
	_ = group.AddRunner("consumer", worker)

	go func() {
		<-worker.Ready()
		stop()
	}()
	fmt.Println(group.Run(ctx))

	// Output:
	// consumer joined
	// consumer drained
	// <nil>
}
