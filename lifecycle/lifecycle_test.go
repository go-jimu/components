package lifecycle_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/lifecycle"
)

func TestGateTwoPhaseShutdownGracefulDrain(t *testing.T) {
	var gate lifecycle.Gate
	stopCtx, workCtx, done, err := gate.Begin(context.Background())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	// Second Begin while active returns ErrAlreadyRunning.
	if _, _, _, err := gate.Begin(context.Background()); !errors.Is(err, lifecycle.ErrAlreadyRunning) {
		t.Fatalf("second Begin = %v, want ErrAlreadyRunning", err)
	}

	draining := make(chan struct{})
	releaseWork := make(chan struct{})
	go func() {
		defer done()
		<-stopCtx.Done()
		// Phase 1: workCtx MUST still be alive while draining!
		if workCtx.Err() != nil {
			t.Errorf("workCtx canceled prematurely during graceful drain: %v", workCtx.Err())
		}
		close(draining)
		<-releaseWork
	}()

	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- gate.Shutdown(context.Background())
	}()

	<-draining
	if !gate.Stopped() {
		t.Fatal("gate.Stopped() should be true once Shutdown starts")
	}
	close(releaseWork)

	if err := <-shutdownDone; err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	// Idempotent repeat Shutdown returns nil.
	if err := gate.Shutdown(context.Background()); err != nil {
		t.Fatalf("repeat Shutdown: %v", err)
	}
	// Begin after Shutdown returns ErrStopped.
	if _, _, _, err := gate.Begin(context.Background()); !errors.Is(err, lifecycle.ErrStopped) {
		t.Fatalf("Begin after Shutdown = %v, want ErrStopped", err)
	}
}

func TestGateShutdownTimeoutForcesWorkCancel(t *testing.T) {
	var gate lifecycle.Gate
	stopCtx, workCtx, done, err := gate.Begin(context.Background())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	workCanceled := make(chan struct{})
	go func() {
		defer done()
		<-stopCtx.Done()
		<-workCtx.Done()
		close(workCanceled)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := gate.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown = %v, want DeadlineExceeded", err)
	}
	select {
	case <-workCanceled:
	case <-time.After(time.Second):
		t.Fatal("workCtx was not canceled after Shutdown deadline")
	}
}

func TestGateShutdownBeforeBegin(t *testing.T) {
	var gate lifecycle.Gate
	if err := gate.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown before Begin: %v", err)
	}
	if _, _, _, err := gate.Begin(context.Background()); !errors.Is(err, lifecycle.ErrStopped) {
		t.Fatalf("Begin after pre-Shutdown = %v, want ErrStopped", err)
	}
}

type fakeRunner struct {
	gate     lifecycle.Gate
	onRun    func(stopCtx, workCtx context.Context) error
	sawValue any
	ctxKey   any
}

func (r *fakeRunner) Run(ctx context.Context) error {
	if r.ctxKey != nil {
		r.sawValue = ctx.Value(r.ctxKey)
	}
	stopCtx, workCtx, done, err := r.gate.Begin(ctx)
	if err != nil {
		if errors.Is(err, lifecycle.ErrStopped) {
			return nil
		}
		return err
	}
	defer done()
	if r.onRun != nil {
		return r.onRun(stopCtx, workCtx)
	}
	<-stopCtx.Done()
	return nil
}

func (r *fakeRunner) Shutdown(ctx context.Context) error {
	return r.gate.Shutdown(ctx)
}

func TestAdaptFatalEscalationAndRunContext(t *testing.T) {
	type key struct{}
	boom := errors.New("broker disconnected permanently")
	runner := &fakeRunner{
		ctxKey: key{},
		onRun: func(context.Context, context.Context) error {
			return boom
		},
	}

	fatalCh := make(chan error, 1)
	svc := lifecycle.Adapt("kafka", runner,
		lifecycle.WithRunContext(func() context.Context {
			return context.WithValue(context.Background(), key{}, "scoped-val")
		}),
		lifecycle.WithOnFatal(func(name string, err error) {
			if name != "kafka" {
				t.Errorf("fatal name = %q, want kafka", name)
			}
			fatalCh <- err
		}),
	)

	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case err := <-fatalCh:
		if !errors.Is(err, boom) {
			t.Fatalf("fatal err = %v, want boom", err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for fatal callback")
	}
	if runner.sawValue != "scoped-val" {
		t.Fatalf("run ctx value = %v, want scoped-val", runner.sawValue)
	}
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestAdaptValidation(t *testing.T) {
	svc := lifecycle.Adapt("nil", nil)
	if err := svc.Start(context.Background()); !errors.Is(err, lifecycle.ErrNilRunner) {
		t.Fatalf("Start nil runner = %v, want ErrNilRunner", err)
	}
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown nil runner = %v", err)
	}

	r := &fakeRunner{}
	svc = lifecycle.Adapt("ok", r)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := svc.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start canceled ctx = %v, want Canceled", err)
	}
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := svc.Start(context.Background()); !errors.Is(err, lifecycle.ErrAlreadyRunning) {
		t.Fatalf("second Start = %v, want ErrAlreadyRunning", err)
	}
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := svc.Start(context.Background()); !errors.Is(err, lifecycle.ErrStopped) {
		t.Fatalf("Start after Shutdown = %v, want ErrStopped", err)
	}
}

type recordingService struct {
	name     string
	mu       *sync.Mutex
	events   *[]string
	startErr error
	stopErr  error
}

func (s *recordingService) Start(context.Context) error {
	s.mu.Lock()
	*s.events = append(*s.events, "start:"+s.name)
	s.mu.Unlock()
	return s.startErr
}

func (s *recordingService) Shutdown(context.Context) error {
	s.mu.Lock()
	*s.events = append(*s.events, "stop:"+s.name)
	s.mu.Unlock()
	return s.stopErr
}

func TestGroupOrderingAndRollback(t *testing.T) {
	t.Run("starts in order and shuts down in reverse order", func(t *testing.T) {
		var mu sync.Mutex
		var events []string
		g := lifecycle.NewGroup()
		_ = g.Add("outbox", &recordingService{name: "outbox", mu: &mu, events: &events})
		_ = g.Add("kafka", &recordingService{name: "kafka", mu: &mu, events: &events})
		_ = g.Add("rpc", &recordingService{name: "rpc", mu: &mu, events: &events})

		if err := g.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if err := g.Shutdown(context.Background()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		want := []string{"start:outbox", "start:kafka", "start:rpc", "stop:rpc", "stop:kafka", "stop:outbox"}
		if !slices.Equal(events, want) {
			t.Fatalf("events = %v, want %v", events, want)
		}
	})

	t.Run("startup failure rolls back started services in reverse", func(t *testing.T) {
		var mu sync.Mutex
		var events []string
		startBoom := errors.New("port in use")
		g := lifecycle.NewGroup(lifecycle.WithShutdownTimeout(time.Second))
		_ = g.Add("outbox", &recordingService{name: "outbox", mu: &mu, events: &events})
		_ = g.Add("kafka", &recordingService{name: "kafka", mu: &mu, events: &events})
		_ = g.Add("rpc", &recordingService{name: "rpc", mu: &mu, events: &events, startErr: startBoom})

		err := g.Start(context.Background())
		if !errors.Is(err, startBoom) {
			t.Fatalf("Start err = %v, want startBoom", err)
		}
		want := []string{"start:outbox", "start:kafka", "start:rpc", "stop:kafka", "stop:outbox"}
		if !slices.Equal(events, want) {
			t.Fatalf("events = %v, want %v", events, want)
		}
	})

	t.Run("Add rejects nil", func(t *testing.T) {
		g := lifecycle.NewGroup()
		if err := g.Add("a", nil); !errors.Is(err, lifecycle.ErrNilService) {
			t.Fatalf("Add nil = %v, want ErrNilService", err)
		}
		if err := g.AddRunner("b", nil); !errors.Is(err, lifecycle.ErrNilRunner) {
			t.Fatalf("AddRunner nil = %v, want ErrNilRunner", err)
		}
	})
}

func TestGroupRunEscalatesFatalRunnerError(t *testing.T) {
	var mu sync.Mutex
	var events []string
	fatalErr := errors.New("fatal consumer error")

	var groupFatalName string
	g := lifecycle.NewGroup(
		lifecycle.WithShutdownTimeout(time.Second),
		lifecycle.WithGroupOnFatal(func(name string, _ error) {
			mu.Lock()
			groupFatalName = name
			mu.Unlock()
		}),
	)
	_ = g.Add("outbox", &recordingService{name: "outbox", mu: &mu, events: &events})
	_ = g.AddRunner("kafka", &fakeRunner{
		onRun: func(context.Context, context.Context) error {
			time.Sleep(10 * time.Millisecond)
			return fatalErr
		},
	})

	err := g.Run(context.Background())
	if !errors.Is(err, fatalErr) {
		t.Fatalf("Group.Run err = %v, want fatalErr", err)
	}
	mu.Lock()
	gotName := groupFatalName
	gotEvents := slices.Clone(events)
	mu.Unlock()
	if gotName != "kafka" {
		t.Fatalf("group fatal name = %q, want kafka", gotName)
	}
	if !slices.Equal(gotEvents, []string{"start:outbox", "stop:outbox"}) {
		t.Fatalf("events = %v, want [start:outbox stop:outbox]", gotEvents)
	}
}

func TestAdaptOnFatalCanCallShutdownWithoutDeadlock(t *testing.T) {
	boom := errors.New("fatal")
	r := &fakeRunner{
		onRun: func(context.Context, context.Context) error { return boom },
	}
	done := make(chan error, 1)
	var svc lifecycle.Service
	svc = lifecycle.Adapt("fatal-svc", r, lifecycle.WithOnFatal(func(_ string, _ error) {
		done <- svc.Shutdown(context.Background())
	}))
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Shutdown from onFatal = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("deadlock when onFatal invoked Shutdown")
	}
}

type blockingStartService struct {
	entered chan struct{}
	release chan struct{}
	stopped chan struct{}
}

func (s *blockingStartService) Start(context.Context) error {
	close(s.entered)
	<-s.release
	return nil
}

func (s *blockingStartService) Shutdown(context.Context) error {
	close(s.stopped)
	return nil
}

func TestGroupConcurrentStartAndShutdownDrainsAllStarted(t *testing.T) {
	svc1 := &blockingStartService{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		stopped: make(chan struct{}),
	}
	var mu sync.Mutex
	var events []string
	svc2 := &recordingService{name: "second", mu: &mu, events: &events}

	g := lifecycle.NewGroup()
	_ = g.Add("first", svc1)
	_ = g.Add("second", svc2)

	startErr := make(chan error, 1)
	go func() { startErr <- g.Start(context.Background()) }()
	<-svc1.entered

	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- g.Shutdown(context.Background()) }()

	// Release svc1 Start so Group observes stopRequested and lets Shutdown drain svc1 without starting svc2.
	time.Sleep(10 * time.Millisecond)
	close(svc1.release)

	if err := <-startErr; !errors.Is(err, lifecycle.ErrStopped) {
		t.Fatalf("Start = %v, want ErrStopped", err)
	}
	if err := <-shutdownErr; err != nil {
		t.Fatalf("Shutdown = %v", err)
	}
	select {
	case <-svc1.stopped:
	case <-time.After(time.Second):
		t.Fatal("svc1 was leaked instead of shut down")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 0 {
		t.Fatalf("svc2 should not have started: %v", events)
	}
}

type slowShutdownService struct {
	entered chan struct{}
	release chan struct{}
}

func (s *slowShutdownService) Start(context.Context) error { return nil }
func (s *slowShutdownService) Shutdown(context.Context) error {
	close(s.entered)
	<-s.release
	return nil
}

func TestGroupConcurrentShutdownWaitsForDrain(t *testing.T) {
	svc := &slowShutdownService{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	g := lifecycle.NewGroup()
	_ = g.Add("slow", svc)
	if err := g.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan error, 1)
	go func() { firstDone <- g.Shutdown(context.Background()) }()
	<-svc.entered

	secondDone := make(chan error, 1)
	go func() { secondDone <- g.Shutdown(context.Background()) }()

	select {
	case err := <-secondDone:
		t.Fatalf("second Shutdown returned early (%v) before drain finished", err)
	case <-time.After(30 * time.Millisecond):
	}

	close(svc.release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first Shutdown = %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second Shutdown = %v", err)
	}
}

func TestGroupShutdownUnblocksGroupRunAndRejectsLateAdd(t *testing.T) {
	ready := make(chan struct{})
	g := lifecycle.NewGroup()
	_ = g.AddRunner("r", &fakeRunner{
		onRun: func(stopCtx, _ context.Context) error {
			close(ready)
			<-stopCtx.Done()
			return nil
		},
	})

	runDone := make(chan error, 1)
	go func() { runDone <- g.Run(context.Background()) }()
	<-ready

	if err := g.Add("late", &recordingService{}); !errors.Is(err, lifecycle.ErrAlreadyRunning) {
		t.Fatalf("Add while running = %v, want ErrAlreadyRunning", err)
	}

	if err := g.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown = %v", err)
	}
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Group.Run = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Group.Shutdown failed to unblock Group.Run")
	}

	if err := g.Add("after-stop", &recordingService{}); !errors.Is(err, lifecycle.ErrStopped) {
		t.Fatalf("Add after stop = %v, want ErrStopped", err)
	}
}
