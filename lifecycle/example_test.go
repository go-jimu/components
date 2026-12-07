package lifecycle_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-jimu/components/lifecycle"
)

type workerRunner struct {
	gate  lifecycle.Gate
	ready chan struct{}
}

func (w *workerRunner) Run(ctx context.Context) error {
	stopCtx, _, done, err := w.gate.Begin(ctx)
	if err != nil {
		if errors.Is(err, lifecycle.ErrStopped) {
			return nil
		}
		return err
	}
	defer done()
	fmt.Println("runner started")
	close(w.ready)
	<-stopCtx.Done()
	fmt.Println("runner drained")
	return nil
}

func (w *workerRunner) Shutdown(ctx context.Context) error {
	return w.gate.Shutdown(ctx)
}

func ExampleGroup() {
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	group := lifecycle.NewGroup()
	_ = group.AddRunner("worker", &workerRunner{ready: ready})

	go func() {
		<-ready
		cancel()
	}()
	_ = group.Run(ctx)

	// Output:
	// runner started
	// runner drained
}
