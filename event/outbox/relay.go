package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/lifecycle"
	"github.com/go-jimu/components/logging"
	"github.com/go-jimu/components/observe"
)

// storeTimeout bounds one Store update (or a batch hint release) the Relay
// makes for a record, so outcomes are stored even while the Relay shuts down.
const storeTimeout = 10 * time.Second

// Run runs the Relay; see "Relay". It returns nil when Shutdown drains it or
// ctx ends, and ErrAlreadyRunning while another Run of this Outbox is active.
func (o *Outbox) Run(ctx context.Context) error {
	stopCtx, workCtx, done, err := o.gate.Begin(ctx)
	if err != nil {
		if errors.Is(err, lifecycle.ErrStopped) {
			return nil
		}
		return err
	}
	r := &relay{
		outbox:  o,
		loopCtx: stopCtx,
		execCtx: workCtx,
		slots:   make(chan struct{}, o.cfg.workers),
	}
	defer func() {
		r.releaseHints()
		done()
	}()
	r.run()
	return nil
}

type relay struct {
	outbox  *Outbox
	loopCtx context.Context
	execCtx context.Context
	slots   chan struct{}
	running sync.WaitGroup
}

func (r *relay) run() {
	o := r.outbox
	o.taking.Store(true)
	defer func() {
		o.taking.Store(false)
		r.releaseHints()
		r.running.Wait()
	}()
	r.startup()
	poll := time.NewTicker(o.cfg.pollInterval)
	defer poll.Stop()
	purge := time.NewTicker(r.purgeInterval())
	defer purge.Stop()

	r.claim()
	for {
		select {
		case <-r.loopCtx.Done():
			return
		case records := <-o.hints:
			r.startAll(records)
		case <-o.nudge:
			r.claim()
		case <-poll.C:
			r.claim()
		case <-purge.C:
			r.purge()
		}
	}
}

func (r *relay) startup() {
	o, ctx := r.outbox, r.loopCtx
	known := handlerNames(o.subscribed())
	if n, err := o.store.RetryFailed(ctx, known, time.Now()); err != nil {
		o.logError(ctx, "outbox retry of failed records failed", err)
	} else if n > 0 {
		o.cfg.logger.LogAttrs(ctx, slog.LevelInfo, "outbox failed records retried", slog.Int("records", n))
	}
	counts, err := o.store.Counts(ctx)
	if err != nil {
		o.logError(ctx, "outbox record count failed", err)
		return
	}
	for _, c := range counts {
		if !slices.Contains(known, c.Handler) {
			o.cfg.logger.LogAttrs(ctx, slog.LevelError, "outbox records of an unsubscribed handler",
				slog.String(observe.AttrEventHandler, c.Handler),
				slog.String("status", c.Status.String()),
				slog.Int("records", c.Records))
		}
	}
}

func (r *relay) claim() {
	o, ctx := r.outbox, r.loopCtx
	free := min(o.cfg.batchSize, cap(r.slots)-len(r.slots))
	if free <= 0 || o.gate.Stopped() {
		return
	}
	now := time.Now()
	records, err := o.store.Claim(ctx, ClaimRequest{
		Owner:      o.cfg.owner,
		Handlers:   handlerNames(o.subscribed()),
		Now:        now,
		LeaseUntil: now.Add(o.cfg.lease),
		Limit:      free,
	})
	if err != nil {
		if ctx.Err() == nil {
			o.logError(ctx, "outbox claim failed", err)
		}
		return
	}
	r.startAll(records)
}

func (r *relay) startAll(records []Record) {
	for i, rec := range records {
		if r.loopCtx.Err() != nil || r.outbox.gate.Stopped() {
			r.release(records[i:])
			return
		}
		select {
		case r.slots <- struct{}{}:
		case <-r.loopCtx.Done():
			r.release(records[i:])
			return
		}
		r.running.Add(1)
		go func() {
			defer func() {
				<-r.slots
				r.running.Done()
			}()
			r.outbox.execute(r.execCtx, rec)
		}()
	}
}

// releaseHints releases handed-over records that were never started, sharing
// one bounded timeout so an unreachable store cannot stall shutdown.
func (r *relay) releaseHints() {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(r.execCtx), storeTimeout)
	defer cancel()
	for {
		select {
		case records := <-r.outbox.hints:
			if !r.releaseWithCtx(releaseCtx, records) {
				return
			}
		default:
			return
		}
	}
}

func (r *relay) release(records []Record) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(r.execCtx), storeTimeout)
	defer cancel()
	r.releaseWithCtx(releaseCtx, records)
}

func (r *relay) releaseWithCtx(releaseCtx context.Context, records []Record) bool {
	for _, rec := range records {
		if releaseCtx.Err() != nil {
			return false
		}
		op := observe.Operation{
			Component: observe.ComponentEventOutbox,
			Action:    observe.ActionRelease,
			ID:        rec.ID,
			Handler:   rec.Handler,
			Attempt:   rec.Attempts,
		}
		r.outbox.recordWithCtx(releaseCtx, "outbox lease release failed", func(ctx context.Context) error {
			return r.outbox.store.Retry(ctx, LeaseOf(rec), rec.NextAttemptAt, rec.LastError)
		}, op, recordAttrs(rec))
	}
	return true
}

func (r *relay) purgeInterval() time.Duration {
	return min(r.outbox.cfg.retention, time.Hour)
}

// purge deletes expired records; one run is bounded by the purge interval, so
// a hung store cannot hold up the loop or the drain.
func (r *relay) purge() {
	o := r.outbox
	ctx, cancel := context.WithTimeout(r.execCtx, r.purgeInterval())
	defer cancel()
	// A purge canceled by Shutdown is not a failure; one that timed out is.
	if _, err := o.store.Purge(ctx, time.Now().Add(-o.cfg.retention)); err != nil && r.execCtx.Err() == nil {
		o.logError(r.execCtx, "outbox purge failed", err)
	}
}

func recordAttrs(r Record) []slog.Attr {
	return []slog.Attr{
		slog.String(observe.AttrRecordID, r.ID),
		slog.String(observe.AttrEventHandler, r.Handler),
		slog.Int(observe.AttrAttempt, r.Attempts),
	}
}

func (o *Outbox) execute(execCtx context.Context, r Record) {
	lease := LeaseOf(r)
	attrs := recordAttrs(r)
	if !time.Now().Before(r.LeaseUntil) {
		o.cfg.logger.LogAttrs(execCtx, slog.LevelWarn, "outbox lease expired before the record ran", attrs...)
		return
	}
	h, ok := o.handler(r.Handler)
	if !ok {
		o.logError(execCtx, "outbox record of an unsubscribed handler", ErrInvalidHandler, attrs...)
		return
	}
	baseCtx := observe.Extract(execCtx, o.cfg.propagator, observe.Carrier(r.Trace))
	leaseCtx, cancel := context.WithDeadline(baseCtx, r.LeaseUntil)
	defer cancel()

	for i := r.Progress; i < len(r.Events); i++ {
		eventAttrs := append(slices.Clone(attrs), slog.String(observe.AttrEventKind, string(r.Events[i].Kind)), slog.Int("event_index", i))
		op := observe.Operation{
			Component: observe.ComponentEventOutbox,
			Action:    observe.ActionHandle,
			Role:      observe.RoleConsumer,
			Kind:      string(r.Events[i].Kind),
			ID:        r.ID,
			Handler:   r.Handler,
			Attempt:   r.Attempts,
		}
		startedAt := time.Now()
		obsCtx, end := observe.Start(leaseCtx, o.cfg.observer, op)

		e, err := o.registry.Decode(r.Events[i])
		if err != nil {
			end(observe.Result{Outcome: observe.OutcomePermanent, Err: err, Duration: time.Since(startedAt), Final: true})
			o.fail(obsCtx, lease, err, op, eventAttrs)
			return
		}
		run := &running{
			outbox:   o,
			lease:    lease,
			delivery: Delivery{RecordID: r.ID, Index: i, Attempt: r.Attempts},
			progress: i + 1,
		}
		run.active.Store(true)
		panicked, err := handle(context.WithValue(obsCtx, deliveryKey{}, run), h, e)
		run.active.Store(false)
		switch {
		case run.stored.Load():
			end(observe.Result{Outcome: observe.OutcomeSuccess, Duration: time.Since(startedAt)})
			if err != nil {
				o.cfg.logger.LogAttrs(obsCtx, slog.LevelWarn, "outbox handler failed after its transaction stored the event as done",
					append(eventAttrs, logging.Error(err))...)
			}
		case errors.Is(err, ErrPermanent):
			end(observe.Result{Outcome: observe.OutcomePermanent, Err: err, Duration: time.Since(startedAt), Final: true})
			o.fail(obsCtx, lease, err, op, eventAttrs)
			return
		case err != nil:
			outcome := observe.OutcomeRetried
			if panicked {
				outcome = observe.OutcomePanic
			}
			end(observe.Result{Outcome: outcome, Err: err, Duration: time.Since(startedAt)})
			o.retry(execCtx, obsCtx, lease, err, op, eventAttrs)
			return
		default:
			end(observe.Result{Outcome: observe.OutcomeSuccess, Duration: time.Since(startedAt)})
		}
		// Even when MarkDone already stored progress, this fenced Advance
		// verifies the lease still holds before running the next event.
		if i+1 < len(r.Events) {
			advanceOp := op
			advanceOp.Action = observe.ActionAdvance
			advanceOp.Role = observe.RoleInternal
			if !o.record(obsCtx, "outbox progress update failed", func(ctx context.Context) error {
				return o.store.Advance(ctx, lease, i+1)
			}, advanceOp, eventAttrs) {
				return
			}
		}
	}
	completeOp := observe.Operation{
		Component: observe.ComponentEventOutbox,
		Action:    observe.ActionComplete,
		ID:        r.ID,
		Handler:   r.Handler,
		Attempt:   r.Attempts,
	}
	o.record(baseCtx, "outbox completion failed", func(ctx context.Context) error {
		return o.store.Complete(ctx, lease)
	}, completeOp, attrs)
}

func (o *Outbox) handler(name string) (Handler, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	h, ok := o.handlers[name]
	return h, ok
}

func handle(ctx context.Context, h Handler, e event.Event) (panicked bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			err = fmt.Errorf("outbox: handler panicked: %v", r)
		}
	}()
	return false, h.Handle(ctx, e)
}

func (o *Outbox) retry(execCtx, logCtx context.Context, lease Lease, cause error, op observe.Operation, attrs []slog.Attr) {
	delay := o.cfg.backoff.Next(lease.Attempt)
	if delay < 0 {
		delay = 0
	}
	// Only immediate shutdown interruption resets delay to 0; lease expiration
	// follows normal backoff so slow must-run event handlers cannot spin in a
	// tight loop.
	if execCtx.Err() != nil {
		delay = 0
	}
	o.cfg.logger.LogAttrs(logCtx, slog.LevelWarn, "outbox handler failed, retrying",
		append(attrs, slog.Int64("retry_in_ms", delay.Milliseconds()), logging.Error(cause))...)
	retryOp := op
	retryOp.Action = observe.ActionRetry
	retryOp.Role = observe.RoleInternal
	o.record(logCtx, "outbox retry update failed", func(ctx context.Context) error {
		return o.store.Retry(ctx, lease, time.Now().Add(delay), cause.Error())
	}, retryOp, attrs)
}

func (o *Outbox) fail(ctx context.Context, lease Lease, cause error, op observe.Operation, attrs []slog.Attr) {
	o.logError(ctx, "outbox record failed permanently", cause, attrs...)
	failOp := op
	failOp.Action = observe.ActionFail
	failOp.Role = observe.RoleInternal
	o.record(ctx, "outbox failure update failed", func(ctx context.Context) error {
		return o.store.Fail(ctx, lease, cause.Error())
	}, failOp, attrs)
}

func (o *Outbox) record(ctx context.Context, msg string, update func(context.Context) error, op observe.Operation, attrs []slog.Attr) bool {
	storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	return o.recordWithCtx(storeCtx, msg, update, op, attrs)
}

func (o *Outbox) recordWithCtx(storeCtx context.Context, msg string, update func(context.Context) error, op observe.Operation, attrs []slog.Attr) bool {
	err := update(storeCtx)
	switch {
	case err == nil:
		return true
	case errors.Is(err, ErrLeaseLost):
		o.cfg.logger.LogAttrs(storeCtx, slog.LevelWarn, "outbox lease lost; another relay runs the record", attrs...)
		_, end := observe.Start(storeCtx, o.cfg.observer, op)
		end(observe.Result{Outcome: observe.OutcomeLeaseLost, Err: err})
	default:
		o.logError(storeCtx, msg, err, attrs...)
	}
	return false
}
