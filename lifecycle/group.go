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
// returns a non-nil error before Shutdown is called.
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
		defer close(done)
		err := a.runner.Run(runCtx)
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

// Group starts Services and Runners in registration order and shuts them down
// in reverse order (LIFO), rolling back partial startups and escalating fatal
// Runner failures. See "Supervision".
type Group struct {
	cfg      groupConfig
	mu       sync.Mutex
	entries  []namedService
	started  []namedService
	running  bool
	stopped  bool
	fatalCh  chan error
	fatalSet sync.Once
}

// NewGroup creates an empty lifecycle Group.
func NewGroup(opts ...GroupOption) *Group {
	cfg := groupConfig{shutdownTimeout: defaultShutdownTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &Group{
		cfg:     cfg,
		fatalCh: make(chan error, 1),
	}
}

// Add appends svc to the group. It returns ErrNilService for a nil svc.
func (g *Group) Add(name string, svc Service) error {
	if svc == nil {
		return ErrNilService
	}
	g.mu.Lock()
	defer g.mu.Unlock()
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
// returning the error.
func (g *Group) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return ErrStopped
	}
	if g.running {
		g.mu.Unlock()
		return ErrAlreadyRunning
	}
	entries := append([]namedService(nil), g.entries...)
	g.running = true
	g.mu.Unlock()

	started := make([]namedService, 0, len(entries))
	for _, entry := range entries {
		if err := entry.svc.Start(ctx); err != nil {
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), g.cfg.shutdownTimeout)
			rbErr := shutdownReverse(rbCtx, started)
			cancel()
			g.mu.Lock()
			g.running = false
			g.mu.Unlock()
			return errors.Join(fmt.Errorf("lifecycle: start %s: %w", entry.name, err), rbErr)
		}
		started = append(started, entry)
	}

	g.mu.Lock()
	g.started = started
	g.mu.Unlock()
	return nil
}

// Shutdown shuts down started entries in reverse registration order, joining
// any errors. Shutdown is idempotent.
func (g *Group) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return nil
	}
	g.stopped = true
	g.running = false
	started := g.started
	g.started = nil
	g.mu.Unlock()

	return shutdownReverse(ctx, started)
}

// Run starts the group, blocks until ctx ends or any Runner fails fatally, and
// then shuts the group down in reverse order within WithShutdownTimeout.
func (g *Group) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := g.Start(ctx); err != nil {
		return err
	}

	var fatalErr error
	select {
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
