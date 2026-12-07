package task

import (
	"errors"
	"testing"
	"time"
)

// Intent: Cron schedules should preserve expression and timezone semantics so
// provider adapters can register the same schedule without importing cron SDKs.
func TestCronScheduleCapturesSpecAndLocation(t *testing.T) {
	schedule, err := CronSchedule("0 2 * * *", WithLocation("Asia/Shanghai"))
	if err != nil {
		t.Fatalf("CronSchedule: %v", err)
	}

	if schedule.Kind() != ScheduleKindCron {
		t.Fatalf("kind = %q, want %q", schedule.Kind(), ScheduleKindCron)
	}
	if schedule.Spec() != "0 2 * * *" {
		t.Fatalf("spec = %q", schedule.Spec())
	}
	if schedule.Location() != "Asia/Shanghai" {
		t.Fatalf("location = %q", schedule.Location())
	}
	if schedule.Interval() != 0 {
		t.Fatalf("interval = %v, want 0", schedule.Interval())
	}
	if err := schedule.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

// Intent: PeriodicRegistrar should be a provider-neutral registration contract
// for periodic tasks, decoupled from runtime lifecycle.
func TestPeriodicRegistrarRegistersPeriodic(t *testing.T) {
	scheduler := &recordingPeriodicRegistrar{}
	var contract PeriodicRegistrar = scheduler
	tsk, err := New(Definition{Kind: "billing.generate_invoices.v1"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	schedule, err := IntervalSchedule(time.Hour)
	if err != nil {
		t.Fatalf("IntervalSchedule: %v", err)
	}
	periodic, err := NewPeriodic("billing.hourly_invoices", schedule, tsk)
	if err != nil {
		t.Fatalf("NewPeriodic: %v", err)
	}

	if err := contract.RegisterPeriodic(periodic); err != nil {
		t.Fatalf("RegisterPeriodic: %v", err)
	}
	if scheduler.periodic.Name() != "billing.hourly_invoices" {
		t.Fatalf("registered periodic task = %q", scheduler.periodic.Name())
	}
}

type recordingPeriodicRegistrar struct {
	periodic Periodic
}

func (s *recordingPeriodicRegistrar) RegisterPeriodic(periodic Periodic) error {
	s.periodic = periodic
	return nil
}

// Intent: The shared contract should define a portable cron shape instead of
// silently accepting provider-specific seconds fields or descriptors.
func TestCronScheduleRejectsUnsupportedCronDialect(t *testing.T) {
	tests := []struct {
		name string
		spec string
	}{
		{name: "empty field list", spec: "0 2 * *"},
		{name: "seconds field", spec: "0 0 2 * * *"},
		{name: "descriptor", spec: "@daily"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CronSchedule(tt.spec)

			if !errors.Is(err, ErrInvalidSchedule) {
				t.Fatalf("error = %v, want ErrInvalidSchedule", err)
			}
		})
	}
}

// Intent: Timezone names should fail at construction time so adapters do not
// defer an invalid schedule until runtime registration.
func TestCronScheduleRejectsInvalidLocation(t *testing.T) {
	_, err := CronSchedule("0 2 * * *", WithLocation("Mars/Base"))

	if !errors.Is(err, ErrInvalidScheduleLocation) {
		t.Fatalf("error = %v, want ErrInvalidScheduleLocation", err)
	}
}

// Intent: Interval schedules should preserve duration semantics separately
// from cron expressions so adapters can map them to provider periodic syntax.
func TestIntervalScheduleCapturesInterval(t *testing.T) {
	schedule, err := IntervalSchedule(15 * time.Minute)
	if err != nil {
		t.Fatalf("IntervalSchedule: %v", err)
	}

	if schedule.Kind() != ScheduleKindInterval {
		t.Fatalf("kind = %q, want %q", schedule.Kind(), ScheduleKindInterval)
	}
	if schedule.Interval() != 15*time.Minute {
		t.Fatalf("interval = %v", schedule.Interval())
	}
	if schedule.Spec() != "" {
		t.Fatalf("spec = %q, want empty", schedule.Spec())
	}
	if err := schedule.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

// Intent: Interval schedules should reject timezone options because fixed
// durations do not have wall-clock location semantics.
func TestIntervalScheduleRejectsLocation(t *testing.T) {
	_, err := IntervalSchedule(15*time.Minute, WithLocation("Asia/Shanghai"))

	if !errors.Is(err, ErrInvalidScheduleOption) {
		t.Fatalf("error = %v, want ErrInvalidScheduleOption", err)
	}
}

// Intent: Invalid schedules should fail with the stable schedule error before
// provider adapters try to register ambiguous runtime data.
func TestScheduleConstructorsRejectEmptySchedule(t *testing.T) {
	tests := []struct {
		name  string
		build func() (Schedule, error)
	}{
		{name: "empty cron", build: func() (Schedule, error) { return CronSchedule("") }},
		{name: "non-positive interval", build: func() (Schedule, error) { return IntervalSchedule(0) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.build()

			if !errors.Is(err, ErrEmptySchedule) {
				t.Fatalf("error = %v, want ErrEmptySchedule", err)
			}
		})
	}
}

// Intent: Periodic should preserve a concrete task plus enqueue policy so
// runtime schedulers can periodically enqueue the exact background task.
func TestNewPeriodicCapturesTaskScheduleAndEnqueuePolicy(t *testing.T) {
	task, err := New(Definition{Kind: "billing.generate_invoices.v1", Queue: "billing"}, []byte(`{"date":"2026-05-29"}`))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	schedule, err := CronSchedule("0 2 * * *", WithLocation("Asia/Shanghai"))
	if err != nil {
		t.Fatalf("CronSchedule: %v", err)
	}

	periodic, err := NewPeriodic(
		"billing.daily_invoices",
		schedule,
		task,
		WithDelay(30*time.Second),
		WithUnique(25*time.Hour),
		WithMaxRetry(3),
		WithTimeout(2*time.Minute),
	)
	if err != nil {
		t.Fatalf("NewPeriodic: %v", err)
	}
	if periodic.Name() != "billing.daily_invoices" {
		t.Fatalf("name = %q", periodic.Name())
	}
	if periodic.Schedule().Spec() != "0 2 * * *" {
		t.Fatalf("schedule spec = %q", periodic.Schedule().Spec())
	}
	if periodic.Task().Kind() != Kind("billing.generate_invoices.v1") {
		t.Fatalf("task type = %q", periodic.Task().Kind())
	}

	policy := periodic.EnqueuePolicy()
	if policy.Delay() != 30*time.Second {
		t.Fatalf("delay = %v", policy.Delay())
	}
	if policy.UniqueTTL() != 25*time.Hour {
		t.Fatalf("unique ttl = %v", policy.UniqueTTL())
	}
	if maxRetry, ok := policy.MaxRetry(); !ok || maxRetry != 3 {
		t.Fatalf("max retry = %d, %t; want 3, true", maxRetry, ok)
	}
	if policy.Timeout() != 2*time.Minute {
		t.Fatalf("timeout = %v", policy.Timeout())
	}
}

// Intent: Periodic construction should reject missing semantic identity,
// schedule, or task type before an adapter registers an unusable periodic task.
func TestNewPeriodicRejectsInvalidContract(t *testing.T) {
	task, err := New(Definition{Kind: "billing.generate_invoices.v1"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	schedule, err := IntervalSchedule(time.Minute)
	if err != nil {
		t.Fatalf("IntervalSchedule: %v", err)
	}
	tests := []struct {
		name  string
		build func() (Periodic, error)
		want  error
	}{
		{name: "empty name", build: func() (Periodic, error) { return NewPeriodic("", schedule, task) }, want: ErrEmptyPeriodicName},
		{name: "empty schedule", build: func() (Periodic, error) { return NewPeriodic("billing.daily_invoices", Schedule{}, task) }, want: ErrEmptySchedule},
		{name: "empty task type", build: func() (Periodic, error) { return NewPeriodic("billing.daily_invoices", schedule, Task{}) }, want: ErrEmptyKind},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.build()

			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

// Intent: Periodic tasks should reject absolute enqueue timing policies because
// those values become stale when reused across repeated schedule fires.
func TestNewPeriodicRejectsAbsoluteEnqueuePolicy(t *testing.T) {
	task, err := New(Definition{Kind: "billing.generate_invoices.v1"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	schedule, err := IntervalSchedule(time.Minute)
	if err != nil {
		t.Fatalf("IntervalSchedule: %v", err)
	}
	tests := []struct {
		name string
		opts []EnqueueOption
	}{
		{name: "process at", opts: []EnqueueOption{WithProcessAt(time.Now().Add(time.Minute))}},
		{name: "deadline", opts: []EnqueueOption{WithDeadline(time.Now().Add(time.Minute))}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewPeriodic("billing.daily_invoices", schedule, task, tt.opts...)

			if !errors.Is(err, ErrInvalidPeriodicPolicy) {
				t.Fatalf("error = %v, want ErrInvalidPeriodicPolicy", err)
			}
		})
	}
}

// Intent: Periodic task definitions should reject enqueue policies that are
// invalid even before considering periodic reuse.
func TestNewPeriodicRejectsInvalidEnqueuePolicy(t *testing.T) {
	task, err := New(Definition{Kind: "billing.generate_invoices.v1"}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	schedule, err := IntervalSchedule(time.Minute)
	if err != nil {
		t.Fatalf("IntervalSchedule: %v", err)
	}

	_, err = NewPeriodic("billing.daily_invoices", schedule, task, WithDelay(-time.Second))

	if !errors.Is(err, ErrInvalidEnqueueOption) {
		t.Fatalf("error = %v, want ErrInvalidEnqueueOption", err)
	}
}

// Intent: a periodic task re-enqueues the same envelope on every fire, so a
// fixed task ID would conflict with any earlier task the provider still
// retains, such as an archived failure, and stop the schedule for good.
func TestNewPeriodicRejectsTaskID(t *testing.T) {
	task, err := New(Definition{Kind: "reports.generate_daily"}, []byte(`{}`), WithID("reports:daily"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	schedule, err := CronSchedule("0 2 * * *")
	if err != nil {
		t.Fatalf("CronSchedule: %v", err)
	}

	_, err = NewPeriodic("reports.daily", schedule, task)
	if !errors.Is(err, ErrPeriodicID) {
		t.Fatalf("error = %v, want ErrPeriodicID", err)
	}
}
