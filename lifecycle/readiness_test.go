package lifecycle_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jimu/components/lifecycle"
)

// Intent: ending Run's ctx drains like Shutdown: the loop stops taking work,
// and in-flight work keeps a live ctx with Run's values until it finishes.
func TestGateRunContextEndDrainsGracefully(t *testing.T) {
	type key struct{}
	var gate lifecycle.Gate
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "v"))
	release := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		stopCtx, workCtx, done, err := gate.Begin(ctx)
		if err != nil {
			result <- err
			return
		}
		defer done()
		<-stopCtx.Done()
		<-release // in-flight work finishing
		switch {
		case workCtx.Err() != nil:
			result <- errors.New("workCtx canceled during the drain")
		case workCtx.Value(key{}) != "v":
			result <- errors.New("workCtx lost Run's values")
		default:
			result <- nil
		}
	}()

	cancel()
	time.Sleep(20 * time.Millisecond)
	close(release)
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after its ctx ended")
	}
}

func TestGateReadyClosesOnceOnMarkReady(t *testing.T) {
	var gate lifecycle.Gate
	ready := gate.Ready()
	select {
	case <-ready:
		t.Fatal("Ready closed before MarkReady")
	default:
	}
	gate.MarkReady()
	gate.MarkReady()
	select {
	case <-ready:
	default:
		t.Fatal("Ready not closed after MarkReady")
	}
	if gate.Ready() != ready {
		t.Fatal("Ready returned a different channel")
	}
}

// readyRunner sets up in setup, marks itself ready, and serves until stopped.
type readyRunner struct {
	gate     lifecycle.Gate
	setup    func(stopCtx context.Context) error
	noReady  bool // return setup's result without marking ready
	afterRdy func() error
	runs     atomic.Int32
}

func (r *readyRunner) Ready() <-chan struct{} { return r.gate.Ready() }

func (r *readyRunner) Run(ctx context.Context) error {
	r.runs.Add(1)
	stopCtx, _, done, err := r.gate.Begin(ctx)
	if err != nil {
		if errors.Is(err, lifecycle.ErrStopped) {
			return nil
		}
		return err
	}
	defer done()
	if r.setup != nil {
		if err := r.setup(stopCtx); err != nil || r.noReady {
			return err
		}
	}
	r.gate.MarkReady()
	if r.afterRdy != nil {
		return r.afterRdy()
	}
	<-stopCtx.Done()
	return nil
}

func (r *readyRunner) Shutdown(ctx context.Context) error { return r.gate.Shutdown(ctx) }

func TestAdaptStartWaitsForReadiness(t *testing.T) {
	proceed := make(chan struct{})
	r := &readyRunner{setup: func(context.Context) error {
		<-proceed
		return nil
	}}
	svc := lifecycle.Adapt("consumer", r)
	started := make(chan error, 1)
	go func() { started <- svc.Start(context.Background()) }()

	select {
	case err := <-started:
		t.Fatalf("Start returned %v before the Runner was ready", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(proceed)
	if err := <-started; err != nil {
		t.Fatalf("Start = %v", err)
	}
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown = %v", err)
	}
}

func TestAdaptStartFailsWhenRunExitsBeforeReady(t *testing.T) {
	boom := errors.New("brokers unreachable")
	cases := []struct {
		name  string
		setup error
		want  error
	}{
		{"error", boom, boom},
		{"nil", nil, lifecycle.ErrUnexpectedExit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &readyRunner{noReady: true, setup: func(context.Context) error { return c.setup }}
			var fatal atomic.Bool
			svc := lifecycle.Adapt("consumer", r, lifecycle.WithOnFatal(func(string, error) { fatal.Store(true) }))
			if err := svc.Start(context.Background()); !errors.Is(err, c.want) {
				t.Fatalf("Start = %v, want %v", err, c.want)
			}
			if err := svc.Start(context.Background()); !errors.Is(err, lifecycle.ErrStopped) {
				t.Fatalf("second Start = %v, want ErrStopped", err)
			}
			if err := svc.Shutdown(context.Background()); err != nil {
				t.Fatalf("Shutdown = %v", err)
			}
			if fatal.Load() {
				t.Fatal("onFatal called for a failed Start")
			}
		})
	}
}

func TestAdaptStartStopsRunnerWhenCtxEndsBeforeReady(t *testing.T) {
	setupStopped := make(chan struct{})
	r := &readyRunner{setup: func(stopCtx context.Context) error {
		<-stopCtx.Done()
		close(setupStopped)
		return stopCtx.Err()
	}}
	var fatal atomic.Bool
	svc := lifecycle.Adapt("consumer", r, lifecycle.WithOnFatal(func(string, error) { fatal.Store(true) }))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := svc.Start(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Start = %v, want DeadlineExceeded", err)
	}
	select {
	case <-setupStopped:
	case <-time.After(time.Second):
		t.Fatal("Runner not stopped after Start's ctx ended")
	}
	exiter := svc.(lifecycle.Exiter)
	select {
	case <-exiter.Exited():
	case <-time.After(time.Second):
		t.Fatal("Run did not return")
	}
	if fatal.Load() {
		t.Fatal("onFatal called for a failed Start")
	}
}

func TestAdaptExitAfterReadyIsFatal(t *testing.T) {
	boom := errors.New("session expired")
	r := &readyRunner{afterRdy: func() error { return boom }}
	fatal := make(chan error, 1)
	svc := lifecycle.Adapt("consumer", r, lifecycle.WithOnFatal(func(_ string, err error) { fatal <- err }))
	if err := svc.Start(context.Background()); err != nil && !errors.Is(err, boom) {
		t.Fatalf("Start = %v", err)
	} else if err == nil {
		select {
		case got := <-fatal:
			if !errors.Is(got, boom) {
				t.Fatalf("fatal = %v, want %v", got, boom)
			}
		case <-time.After(time.Second):
			t.Fatal("no fatal after Run exited")
		}
	}
	// Either Start saw the exit (it raced ready) or onFatal did; never both,
	// never neither.
	exiter := svc.(lifecycle.Exiter)
	<-exiter.Exited()
	if !errors.Is(exiter.ExitErr(), boom) {
		t.Fatalf("ExitErr = %v, want %v", exiter.ExitErr(), boom)
	}
}

// exitingService is a Service whose background work can stop on its own.
type exitingService struct {
	mu       sync.Mutex
	done     chan struct{}
	err      error
	once     sync.Once
	shutdown atomic.Int32
}

func (s *exitingService) Start(context.Context) error {
	s.mu.Lock()
	s.done = make(chan struct{})
	s.mu.Unlock()
	return nil
}

func (s *exitingService) exit(err error) {
	s.once.Do(func() {
		s.mu.Lock()
		s.err = err
		s.mu.Unlock()
		close(s.done)
	})
}

func (s *exitingService) Shutdown(context.Context) error {
	s.shutdown.Add(1)
	s.exit(nil)
	return nil
}

func (s *exitingService) Exited() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

func (s *exitingService) ExitErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func TestGroupEscalatesExiterServiceExit(t *testing.T) {
	boom := errors.New("accept: too many open files")
	for _, c := range []struct {
		name string
		err  error
		want error
	}{
		{"error", boom, boom},
		{"nil", nil, lifecycle.ErrUnexpectedExit},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := &exitingService{}
			var callbacks atomic.Int32
			g := lifecycle.NewGroup(lifecycle.WithGroupOnFatal(func(name string, err error) {
				if name == "server" && errors.Is(err, c.want) {
					callbacks.Add(1)
				}
			}))
			_ = g.Add("server", svc)
			result := make(chan error, 1)
			go func() { result <- g.Run(context.Background()) }()
			time.Sleep(10 * time.Millisecond)
			svc.exit(c.err)
			select {
			case err := <-result:
				if !errors.Is(err, c.want) {
					t.Fatalf("Run = %v, want %v", err, c.want)
				}
			case <-time.After(time.Second):
				t.Fatal("Group.Run did not return after the Service exited")
			}
			if callbacks.Load() != 1 {
				t.Fatalf("WithGroupOnFatal calls = %d, want 1", callbacks.Load())
			}
			if svc.shutdown.Load() != 1 {
				t.Fatalf("Shutdown calls = %d, want 1", svc.shutdown.Load())
			}
		})
	}
}

// Intent: exits caused by the Group's own Shutdown or rollback are not fatal.
func TestGroupIgnoresExitsItCaused(t *testing.T) {
	t.Run("shutdown", func(t *testing.T) {
		var fatal atomic.Bool
		g := lifecycle.NewGroup(lifecycle.WithGroupOnFatal(func(string, error) { fatal.Store(true) }))
		_ = g.Add("server", &exitingService{})
		if err := g.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := g.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
		if fatal.Load() {
			t.Fatal("Shutdown reported as fatal")
		}
	})
	t.Run("rollback", func(t *testing.T) {
		var fatal atomic.Bool
		g := lifecycle.NewGroup(lifecycle.WithGroupOnFatal(func(string, error) { fatal.Store(true) }))
		server := &exitingService{}
		_ = g.Add("server", server)
		boom := errors.New("setup failed")
		_ = g.AddRunner("consumer", &readyRunner{setup: func(context.Context) error { return boom }})
		if err := g.Start(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("Start = %v, want %v", err, boom)
		}
		if server.shutdown.Load() != 1 {
			t.Fatal("started Service not rolled back")
		}
		time.Sleep(10 * time.Millisecond)
		if fatal.Load() {
			t.Fatal("rollback reported as fatal")
		}
	})
}

// Intent: a nested Group reports both its startup failure and an entry's
// exit to the outer Group, whichever way it is added.
func TestNestedGroupReportsStartupFailureAndExit(t *testing.T) {
	t.Run("startup failure through AddRunner", func(t *testing.T) {
		boom := errors.New("setup failed")
		inner := lifecycle.NewGroup()
		_ = inner.AddRunner("consumer", &readyRunner{setup: func(context.Context) error { return boom }})
		server := &exitingService{}
		outer := lifecycle.NewGroup()
		_ = outer.Add("server", server)
		_ = outer.AddRunner("inner", inner)
		if err := outer.Start(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("outer Start = %v, want %v", err, boom)
		}
		if server.shutdown.Load() != 1 {
			t.Fatal("outer did not roll back its started entries")
		}
	})
	for _, add := range []string{"Add", "AddRunner"} {
		t.Run("exit through "+add, func(t *testing.T) {
			svc := &exitingService{}
			inner := lifecycle.NewGroup()
			_ = inner.Add("server", svc)
			outer := lifecycle.NewGroup()
			if add == "Add" {
				_ = outer.Add("inner", inner)
			} else {
				_ = outer.AddRunner("inner", inner)
			}
			result := make(chan error, 1)
			go func() { result <- outer.Run(context.Background()) }()
			select {
			case <-inner.Ready():
			case <-time.After(time.Second):
				t.Fatal("inner Group never ready")
			}
			boom := errors.New("listener closed")
			svc.exit(boom)
			select {
			case err := <-result:
				if !errors.Is(err, boom) {
					t.Fatalf("outer Run = %v, want %v", err, boom)
				}
			case <-time.After(time.Second):
				t.Fatal("outer Group did not fail after the inner entry exited")
			}
		})
	}
}

func TestGroupExitedIsNilBeforeStartAndClosesWhenDone(t *testing.T) {
	g := lifecycle.NewGroup()
	_ = g.Add("server", &exitingService{})
	if g.Exited() != nil {
		t.Fatal("Exited before Start is not nil")
	}
	if err := g.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	exited := g.Exited()
	if err := g.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	default:
		t.Fatal("Exited not closed after Shutdown")
	}
	if g.ExitErr() != nil {
		t.Fatalf("ExitErr after a clean Shutdown = %v", g.ExitErr())
	}
}

// crashRunner's Run returns its error once crash closes.
type crashRunner struct {
	err    error
	crash  chan struct{}
	exited chan struct{}
}

func (r *crashRunner) Run(context.Context) error {
	<-r.crash
	close(r.exited)
	return r.err
}

func (*crashRunner) Shutdown(context.Context) error { return nil }

// hookService runs onShutdown inside its Shutdown, like a server draining.
type hookService struct{ onShutdown func() }

func (*hookService) Start(context.Context) error { return nil }
func (s *hookService) Shutdown(context.Context) error {
	s.onShutdown()
	return nil
}

// Intent: an entry that fails on its own while the Group shuts later entries
// down is reported exactly once, in the Shutdown error, never dropped.
func TestExitDuringGroupShutdownIsReportedOnce(t *testing.T) {
	boom := errors.New("broker session lost")
	a := &crashRunner{err: boom, crash: make(chan struct{}), exited: make(chan struct{})}
	var callbacks atomic.Int32
	g := lifecycle.NewGroup(lifecycle.WithGroupOnFatal(func(string, error) { callbacks.Add(1) }))
	_ = g.AddRunner("a", a)
	_ = g.Add("b", &hookService{onShutdown: func() {
		close(a.crash) // a fails on its own while b drains
		<-a.exited
		time.Sleep(10 * time.Millisecond) // let a watcher run, if it would
	}})
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- g.Run(ctx) }()
	<-g.Ready()
	cancel()
	err := <-runErr
	if !errors.Is(err, boom) || strings.Count(err.Error(), boom.Error()) != 1 {
		t.Fatalf("Run = %v, want %v once", err, boom)
	}
	if callbacks.Load() != 0 {
		t.Fatalf("fatal callbacks = %d, want 0 during shutdown", callbacks.Load())
	}
}

// Intent: a fatal exit before shutdown is reported once, not again by the
// shutdown that follows.
func TestFatalExitIsNotRepeatedByShutdown(t *testing.T) {
	boom := errors.New("listener closed")
	svc := &exitingService{}
	g := lifecycle.NewGroup()
	_ = g.Add("server", svc)
	runErr := make(chan error, 1)
	go func() { runErr <- g.Run(context.Background()) }()
	<-g.Ready()
	svc.exit(boom)
	err := <-runErr
	if !errors.Is(err, boom) || strings.Count(err.Error(), boom.Error()) != 1 {
		t.Fatalf("Run = %v, want %v once", err, boom)
	}
}

// Intent: the documented Group.Start result holds with a Readier entry.
func TestShutdownDuringReadierStartReturnsErrStopped(t *testing.T) {
	g := lifecycle.NewGroup()
	_ = g.AddRunner("consumer", &readyRunner{setup: func(stopCtx context.Context) error {
		<-stopCtx.Done()
		return stopCtx.Err()
	}})
	startErr := make(chan error, 1)
	go func() { startErr <- g.Start(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	_ = g.Shutdown(context.Background())
	if err := <-startErr; !errors.Is(err, lifecycle.ErrStopped) {
		t.Fatalf("Start = %v, want ErrStopped", err)
	}
}

type failingShutdown struct{ err error }

func (failingShutdown) Start(context.Context) error      { return nil }
func (s failingShutdown) Shutdown(context.Context) error { return s.err }

func TestNestedGroupShutdownErrorOnce(t *testing.T) {
	flush := errors.New("flush failed")
	inner := lifecycle.NewGroup()
	_ = inner.Add("db", failingShutdown{err: flush})
	outer := lifecycle.NewGroup()
	_ = outer.AddRunner("inner", inner)
	if err := outer.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := outer.Shutdown(context.Background())
	if !errors.Is(err, flush) || strings.Count(err.Error(), flush.Error()) != 1 {
		t.Fatalf("Shutdown = %v, want %v once", err, flush)
	}
}
