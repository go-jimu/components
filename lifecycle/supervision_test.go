package lifecycle_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/lifecycle"
)

// Intent: a Runner whose Run returns nil before Shutdown has stopped serving
// silently; the supervisor must treat that as fatal, not as a clean exit.
func TestAdaptReportsUnexpectedExit(t *testing.T) {
	fatal := make(chan error, 1)
	svc := lifecycle.Adapt("quitter", &fakeRunner{onRun: func(context.Context, context.Context) error { return nil }},
		lifecycle.WithOnFatal(func(_ string, err error) { fatal <- err }))
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case err := <-fatal:
		if !errors.Is(err, lifecycle.ErrUnexpectedExit) {
			t.Fatalf("onFatal err = %v, want ErrUnexpectedExit", err)
		}
	case <-time.After(time.Second):
		t.Fatal("onFatal not called for a Run that exited before Shutdown")
	}
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

func TestGroupRunReturnsOnUnexpectedExit(t *testing.T) {
	g := lifecycle.NewGroup(lifecycle.WithShutdownTimeout(time.Second))
	if err := g.AddRunner("quitter", &fakeRunner{onRun: func(context.Context, context.Context) error { return nil }}); err != nil {
		t.Fatalf("AddRunner: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- g.Run(context.Background()) }()
	select {
	case err := <-done:
		if !errors.Is(err, lifecycle.ErrUnexpectedExit) {
			t.Fatalf("Run err = %v, want ErrUnexpectedExit", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Group.Run kept running after a Runner exited before Shutdown")
	}
}

// Intent: an error Run returns while draining (such as a failed flush) is
// part of the shutdown outcome and must not be dropped.
func TestAdaptShutdownReturnsRunErrorDuringDrain(t *testing.T) {
	flushErr := errors.New("flush failed")
	running := make(chan struct{})
	runner := &fakeRunner{onRun: func(stopCtx, _ context.Context) error {
		close(running)
		<-stopCtx.Done()
		return flushErr
	}}
	fatalCalled := make(chan struct{}, 1)
	svc := lifecycle.Adapt("flusher", runner,
		lifecycle.WithOnFatal(func(string, error) { fatalCalled <- struct{}{} }))
	if err := svc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-running
	if err := svc.Shutdown(context.Background()); !errors.Is(err, flushErr) {
		t.Fatalf("Shutdown err = %v, want flushErr", err)
	}
	select {
	case <-fatalCalled:
		t.Fatal("onFatal called for an error returned during requested shutdown")
	default:
	}
}

func TestGroupShutdownReturnsRunErrorDuringDrain(t *testing.T) {
	flushErr := errors.New("flush failed")
	g := lifecycle.NewGroup()
	running := make(chan struct{})
	if err := g.AddRunner("flusher", &fakeRunner{onRun: func(stopCtx, _ context.Context) error {
		close(running)
		<-stopCtx.Done()
		return flushErr
	}}); err != nil {
		t.Fatalf("AddRunner: %v", err)
	}
	if err := g.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-running
	if err := g.Shutdown(context.Background()); !errors.Is(err, flushErr) {
		t.Fatalf("Shutdown err = %v, want flushErr", err)
	}
}

// Intent: a Group whose Start failed has rolled its entries back, and those
// entries cannot start again, so the Group is done: a retry reports
// ErrStopped instead of a confusing error from an entry.
func TestGroupFailedStartIsTerminal(t *testing.T) {
	startBoom := errors.New("port in use")
	g := lifecycle.NewGroup(lifecycle.WithShutdownTimeout(time.Second))
	if err := g.AddRunner("relay", &fakeRunner{}); err != nil {
		t.Fatalf("AddRunner: %v", err)
	}
	if err := g.Add("rpc", &recordingService{name: "rpc", mu: new(sync.Mutex), events: new([]string), startErr: startBoom}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	if err := g.Start(context.Background()); !errors.Is(err, startBoom) {
		t.Fatalf("Start err = %v, want startBoom", err)
	}
	if err := g.Start(context.Background()); !errors.Is(err, lifecycle.ErrStopped) {
		t.Fatalf("second Start err = %v, want ErrStopped", err)
	}
	if err := g.Add("late", &recordingService{name: "late", mu: new(sync.Mutex), events: new([]string)}); !errors.Is(err, lifecycle.ErrStopped) {
		t.Fatalf("Add after failed Start = %v, want ErrStopped", err)
	}
	if err := g.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown after failed Start: %v", err)
	}
}
