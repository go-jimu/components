package lifecycle

import (
	"context"
	"errors"
)

var (
	// ErrAlreadyRunning reports that Start or Run was called while the
	// component is already active.
	ErrAlreadyRunning = errors.New("lifecycle: already running")

	// ErrStopped reports that Start or Gate.Begin was called after Shutdown
	// already ran. Runner.Run implementations typically treat ErrStopped from
	// Gate.Begin as a clean no-op and return nil.
	ErrStopped = errors.New("lifecycle: already stopped")

	// ErrNilRunner reports that Adapt or Group.AddRunner received a nil
	// Runner.
	ErrNilRunner = errors.New("lifecycle: runner is nil")

	// ErrNilService reports that Group.Add received a nil Service.
	ErrNilService = errors.New("lifecycle: service is nil")

	// ErrUnexpectedExit reports that a component stopped serving before
	// Shutdown without an error: a Runner's Run returned nil, or an Exiter
	// exited with a nil ExitErr. See "Supervision".
	ErrUnexpectedExit = errors.New("lifecycle: exited before shutdown")
)

// Service is a background component driven by Start and Shutdown lifecycle
// hooks. Start returns once the component serves, or with the error that
// kept it from serving; Shutdown performs two-phase graceful shutdown bounded
// by ctx and is idempotent. A Service whose background work can stop on its
// own also implements Exiter. See "Choosing Service or Runner".
type Service interface {
	Start(ctx context.Context) error
	Shutdown(ctx context.Context) error
}

// Runner is a background component driven by a blocking Run loop and a
// two-phase Shutdown. Run blocks until Shutdown or the end of its ctx has
// drained it; an earlier return, nil included, means it stopped serving. A
// Runner that sets up before it serves also implements Readier. See
// "Choosing Service or Runner" and "Two-phase shutdown".
type Runner interface {
	Run(ctx context.Context) error
	Shutdown(ctx context.Context) error
}

// Exiter is implemented by a Service whose background work can stop on its
// own after Start returned, such as a server whose accept loop fails. Group
// watches it and treats an exit before Shutdown as fatal, even with a nil
// ExitErr. See "Supervision".
type Exiter interface {
	// Exited returns a channel closed once the Service no longer serves as a
	// whole: the background work Start began has ended, through Shutdown or
	// on its own, or, for a Group, one entry failed. It returns nil before
	// Start.
	Exited() <-chan struct{}
	// ExitErr returns why the work ended once Exited is closed: nil for a
	// clean end.
	ExitErr() error
}

// Readier is implemented by a Runner that sets up before it serves, such as
// a consumer that joins its group or a server that binds its listener. Adapt
// waits for it in Start, so a setup failure fails Start. See "Readiness".
type Readier interface {
	// Ready returns a channel closed once Run serves. It returns the same
	// channel on every call.
	Ready() <-chan struct{}
}
