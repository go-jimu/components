package retry

import (
	"math"
	"math/rand/v2"
	"time"
)

const (
	defaultMinDelay = 100 * time.Millisecond
	defaultMaxDelay = 30 * time.Second
	defaultFactor   = 2.0
)

// Backoff computes the wait duration before a retry attempt. attempt is
// 1-indexed (attempt 1 is the wait after the first failure). Implementations
// must be safe for concurrent use. See "Backoff".
type Backoff interface {
	Next(attempt int) time.Duration
}

// BackoffFunc adapts a function into a Backoff.
type BackoffFunc func(attempt int) time.Duration

// Next calls f(attempt).
func (f BackoffFunc) Next(attempt int) time.Duration {
	if f == nil {
		return 0
	}
	return f(attempt)
}

// Jitter selects how randomness is applied to a computed backoff delay. The
// zero value is JitterFull so callers get thundering-herd protection by
// default.
type Jitter int

const (
	// JitterFull returns a uniform random duration in [0, delay].
	JitterFull Jitter = iota
	// JitterEqual returns delay/2 plus a uniform random duration in
	// [0, delay/2].
	JitterEqual
	// JitterNone returns the deterministic delay without randomness.
	JitterNone
)

// ExponentialConfig configures Exponential backoff. Zero values select safe
// defaults: Min 100ms, Max 30s, Factor 2.0, JitterFull, and math/rand/v2.
type ExponentialConfig struct {
	Min    time.Duration
	Max    time.Duration
	Factor float64
	Jitter Jitter
	// Rand returns a uniform random integer in [0, n) for n > 0. Leave nil to
	// use math/rand/v2.Int64N; set a deterministic function in unit tests.
	Rand func(n int64) int64
}

type exponentialBackoff struct {
	min    time.Duration
	max    time.Duration
	factor float64
	jitter Jitter
	randFn func(int64) int64
}

// Exponential returns an exponential Backoff configured by cfg. Factor values
// <= 1 (or NaN/Inf) default to 2.0. See "Backoff".
func Exponential(cfg ExponentialConfig) Backoff {
	minDelay := cfg.Min
	if minDelay <= 0 {
		minDelay = defaultMinDelay
	}
	maxDelay := cfg.Max
	if maxDelay <= 0 {
		maxDelay = max(defaultMaxDelay, minDelay)
	}
	if maxDelay < minDelay {
		maxDelay = minDelay
	}
	factor := cfg.Factor
	if factor <= 1 || math.IsNaN(factor) || math.IsInf(factor, 0) {
		factor = defaultFactor
	}
	randFn := cfg.Rand
	if randFn == nil {
		randFn = rand.Int64N
	}
	return exponentialBackoff{
		min:    minDelay,
		max:    maxDelay,
		factor: factor,
		jitter: cfg.Jitter,
		randFn: randFn,
	}
}

func (b exponentialBackoff) Next(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	base := b.baseDelay(attempt)
	return applyJitter(base, b.jitter, b.randFn)
}

func (b exponentialBackoff) baseDelay(attempt int) time.Duration {
	if attempt <= 1 {
		return b.min
	}
	scaled := float64(b.min) * math.Pow(b.factor, float64(attempt-1))
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) || scaled >= float64(b.max) {
		return b.max
	}
	d := time.Duration(scaled)
	if d < b.min {
		return b.min
	}
	if d > b.max {
		return b.max
	}
	return d
}

type constantBackoff struct {
	delay  time.Duration
	jitter Jitter
	randFn func(int64) int64
}

// ConstantConfig configures Constant backoff. Zero values select JitterFull
// and math/rand/v2; a non-positive Delay always yields 0.
type ConstantConfig struct {
	Delay  time.Duration
	Jitter Jitter
	// Rand returns a uniform random integer in [0, n) for n > 0. Leave nil to
	// use math/rand/v2.Int64N; set a deterministic function in unit tests.
	Rand func(n int64) int64
}

// Constant returns a Backoff with a fixed base delay and cfg.Jitter.
func Constant(cfg ConstantConfig) Backoff {
	randFn := cfg.Rand
	if randFn == nil {
		randFn = rand.Int64N
	}
	return constantBackoff{
		delay:  max(cfg.Delay, 0),
		jitter: cfg.Jitter,
		randFn: randFn,
	}
}

func (b constantBackoff) Next(int) time.Duration {
	return applyJitter(b.delay, b.jitter, b.randFn)
}

func applyJitter(delay time.Duration, jitter Jitter, randFn func(int64) int64) time.Duration {
	if delay <= 0 {
		return 0
	}
	switch jitter {
	case JitterNone:
		return delay
	case JitterEqual:
		half := delay / 2
		rem := delay - half
		return half + randomDuration(rem, randFn)
	default: // JitterFull
		return randomDuration(delay, randFn)
	}
}

// randomDuration returns a uniform random duration in [0, maxDelay].
func randomDuration(maxDelay time.Duration, randFn func(int64) int64) time.Duration {
	if maxDelay <= 0 {
		return 0
	}
	limit := int64(maxDelay)
	if limit < math.MaxInt64 {
		limit++
	}
	n := randFn(limit)
	if n < 0 {
		return 0
	}
	if n > int64(maxDelay) {
		return maxDelay
	}
	return time.Duration(n)
}
