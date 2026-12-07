package task

import (
	"strings"
	"time"
)

// ScheduleKind identifies the provider-neutral form of a periodic schedule.
type ScheduleKind string

const (
	// ScheduleKindCron represents a cron expression schedule.
	ScheduleKindCron ScheduleKind = "cron"
	// ScheduleKindInterval represents a fixed interval schedule.
	ScheduleKindInterval ScheduleKind = "interval"
)

// Schedule describes when a Periodic task fires. Build it with CronSchedule or
// IntervalSchedule.
type Schedule struct {
	kind     ScheduleKind
	spec     string
	interval time.Duration
	location string
}

// ScheduleOption configures a schedule.
type ScheduleOption func(*scheduleConfig)

type scheduleConfig struct {
	location string
}

// WithLocation sets an IANA time zone name for a cron schedule.
// IntervalSchedule rejects it with ErrInvalidScheduleOption.
func WithLocation(location string) ScheduleOption {
	return func(cfg *scheduleConfig) {
		cfg.location = location
	}
}

// CronSchedule constructs a standard five-field cron schedule. It checks only
// the portable shape and the optional IANA location, returning
// ErrEmptySchedule, ErrInvalidSchedule, or ErrInvalidScheduleLocation.
func CronSchedule(spec string, opts ...ScheduleOption) (Schedule, error) {
	cfg := newScheduleConfig(opts...)
	schedule := Schedule{
		kind:     ScheduleKindCron,
		spec:     spec,
		location: cfg.location,
	}
	if err := schedule.Validate(); err != nil {
		return Schedule{}, err
	}
	return schedule, nil
}

// IntervalSchedule constructs a fixed interval schedule. It returns
// ErrEmptySchedule for a non-positive interval and ErrInvalidScheduleOption
// for WithLocation.
func IntervalSchedule(interval time.Duration, opts ...ScheduleOption) (Schedule, error) {
	cfg := newScheduleConfig(opts...)
	schedule := Schedule{
		kind:     ScheduleKindInterval,
		interval: interval,
		location: cfg.location,
	}
	if err := schedule.Validate(); err != nil {
		return Schedule{}, err
	}
	return schedule, nil
}

func newScheduleConfig(opts ...ScheduleOption) scheduleConfig {
	cfg := scheduleConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// Kind returns the schedule kind.
func (s Schedule) Kind() ScheduleKind {
	return s.kind
}

// Spec returns the cron expression for cron schedules.
func (s Schedule) Spec() string {
	return s.spec
}

// Interval returns the interval for fixed-interval schedules.
func (s Schedule) Interval() time.Duration {
	return s.interval
}

// Location returns the configured IANA time zone name for cron schedules.
func (s Schedule) Location() string {
	return s.location
}

// Validate returns the error CronSchedule or IntervalSchedule returns for s,
// or ErrEmptySchedule for the zero Schedule.
func (s Schedule) Validate() error {
	switch s.kind {
	case ScheduleKindCron:
		if err := validateScheduleLocation(s.location); err != nil {
			return err
		}
		if err := validateCronSpec(s.spec); err != nil {
			return err
		}
	case ScheduleKindInterval:
		if s.location != "" {
			return ErrInvalidScheduleOption
		}
		if s.interval <= 0 {
			return ErrEmptySchedule
		}
	default:
		return ErrEmptySchedule
	}
	return nil
}

func validateCronSpec(spec string) error {
	fields := strings.Fields(spec)
	if len(fields) == 0 {
		return ErrEmptySchedule
	}
	if len(fields) != 5 {
		return ErrInvalidSchedule
	}
	return nil
}

func validateScheduleLocation(location string) error {
	if location == "" {
		return nil
	}
	if _, err := time.LoadLocation(location); err != nil {
		return ErrInvalidScheduleLocation
	}
	return nil
}

// Periodic enqueues one Task with one enqueue policy on every fire of its
// Schedule. See "Periodic tasks".
type Periodic struct {
	name     string
	schedule Schedule
	task     Task
	policy   EnqueueOptions
}

// NewPeriodic constructs a periodic task registered under name. It returns
// ErrEmptyPeriodicName, the Schedule.Validate errors, ErrEmptyKind,
// ErrPeriodicID for a task with an ID, ErrInvalidEnqueueOption, or
// ErrInvalidPeriodicPolicy for WithProcessAt or WithDeadline. See "Periodic
// tasks".
func NewPeriodic(name string, schedule Schedule, t Task, opts ...EnqueueOption) (Periodic, error) {
	periodic := Periodic{
		name:     name,
		schedule: schedule,
		task:     t,
		policy:   NewEnqueueOptions(opts...),
	}
	if err := periodic.Validate(); err != nil {
		return Periodic{}, err
	}
	return periodic, nil
}

// Name returns the registration key of the periodic task.
func (p Periodic) Name() string {
	return p.name
}

// Schedule returns when the task should be enqueued.
func (p Periodic) Schedule() Schedule {
	return p.schedule
}

// Task returns the task envelope to enqueue.
func (p Periodic) Task() Task {
	return p.task
}

// EnqueuePolicy returns the enqueue policy for scheduled enqueues.
func (p Periodic) EnqueuePolicy() EnqueueOptions {
	return p.policy
}

// Validate returns the error NewPeriodic returns for p's values.
func (p Periodic) Validate() error {
	if p.name == "" {
		return ErrEmptyPeriodicName
	}
	if err := p.schedule.Validate(); err != nil {
		return err
	}
	if p.task.Kind() == "" {
		return ErrEmptyKind
	}
	if p.task.ID() != "" {
		return ErrPeriodicID
	}
	if err := validatePeriodicPolicy(p.policy); err != nil {
		return err
	}
	return nil
}

func validatePeriodicPolicy(policy EnqueueOptions) error {
	if err := policy.Validate(); err != nil {
		return err
	}
	if !policy.ProcessAt().IsZero() {
		return ErrInvalidPeriodicPolicy
	}
	if !policy.Deadline().IsZero() {
		return ErrInvalidPeriodicPolicy
	}
	return nil
}

// PeriodicRegistrar registers periodic tasks. RegisterPeriodic returns
// ErrDuplicatePeriodic for a Periodic.Name already registered on the same
// registrar. Runtime lifecycle belongs to
// github.com/go-jimu/components/lifecycle. See "Periodic tasks".
type PeriodicRegistrar interface {
	RegisterPeriodic(Periodic) error
}
