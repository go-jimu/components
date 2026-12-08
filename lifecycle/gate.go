package lifecycle

import (
	"context"
	"sync"
)

// Gate coordinates two-phase shutdown between a Runner's Run and Shutdown
// methods. Its zero value is ready to use and safe for concurrent use. See
// "Two-phase shutdown".
type Gate struct {
	mu         sync.Mutex
	running    bool
	stopped    bool
	ready      chan struct{}
	isReady    bool
	stopCancel context.CancelFunc
	workCancel context.CancelFunc
	done       chan struct{}
}

// Begin enters a Run call on ctx and returns:
//   - stopCtx: canceled when Shutdown begins or ctx ends, signaling the loop
//     to stop taking new work;
//   - workCtx: for in-flight work; it carries ctx's values but not its
//     cancellation or deadline, so it stays alive during the drain, and it
//     is canceled only when Shutdown's ctx expires or Run exits;
//   - done: must be called (typically via defer) when Run exits.
//
// Begin returns ErrAlreadyRunning if another Run is active, or ErrStopped if
// Shutdown was already called.
func (g *Gate) Begin(ctx context.Context) (stopCtx, workCtx context.Context, done func(), err error) {
	if ctx == nil {
		ctx = context.Background()
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	if g.running {
		return nil, nil, nil, ErrAlreadyRunning
	}
	if g.stopped {
		return nil, nil, nil, ErrStopped
	}

	workCtx, workCancel := context.WithCancel(context.WithoutCancel(ctx))
	stopCtx, stopCancel := context.WithCancel(ctx)
	doneCh := make(chan struct{})

	g.running = true
	g.stopCancel = stopCancel
	g.workCancel = workCancel
	g.done = doneCh

	var once sync.Once
	done = func() {
		once.Do(func() {
			stopCancel()
			workCancel()
			g.mu.Lock()
			g.running = false
			g.stopCancel = nil
			g.workCancel = nil
			g.mu.Unlock()
			close(doneCh)
		})
	}
	return stopCtx, workCtx, done, nil
}

// Shutdown initiates graceful drain by canceling stopCtx, waits for Run's done
// callback, and cancels workCtx if ctx expires first. Shutdown is idempotent.
func (g *Gate) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	g.mu.Lock()
	g.stopped = true
	if !g.running {
		doneCh := g.done
		g.mu.Unlock()
		if doneCh == nil {
			return nil
		}
		select {
		case <-doneCh:
			return nil
		default:
		}
		select {
		case <-doneCh:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	stopCancel := g.stopCancel
	workCancel := g.workCancel
	doneCh := g.done
	g.mu.Unlock()

	stopCancel()
	select {
	case <-doneCh:
		return nil
	default:
	}
	select {
	case <-doneCh:
		return nil
	case <-ctx.Done():
		workCancel()
		return ctx.Err()
	}
}

// Ready returns a channel closed once MarkReady is called. A Runner that
// implements Readier with a Gate returns it from its Ready method. See
// "Readiness".
func (g *Gate) Ready() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ready == nil {
		g.ready = make(chan struct{})
	}
	return g.ready
}

// MarkReady closes the channel Ready returns. Run calls it once its setup
// succeeded and it serves; later calls do nothing. See "Readiness".
func (g *Gate) MarkReady() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ready == nil {
		g.ready = make(chan struct{})
	}
	if !g.isReady {
		g.isReady = true
		close(g.ready)
	}
}

// Stopped reports whether Shutdown has been called.
func (g *Gate) Stopped() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stopped
}
