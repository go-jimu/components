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

	// ErrUnexpectedExit reports that a Runner's Run returned nil before
	// Shutdown was called: the Runner stopped serving without being asked to,
	// so Adapt escalates it as a fatal error. See "Supervision".
	ErrUnexpectedExit = errors.New("lifecycle: runner exited before shutdown")
)

// Service is a background component driven by Start and Shutdown lifecycle
// hooks. Start validates readiness and begins serving work; Shutdown performs
// two-phase graceful shutdown bounded by ctx and is idempotent. See "Services
// and runners".
type Service interface {
	Start(ctx context.Context) error
	Shutdown(ctx context.Context) error
}

// Runner is a background component driven by a blocking Run loop and a
// two-phase Shutdown. Run blocks until Shutdown has drained it or its ctx
// ends; an earlier return, nil included, means it stopped serving. See
// "Services and runners" and "Two-phase shutdown".
type Runner interface {
	Run(ctx context.Context) error
	Shutdown(ctx context.Context) error
}
