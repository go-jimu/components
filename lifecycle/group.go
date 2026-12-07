package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const defaultShutdownTimeout = 30 * time.Second

// AdaptOption configures Adapt and Group.AddRunner.
type AdaptOption func(*adaptConfig)

type adaptConfig struct {
	onFatal    func(name string, err error)
	runContext func() context.Context
}

// WithOnFatal registers a callback invoked once if the adapted Runner's Run
// returns a non-nil error before Shutdown is called. The callback runs after
// Run has finished exiting, so it may safely invoke Shutdown.
func WithOnFatal(fn func(name string, err error)) AdaptOption {
	return func(c *adaptConfig) {
		c.onFatal = fn
	}
}

// WithRunContext supplies the context passed to Runner.Run when Start launches
// it (for example, carrying a component-scoped logger). When nil, Start uses
// context.Background().
func WithRunContext(fn func() context.Context) AdaptOption {
	return func(c *adaptConfig) {
		c.runContext = fn
	}
}

type adaptedRunner struct {
	name   string
	runner Runner
	cfg    adaptConfig

	mu      sync.Mutex
	started bool
	stopped bool
	done    chan struct{}
}

// Adapt wraps runner as a Service with managed goroutine lifecycle and fatal
// error escalation. See "Supervision".
func Adapt(name string, runner Runner, opts ...AdaptOption) Service {
	cfg := adaptConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &adaptedRunner{
		name:   name,
		runner: runner,
		cfg:    cfg,
	}
}

func (a *adaptedRunner) Start(ctx context.Context) error {
	if a.runner == nil {
		return ErrNilRunner
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return ErrStopped
	}
	if a.started {
		a.mu.Unlock()
		return ErrAlreadyRunning
	}
	a.started = true
	done := make(chan struct{})
	a.done = done
	a.mu.Unlock()

	runCtx := context.Background()
	if a.cfg.runContext != nil {
		if provided := a.cfg.runContext(); provided != nil {
			runCtx = provided
		}
	}

	go func() {
		var err error
		defer func() {
			// Signal Run completion before calling onFatal so callbacks that
			// trigger Shutdown synchronously do not deadlock waiting on done.
			close(done)
			if r := recover(); r != nil {
				panic(r)
			}
			if err == nil {
				return
			}
			a.mu.Lock()
			stopped := a.stopped
			a.mu.Unlock()
			if !stopped && a.cfg.onFatal != nil {
				a.cfg.onFatal(a.name, err)
			}
		}()
		err = a.runner.Run(runCtx)
	}()
	return nil
}

func (a *adaptedRunner) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	a.mu.Lock()
	a.stopped = true
	done := a.done
	a.mu.Unlock()

	if a.runner == nil || done == nil {
		return nil
	}

	shutdownErr := a.runner.Shutdown(ctx)
	select {
	case <-done:
		return shutdownErr
	case <-ctx.Done():
		if errors.Is(shutdownErr, ctx.Err()) {
			return shutdownErr
		}
		return errors.Join(shutdownErr, ctx.Err())
	}
}

// GroupOption configures NewGroup.
type GroupOption func(*groupConfig)

type groupConfig struct {
	shutdownTimeout time.Duration
	onFatal         func(name string, err error)
}

// WithShutdownTimeout sets the shutdown budget used by Group.Run and rollback
// on startup failure. Defaults to 30 seconds.
func WithShutdownTimeout(d time.Duration) GroupOption {
	return func(c *groupConfig) {
		if d > 0 {
			c.shutdownTimeout = d
		}
	}
}

// WithGroupOnFatal sets a callback invoked whenever any Runner in the Group
// fails fatally before Shutdown.
func WithGroupOnFatal(fn func(name string, err error)) GroupOption {
	return func(c *groupConfig) {
		c.onFatal = fn
	}
}

type namedService struct {
	name string
	svc  Service
}

type groupState uint8

const (
	groupIdle groupState = iota
	groupStarting
	groupRunning
	groupStopping
	groupStopped
)

// Group starts Services and Runners in registration order and shuts them down
// in reverse order (LIFO), rolling back partial startups and escalating fatal
// Runner failures. Group implements both Service and Runner. See "Supervision".
type Group struct {
	cfg           groupConfig
	mu            sync.Mutex
	state         groupState
	stopRequested bool
	entries       []namedService
	started       []namedService
	startDone     chan struct{}
	stopCh        chan struct{}
	stopOnce      sync.Once
	shutdownDone  chan struct{}
	shutdownOnce  sync.Once
	shutdownErr   error
	fatalCh       chan error
	fatalSet      sync.Once
}

var (
	_ Service = (*Group)(nil)
	_ Runner  = (*Group)(nil)
)

// NewGroup creates an empty lifecycle Group.
func NewGroup(opts ...GroupOption) *Group {
	cfg := groupConfig{shutdownTimeout: defaultShutdownTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &Group{
		cfg:          cfg,
		stopCh:       make(chan struct{}),
		shutdownDone: make(chan struct{}),
		fatalCh:      make(chan error, 1),
	}
}

// Add appends svc to the group. It returns ErrNilService for a nil svc,
// ErrAlreadyRunning once Start has begun, or ErrStopped after Shutdown.
func (g *Group) Add(name string, svc Service) error {
	if svc == nil {
		return ErrNilService
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch g.state {
	case groupStarting, groupRunning:
		return ErrAlreadyRunning
	case groupStopping, groupStopped:
		return ErrStopped
	}
	if g.stopRequested {
		return ErrStopped
	}
	g.entries = append(g.entries, namedService{name: name, svc: svc})
	return nil
}

// AddRunner adapts runner and appends it to the group, wiring fatal errors to
// both the group's escalation channel and any user-provided OnFatal hook.
func (g *Group) AddRunner(name string, runner Runner, opts ...AdaptOption) error {
	if runner == nil {
		return ErrNilRunner
	}
	userCfg := adaptConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&userCfg)
		}
	}
	wrappedOpts := []AdaptOption{
		WithRunContext(userCfg.runContext),
		WithOnFatal(func(n string, err error) {
			if userCfg.onFatal != nil {
				userCfg.onFatal(n, err)
			}
			if g.cfg.onFatal != nil {
				g.cfg.onFatal(n, err)
			}
			g.fatalSet.Do(func() {
				g.fatalCh <- fmt.Errorf("lifecycle: %s failed: %w", n, err)
			})
		}),
	}
	return g.Add(name, Adapt(name, runner, wrappedOpts...))
}

// Start starts every registered entry in registration order. If an entry fails
// to start, already-started entries are shut down in reverse order before
// returning the error. If Shutdown arrives concurrently while Start is in
// progress, Start stops starting new entries and lets Shutdown drain those
// already started, returning ErrStopped.
func (g *Group) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	g.mu.Lock()
	switch g.state {
	case groupStarting, groupRunning:
		g.mu.Unlock()
		return ErrAlreadyRunning
	case groupStopping, groupStopped:
		g.mu.Unlock()
		return ErrStopped
	}
	if g.stopRequested {
		g.mu.Unlock()
		return ErrStopped
	}
	entries := append([]namedService(nil), g.entries...)
	startDone := make(chan struct{})
	g.state = groupStarting
	g.startDone = startDone
	g.mu.Unlock()

	defer close(startDone)

	for _, entry := range entries {
		g.mu.Lock()
		stopReq := g.stopRequested
		g.mu.Unlock()
		if stopReq {
			return ErrStopped
		}

		if err := entry.svc.Start(ctx); err != nil {
			g.mu.Lock()
			stopReq := g.stopRequested
			var toRollback []namedService
			if !stopReq {
				toRollback = g.started
				g.started = nil
				g.state = groupIdle
				g.startDone = nil
			}
			g.mu.Unlock()

			var rbErr error
			if len(toRollback) > 0 {
				rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), g.cfg.shutdownTimeout)
				rbErr = shutdownReverse(rbCtx, toRollback)
				cancel()
			}
			return errors.Join(fmt.Errorf("lifecycle: start %s: %w", entry.name, err), rbErr)
		}

		g.mu.Lock()
		g.started = append(g.started, entry)
		stopReq = g.stopRequested
		g.mu.Unlock()
		if stopReq {
			return ErrStopped
		}
	}

	g.mu.Lock()
	if g.stopRequested {
		g.mu.Unlock()
		return ErrStopped
	}
	g.state = groupRunning
	g.mu.Unlock()
	return nil
}

// Shutdown shuts down started entries in reverse registration order, joining
// any errors. Concurrent callers wait until the drain finishes or their own
// ctx expires. Shutdown also unblocks an active Group.Run.
func (g *Group) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	g.mu.Lock()
	g.stopRequested = true
	g.stopOnce.Do(func() { close(g.stopCh) })

	switch g.state {
	case groupIdle:
		g.state = groupStopped
		g.shutdownOnce.Do(func() { close(g.shutdownDone) })
		g.mu.Unlock()
		return nil
	case groupStopping, groupStopped:
		done := g.shutdownDone
		g.mu.Unlock()
		select {
		case <-done:
			return g.getShutdownErr()
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	startDone := g.startDone
	wasStarting := g.state == groupStarting
	g.state = groupStopping
	g.mu.Unlock()

	if wasStarting && startDone != nil {
		select {
		case <-startDone:
		case <-ctx.Done():
		}
	}

	g.mu.Lock()
	started := g.started
	g.started = nil
	g.mu.Unlock()

	err := shutdownReverse(ctx, started)

	g.mu.Lock()
	g.shutdownErr = err
	g.state = groupStopped
	g.shutdownOnce.Do(func() { close(g.shutdownDone) })
	g.mu.Unlock()
	return err
}

func (g *Group) getShutdownErr() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.shutdownErr
}

// Run starts the group, blocks until Shutdown is called, ctx ends, or any
// Runner fails fatally, and then ensures the group is shut down in reverse
// order. Calling Shutdown(ctx) performs graceful shutdown with the caller's
// budget; ending Run's ctx shuts down within WithShutdownTimeout.
func (g *Group) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := g.Start(ctx); err != nil {
		if errors.Is(err, ErrStopped) {
			<-g.shutdownDone
			return g.getShutdownErr()
		}
		return err
	}

	var fatalErr error
	select {
	case <-g.stopCh:
		<-g.shutdownDone
		return g.getShutdownErr()
	case <-ctx.Done():
	case fatalErr = <-g.fatalCh:
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), g.cfg.shutdownTimeout)
	defer cancel()
	shutdownErr := g.Shutdown(shutdownCtx)
	return errors.Join(fatalErr, shutdownErr)
}

func shutdownReverse(ctx context.Context, entries []namedService) error {
	var errs []error
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if err := entry.svc.Shutdown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("lifecycle: shutdown %s: %w", entry.name, err))
		}
	}
	return errors.Join(errs...)
}
