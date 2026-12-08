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
// returns after Start succeeded and before Shutdown is called: with Run's
// error, or ErrUnexpectedExit when Run returned nil. The callback runs after
// Run has finished exiting, so it may safely invoke Shutdown.
func WithOnFatal(fn func(name string, err error)) AdaptOption {
	return func(c *adaptConfig) {
		c.onFatal = fn
	}
}

// WithRunContext supplies the context passed to Runner.Run when Start launches
// it (for example, carrying a component-scoped logger). When nil, Start uses
// context.Background(). Only its values matter: the adapted Service never
// cancels it. Keep it alive: ending it drains Run, and Run returning before
// Shutdown is reported as fatal (ErrUnexpectedExit for nil).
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
	// serving is set once Start succeeded; only an exit after it is fatal.
	serving bool
	exited  bool
	done    chan struct{}
	// exitErr is the error Run returned.
	exitErr error
	// drainErr is the error Run returned after Shutdown began.
	drainErr error
}

var _ Exiter = (*adaptedRunner)(nil)

// Adapt wraps runner as a Service with a managed goroutine, readiness, and
// fatal error escalation. The Service also implements Exiter. See
// "Readiness" and "Supervision".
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

// Start launches Run. For a Readier it returns once Run is ready; when Run
// returns first, Start returns its error (ErrUnexpectedExit for nil), and
// when ctx ends first, Start stops Run without draining and returns
// ctx.Err() without waiting for Run to return; Exited closes when it has. A failed Start is final: later calls return ErrStopped.
func (a *adaptedRunner) Start(ctx context.Context) error {
	if a.runner == nil {
		return ErrNilRunner
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	runCtx := context.Background()
	if a.cfg.runContext != nil {
		if provided := a.cfg.runContext(); provided != nil {
			runCtx = provided
		}
	}
	readier, waitReady := a.runner.(Readier)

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
	a.serving = !waitReady
	done := make(chan struct{})
	a.done = done
	a.mu.Unlock()

	go a.run(runCtx, done)

	if !waitReady {
		return nil
	}
	select {
	case <-readier.Ready():
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.exited {
			// Run returned while Start was being told it is ready.
			a.stopped = true
			return a.startErrLocked()
		}
		a.serving = true
		return nil
	case <-done:
		a.mu.Lock()
		defer a.mu.Unlock()
		a.stopped = true
		return a.startErrLocked()
	case <-ctx.Done():
		a.mu.Lock()
		a.stopped = true
		a.mu.Unlock()
		// Shutdown on an ended ctx stops taking work and cancels in-flight
		// work at once.
		_ = a.runner.Shutdown(ctx)
		return ctx.Err()
	}
}

func (a *adaptedRunner) startErrLocked() error {
	if a.exitErr != nil {
		return a.exitErr
	}
	return ErrUnexpectedExit
}

func (a *adaptedRunner) run(runCtx context.Context, done chan struct{}) {
	var err error
	exited := false
	defer func() {
		if !exited {
			// Run panicked: signal completion and let the panic crash the
			// process with its original stack.
			a.mu.Lock()
			a.exited = true
			a.mu.Unlock()
			close(done)
			return
		}
		a.mu.Lock()
		a.exited = true
		a.exitErr = err
		stopped, serving := a.stopped, a.serving
		if stopped {
			a.drainErr = err
		}
		a.mu.Unlock()
		// Signal Run completion before calling onFatal so callbacks that
		// trigger Shutdown synchronously do not deadlock waiting on done.
		close(done)
		if stopped || !serving {
			return
		}
		if err == nil {
			err = ErrUnexpectedExit
		}
		if a.cfg.onFatal != nil {
			a.cfg.onFatal(a.name, err)
		}
	}()
	err = a.runner.Run(runCtx)
	exited = true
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
		return a.withDrainErr(shutdownErr)
	default:
	}
	select {
	case <-done:
		return a.withDrainErr(shutdownErr)
	case <-ctx.Done():
		if errors.Is(shutdownErr, ctx.Err()) {
			return shutdownErr
		}
		return errors.Join(shutdownErr, ctx.Err())
	}
}

// Exited returns a channel closed once Run has returned, or nil before Start.
func (a *adaptedRunner) Exited() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.done
}

// ExitErr returns the error Run returned once Exited is closed.
func (a *adaptedRunner) ExitErr() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.exitErr
}

// withDrainErr joins the error Run returned while draining to err.
func (a *adaptedRunner) withDrainErr(err error) error {
	a.mu.Lock()
	drainErr := a.drainErr
	a.mu.Unlock()
	if drainErr == nil || errors.Is(err, drainErr) {
		return err
	}
	return errors.Join(err, drainErr)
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

// WithGroupOnFatal sets a callback invoked whenever a Runner in the Group, or
// a Service that implements Exiter, stops serving before the Group begins
// shutting down; a later exit goes into the Shutdown error. See
// "Supervision".
func WithGroupOnFatal(fn func(name string, err error)) GroupOption {
	return func(c *groupConfig) {
		c.onFatal = fn
	}
}

type namedService struct {
	name string
	svc  Service
	// onFatal is the WithOnFatal callback of an AddRunner entry, which the
	// Group calls after recording the fatal error.
	onFatal func(name string, err error)
	// state is shared by the copies of one entry.
	state *entryState
}

// entryState tracks whether an entry's own exit has been reported, guarded by
// Group.mu: by watch as fatal before the Group began shutting down, or by
// shutdown as part of the Shutdown or rollback error after.
type entryState struct {
	reported bool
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
// in reverse order (LIFO), rolling back partial startups and escalating an
// entry that stops serving on its own. Group implements both Service and
// Runner, and also Exiter and Readier, so a Group nested in another with Add
// or AddRunner reports its startup failure and its fatal errors to the outer
// one. See "Supervision".
type Group struct {
	cfg           groupConfig
	mu            sync.Mutex
	state         groupState
	stopRequested bool
	startedTaken  bool
	entries       []namedService
	started       []namedService
	startDone     chan struct{}
	startCancel   context.CancelFunc
	stopCh        chan struct{}
	stopOnce      sync.Once
	// quit closes before any started entry is shut down, by Shutdown or by a
	// rollback, so watchers ignore the exits that follow.
	quit     chan struct{}
	quitOnce sync.Once
	// ready closes when Start succeeds; exited closes on the first fatal
	// error or once the Group is done. See Ready and Exited.
	ready        chan struct{}
	exited       chan struct{}
	exitOnce     sync.Once
	shutdownDone chan struct{}
	shutdownOnce sync.Once
	shutdownErr  error
	fatalCh      chan error
	fatalErr     error
	fatalSet     sync.Once
}

var (
	_ Service = (*Group)(nil)
	_ Runner  = (*Group)(nil)
	_ Exiter  = (*Group)(nil)
	_ Readier = (*Group)(nil)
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
		quit:         make(chan struct{}),
		ready:        make(chan struct{}),
		exited:       make(chan struct{}),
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
	return g.add(namedService{name: name, svc: svc})
}

func (g *Group) add(entry namedService) error {
	entry.state = &entryState{}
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
	g.entries = append(g.entries, entry)
	return nil
}

// AddRunner adapts runner with Adapt and appends it to the group. An exit of
// Run before Shutdown fails the Group, and then calls the WithOnFatal
// callback of opts, if any. It returns ErrNilRunner for a nil runner, and the
// errors of Add.
func (g *Group) AddRunner(name string, runner Runner, opts ...AdaptOption) error {
	if runner == nil {
		return ErrNilRunner
	}
	cfg := adaptConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	// The Group watches the adapted Runner as an Exiter and calls the
	// callback itself, after it has recorded the fatal error.
	svc := Adapt(name, runner, WithRunContext(cfg.runContext))
	return g.add(namedService{name: name, svc: svc, onFatal: cfg.onFatal})
}

// watch reports entry as fatal when it exits before the Group begins shutting
// down. An exit after that is left to shutdown, which adds it to the Shutdown
// or rollback error unless it was the entry's own drain.
func (g *Group) watch(entry namedService, exiter Exiter, exited <-chan struct{}) {
	select {
	case <-g.quit:
		return
	case <-exited:
	}
	g.mu.Lock()
	select {
	case <-g.quit:
		g.mu.Unlock()
		return
	default:
	}
	entry.state.reported = true
	g.mu.Unlock()
	wrapped := exitError(entry.name, exiter)
	err := errors.Unwrap(wrapped)
	g.fatalSet.Do(func() {
		g.mu.Lock()
		g.fatalErr = wrapped
		g.mu.Unlock()
		g.fatalCh <- wrapped
		g.exit()
	})
	if entry.onFatal != nil {
		entry.onFatal(entry.name, err)
	}
	if g.cfg.onFatal != nil {
		g.cfg.onFatal(entry.name, err)
	}
}

// finish marks the Group done after a Shutdown or a failed Start.
func (g *Group) finish() {
	g.shutdownOnce.Do(func() { close(g.shutdownDone) })
	g.exit()
}

func (g *Group) exit() {
	g.exitOnce.Do(func() { close(g.exited) })
}

// Ready returns a channel closed once Start has started every entry, so
// Adapt and an outer Group's AddRunner learn when Group.Run serves.
func (g *Group) Ready() <-chan struct{} {
	return g.ready
}

// Exited returns a channel closed once an entry fails, when the Group no
// longer serves as a whole, or once the Group is done; nil before Start. An
// outer Group that added this one with Add fails then.
func (g *Group) Exited() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state == groupIdle {
		return nil
	}
	return g.exited
}

// ExitErr returns the first fatal error of an entry, or nil.
func (g *Group) ExitErr() error {
	return g.getFatalErr()
}

// exitError wraps the reason exiter stopped serving, ErrUnexpectedExit for a
// nil ExitErr, with the entry's name.
func exitError(name string, exiter Exiter) error {
	err := exiter.ExitErr()
	if err == nil {
		err = ErrUnexpectedExit
	}
	return fmt.Errorf("lifecycle: %s failed: %w", name, err)
}

func (g *Group) closeQuit() {
	g.quitOnce.Do(func() { close(g.quit) })
}

// Start starts every registered entry in registration order. If an entry fails
// to start, Start shuts the started ones down in reverse order and returns the
// error; the Group is then done, so later Start and Add return ErrStopped and
// Shutdown returns nil. A Shutdown during Start cancels the startup ctx, and
// Start returns ErrStopped once the started entries are shut down.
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
	startCtx, startCancel := context.WithCancel(ctx)
	startDone := make(chan struct{})
	g.state = groupStarting
	g.startDone = startDone
	g.startCancel = startCancel
	g.mu.Unlock()

	defer func() {
		startCancel()
		close(startDone)
	}()

	for _, entry := range entries {
		g.mu.Lock()
		stopReq := g.stopRequested
		g.mu.Unlock()
		if stopReq {
			return ErrStopped
		}

		if err := entry.svc.Start(startCtx); err != nil {
			g.mu.Lock()
			if g.stopRequested {
				// Shutdown canceled startCtx and shuts the started entries
				// down; this entry's Start failed because of it.
				g.mu.Unlock()
				return ErrStopped
			}
			var toRollback []namedService
			if !g.stopRequested {
				// Keep state in groupStarting (and startDone open) while
				// rolling back so concurrent Start/Shutdown wait for drain.
				toRollback = g.started
				g.started = nil
			}
			g.mu.Unlock()

			var rbErr error
			if len(toRollback) > 0 {
				g.closeQuit()
				rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), g.cfg.shutdownTimeout)
				rbErr = g.shutdownReverse(rbCtx, toRollback)
				cancel()
			}

			g.mu.Lock()
			g.startCancel = nil
			if !g.stopRequested && g.state == groupStarting {
				// The rolled-back entries cannot start again, so the Group is
				// done: later Start and Add report ErrStopped.
				g.state = groupStopped
				g.startDone = nil
				g.startedTaken = true
				g.finish()
			}
			g.mu.Unlock()
			return errors.Join(fmt.Errorf("lifecycle: start %s: %w", entry.name, err), rbErr)
		}

		g.mu.Lock()
		taken := g.startedTaken
		stopReq = g.stopRequested
		if !taken {
			g.started = append(g.started, entry)
		}
		g.mu.Unlock()
		if exiter, ok := entry.svc.(Exiter); ok && !taken {
			if exited := exiter.Exited(); exited != nil {
				go g.watch(entry, exiter, exited)
			}
		}
		if taken {
			orphanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), g.cfg.shutdownTimeout)
			_ = entry.svc.Shutdown(orphanCtx)
			cancel()
			return ErrStopped
		}
		if stopReq {
			return ErrStopped
		}
	}

	g.mu.Lock()
	g.startCancel = nil
	if g.stopRequested {
		g.mu.Unlock()
		return ErrStopped
	}
	g.state = groupRunning
	g.startDone = nil
	g.mu.Unlock()
	close(g.ready)
	return nil
}

// Shutdown shuts down started entries in reverse registration order, joining
// any errors. Concurrent callers wait until the drain finishes or their own
// ctx expires. Shutdown also cancels any in-flight startup and unblocks an
// active Group.Run.
func (g *Group) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	g.mu.Lock()
	g.stopRequested = true
	g.stopOnce.Do(func() { close(g.stopCh) })
	g.closeQuit()
	if g.startCancel != nil {
		g.startCancel()
	}

	switch g.state {
	case groupIdle:
		g.state = groupStopped
		g.startedTaken = true
		g.finish()
		g.mu.Unlock()
		return nil
	case groupStopping, groupStopped:
		done := g.shutdownDone
		g.mu.Unlock()
		select {
		case <-done:
			return g.getShutdownErr()
		default:
		}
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

	var waitErr error
	if wasStarting && startDone != nil {
		select {
		case <-startDone:
		default:
			select {
			case <-startDone:
			case <-ctx.Done():
				waitErr = ctx.Err()
			}
		}
	}

	g.mu.Lock()
	started := g.started
	g.started = nil
	g.startedTaken = true
	g.mu.Unlock()

	err := errors.Join(waitErr, g.shutdownReverse(ctx, started))

	g.mu.Lock()
	g.shutdownErr = err
	g.state = groupStopped
	g.finish()
	g.mu.Unlock()
	return err
}

func (g *Group) getShutdownErr() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.shutdownErr
}

func (g *Group) getFatalErr() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.fatalErr
}

func (g *Group) isStopRequested() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stopRequested
}

// Run starts the group, blocks until Shutdown is called, ctx ends, or an
// entry fails, and then ensures the group is shut down in reverse order. It
// returns the fatal error, if any, joined with the shutdown error. Calling Shutdown(ctx) performs graceful shutdown with the caller's
// budget; ending Run's ctx shuts down within WithShutdownTimeout.
func (g *Group) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := g.Start(ctx); err != nil {
		if g.isStopRequested() {
			<-g.shutdownDone
			return joinErrors(g.getFatalErr(), g.getShutdownErr())
		}
		return err
	}

	var fatalErr error
	select {
	case <-g.stopCh:
		<-g.shutdownDone
		return joinErrors(g.getFatalErr(), g.getShutdownErr())
	case <-ctx.Done():
	case fatalErr = <-g.fatalCh:
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), g.cfg.shutdownTimeout)
	defer cancel()
	shutdownErr := g.Shutdown(shutdownCtx)
	if fatalErr == nil {
		// A fatal error recorded while ctx ended is kept.
		fatalErr = g.getFatalErr()
	}
	return joinErrors(fatalErr, shutdownErr)
}

// shutdownReverse shuts entries down in reverse order. An entry that already
// stopped on its own after the Group began shutting down, so watch left it,
// adds its exit error.
func (g *Group) shutdownReverse(ctx context.Context, entries []namedService) error {
	var errs []error
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if err := g.unreportedExit(entry); err != nil {
			errs = append(errs, err)
		}
		if err := entry.svc.Shutdown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("lifecycle: shutdown %s: %w", entry.name, err))
		}
	}
	return errors.Join(errs...)
}

// unreportedExit returns the exit error of entry when it has stopped on its
// own and watch did not report it.
func (g *Group) unreportedExit(entry namedService) error {
	exiter, ok := entry.svc.(Exiter)
	if !ok {
		return nil
	}
	exited := exiter.Exited()
	if exited == nil {
		return nil
	}
	select {
	case <-exited:
	default:
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if entry.state == nil || entry.state.reported {
		return nil
	}
	entry.state.reported = true
	return exitError(entry.name, exiter)
}

// joinErrors joins the non-nil errs, returning a single error unwrapped so
// errors.Is identity holds for callers that join it again.
func joinErrors(errs ...error) error {
	var kept []error
	for _, err := range errs {
		if err != nil {
			kept = append(kept, err)
		}
	}
	switch len(kept) {
	case 0:
		return nil
	case 1:
		return kept[0]
	default:
		return errors.Join(kept...)
	}
}
