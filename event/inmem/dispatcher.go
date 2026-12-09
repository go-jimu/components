package inmem

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/lifecycle"
	"github.com/go-jimu/components/logging"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/transaction"
)

const (
	defaultBufferSize       = 1024
	defaultWorkers          = 5
	defaultAdmissionTimeout = 5 * time.Second
)

var (
	// ErrAdmissionTimeout reports that the dispatcher rejected events because
	// its queue stayed full for the whole admission timeout.
	ErrAdmissionTimeout = errors.New("inmem: dispatcher queue stayed full")

	// ErrNotStarted reports that Dispatch was called before Start.
	ErrNotStarted = errors.New("inmem: dispatcher has not been started")
)

// UnhandledContext describes an event that has no registered event handler.
type UnhandledContext struct {
	Event event.Event
}

// PanicContext describes an event handler panic recovered by the dispatcher.
type PanicContext struct {
	Event   event.Event
	Handler event.Handler
	Panic   any
	Stack   []byte
}

// ShutdownInterruptedContext describes accepted events that were not confirmed
// as handled before Shutdown was interrupted. InFlight lists the events workers
// were handling and Pending the events not yet started, both in acceptance
// order.
type ShutdownInterruptedContext struct {
	Error    error
	InFlight []event.Event
	Pending  []event.Event
}

type sourceContextKey struct{}

// SourceContext returns the context passed to Dispatch or DispatchAll for the
// event being handled, detached from its cancellation and deadline. It reports
// false for contexts not created by a Dispatcher.
func SourceContext(ctx context.Context) (context.Context, bool) {
	if ctx == nil {
		return nil, false
	}
	source, ok := ctx.Value(sourceContextKey{}).(context.Context)
	return source, ok
}

// queued is one accepted event waiting for, or being handled by, a worker.
type queued struct {
	seq     uint64
	key     string
	event   event.Event
	source  context.Context
	carrier observe.Carrier
}

type subscribedHandler struct {
	handler event.Handler
	name    string
}

// Dispatcher handles domain events in memory with a pool of workers, ordered
// per key. See "Ordering" and "Durability".
type Dispatcher struct {
	mu                         sync.Mutex
	ready                      *sync.Cond
	spaceFreed                 chan struct{}
	queue                      []queued
	waiters                    []uint64
	nextTicket                 uint64
	inFlight                   map[uint64]queued
	busyKeys                   map[string]struct{}
	started                    bool
	closing                    bool // Shutdown has started; follow-ups are still accepted
	closed                     bool // all events are rejected
	forced                     bool // Shutdown's ctx ended; workers stop
	nextSeq                    uint64
	done                       chan struct{}
	handlers                   map[event.Kind][]subscribedHandler
	logger                     *slog.Logger
	propagator                 observe.Propagator
	observer                   observe.Observer
	workers                    int
	keyFunc                    func(event.Event) string
	handlerTimeout             time.Duration
	contextFactory             func(context.Context, event.Event) context.Context
	unhandledEventHandler      func(UnhandledContext)
	panicHandler               func(PanicContext)
	shutdownInterruptedHandler func(ShutdownInterruptedContext)
	interruptOnce              sync.Once
	bufferSize                 int
	admissionTimeout           time.Duration
	rootCtx                    context.Context
	rootCancel                 context.CancelFunc
}

var (
	_ event.Dispatcher  = (*Dispatcher)(nil)
	_ event.Subscriber  = (*Dispatcher)(nil)
	_ lifecycle.Service = (*Dispatcher)(nil)
)

// New creates an in-process Dispatcher without starting its workers. Subscribe
// event handlers, call Start to run workers, and call Shutdown during shutdown.
func New(opts ...Option) *Dispatcher {
	rootCtx, rootCancel := context.WithCancel(context.Background())
	d := &Dispatcher{
		spaceFreed:       make(chan struct{}),
		inFlight:         make(map[uint64]queued),
		busyKeys:         make(map[string]struct{}),
		handlers:         make(map[event.Kind][]subscribedHandler),
		logger:           slog.Default(),
		propagator:       observe.NopPropagator(),
		observer:         observe.NopObserver(),
		workers:          defaultWorkers,
		bufferSize:       defaultBufferSize,
		admissionTimeout: defaultAdmissionTimeout,
		rootCtx:          rootCtx,
		rootCancel:       rootCancel,
	}
	d.ready = sync.NewCond(&d.mu)

	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	return d
}

// Start launches the worker pool. It returns ctx.Err() when ctx is already
// done, lifecycle.ErrStopped when Shutdown already ran, or
// lifecycle.ErrAlreadyRunning when Start was already called.
func (d *Dispatcher) Start(ctx context.Context) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	d.mu.Lock()
	if d.closing || d.closed {
		d.mu.Unlock()
		return lifecycle.ErrStopped
	}
	if d.started {
		d.mu.Unlock()
		return lifecycle.ErrAlreadyRunning
	}
	d.started = true
	d.done = make(chan struct{})
	done := d.done
	workerCount := d.workers
	d.mu.Unlock()

	var workers sync.WaitGroup
	for range workerCount {
		workers.Add(1)
		go func() {
			defer workers.Done()
			d.run()
		}()
	}
	go func() {
		workers.Wait()
		close(done)
	}()
	return nil
}

// Subscribe registers handler for each kind returned by handler.Listening.
// Event handlers of one kind run in subscription order. It returns
// event.ErrNilHandler, event.ErrNoListening, event.ErrEmptyKind, or, once
// Shutdown has started, event.ErrDispatcherClosed, and registers nothing then.
// It is safe for concurrent use.
func (d *Dispatcher) Subscribe(handler event.Handler) error {
	if handler == nil {
		return event.ErrNilHandler
	}
	kinds := handler.Listening()
	if len(kinds) == 0 {
		return event.ErrNoListening
	}
	if slices.Contains(kinds, "") {
		return event.ErrEmptyKind
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closing {
		return event.ErrDispatcherClosed
	}
	entry := subscribedHandler{
		handler: handler,
		name:    fmt.Sprintf("%T", handler),
	}
	for _, kind := range slices.Compact(slices.Sorted(slices.Values(kinds))) {
		d.handlers[kind] = append(d.handlers[kind], entry)
	}
	return nil
}

// Dispatch is DispatchAll with one event.
func (d *Dispatcher) Dispatch(ctx context.Context, ev event.Event) error {
	return d.DispatchAll(ctx, []event.Event{ev})
}

// DispatchAll accepts all events or none of them, skipping nil events. ctx
// carries values only. Inside a transaction, the events are queued when it
// commits and dropped when it rolls back. See "Dispatch", "Transactions", and
// "Capacity".
func (d *Dispatcher) DispatchAll(ctx context.Context, events []event.Event) error {
	accepted := make([]queued, 0, len(events))
	for _, ev := range events {
		if ev != nil {
			// Keys run user code, so they are computed before taking the lock.
			accepted = append(accepted, queued{key: d.keyOf(ev), event: ev})
		}
	}
	if len(accepted) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	carrier := d.capture(ctx)
	for i := range accepted {
		accepted[i].carrier = carrier.Clone()
	}

	b, err := transaction.Value(ctx, txBatchKey{d}, newTxBatch)
	switch {
	case errors.Is(err, transaction.ErrNoTransaction):
		return d.admit(ctx, accepted)
	case err != nil:
		return err
	}
	if err := d.availability(); err != nil {
		d.reject(ctx, err, accepted)
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.hooked {
		if err := transaction.AfterCommit(ctx, func(committed context.Context) {
			b.mu.Lock()
			items := b.items
			b.items = nil
			b.mu.Unlock()
			_ = d.admit(committed, items)
		}); err != nil {
			return err
		}
		b.hooked = true
	}
	b.items = append(b.items, accepted...)
	return nil
}

// txBatchKey keys the events one transaction dispatched to one Dispatcher.
type txBatchKey struct{ d *Dispatcher }

type txBatch struct {
	mu     sync.Mutex
	hooked bool
	items  []queued
}

func newTxBatch() *txBatch { return &txBatch{} }

// capture injects ctx's propagation metadata, or returns nil when there is
// none.
func (d *Dispatcher) capture(ctx context.Context) observe.Carrier {
	if d.propagator == nil || d.propagator == observe.NopPropagator() {
		return nil
	}
	c := observe.Carrier{}
	observe.Inject(ctx, d.propagator, c)
	if len(c) == 0 {
		return nil
	}
	return c
}

// availability reports why the dispatcher cannot accept events now, if it
// cannot.
func (d *Dispatcher) availability() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.closed:
		return event.ErrDispatcherClosed
	case !d.started:
		return ErrNotStarted
	default:
		return nil
	}
}

// admit queues accepted, waiting for space as "Capacity" describes. ctx is the
// source context event handlers read through SourceContext.
func (d *Dispatcher) admit(ctx context.Context, accepted []queued) error {
	if len(accepted) == 0 {
		return nil
	}
	source := context.WithoutCancel(ctx)
	mark, _ := ctx.Value(followUpKey{}).(*followUpMark)
	followUp := mark != nil && mark.d == d && mark.running.Load()

	var (
		turn  uint64      // 0 until this call joins the line for queue space
		timer *time.Timer // bounds the wait from the moment the call joins
	)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		d.mu.Lock()
		if d.closed {
			d.removeWaiterLocked(turn)
			d.mu.Unlock()
			d.reject(ctx, event.ErrDispatcherClosed, accepted)
			return event.ErrDispatcherClosed
		}
		if !d.started {
			d.removeWaiterLocked(turn)
			d.mu.Unlock()
			d.reject(ctx, ErrNotStarted, accepted)
			return ErrNotStarted
		}
		if followUp || d.isFirstWaiterLocked(turn) && d.fitsLocked(len(accepted)) {
			d.removeWaiterLocked(turn)
			for _, item := range accepted {
				d.nextSeq++
				item.seq = d.nextSeq
				item.source = source
				d.queue = append(d.queue, item)
			}
			d.ready.Broadcast()
			if len(d.waiters) > 0 {
				// The next waiter may fit in the space that is left.
				d.signalSpaceFreedLocked()
			}
			d.mu.Unlock()
			return nil
		}
		if turn == 0 {
			d.nextTicket++
			turn = d.nextTicket
			d.waiters = append(d.waiters, turn)
			timer = time.NewTimer(d.admissionTimeout)
		}
		spaceFreed := d.spaceFreed
		d.mu.Unlock()

		select {
		case <-spaceFreed:
		case <-timer.C:
			d.mu.Lock()
			d.removeWaiterLocked(turn)
			// The waiter behind this one may now be first.
			d.signalSpaceFreedLocked()
			d.mu.Unlock()
			d.reject(ctx, ErrAdmissionTimeout, accepted)
			return ErrAdmissionTimeout
		}
	}
}

// reject logs each event of a rejected DispatchAll at Error: nothing will
// handle it, and the caller relies on the dispatcher to report it.
func (d *Dispatcher) reject(ctx context.Context, err error, items []queued) {
	for _, item := range items {
		d.logger.LogAttrs(ctx, slog.LevelError, "domain event dispatch rejected",
			append(eventAttrs(item), logging.Error(err))...)
		_, end := observe.Start(ctx, d.observer, observe.Operation{
			Component: observe.ComponentEventInmem,
			Action:    observe.ActionDispatch,
			Kind:      string(item.event.Kind()),
			Key:       item.key,
		})
		end(observe.Result{Outcome: observe.OutcomeDropped, Err: err, Final: true})
	}
}

func (d *Dispatcher) isFirstWaiterLocked(turn uint64) bool {
	if turn == 0 {
		return len(d.waiters) == 0
	}
	return d.waiters[0] == turn
}

func (d *Dispatcher) removeWaiterLocked(turn uint64) {
	if turn == 0 {
		return
	}
	if i := slices.Index(d.waiters, turn); i >= 0 {
		d.waiters = slices.Delete(d.waiters, i, i+1)
	}
}

func (d *Dispatcher) fitsLocked(n int) bool {
	return len(d.queue) == 0 || len(d.queue)+n <= d.bufferSize
}

func (d *Dispatcher) keyOf(ev event.Event) string {
	if keyed, ok := ev.(event.Keyed); ok {
		return keyed.Key()
	}
	if d.keyFunc != nil {
		return d.keyFunc(ev)
	}
	return ""
}

func (d *Dispatcher) signalSpaceFreedLocked() {
	close(d.spaceFreed)
	d.spaceFreed = make(chan struct{})
}

// Shutdown drains accepted events (including follow-ups dispatched by running
// event handlers) and returns nil once idle. When ctx ends first, Shutdown
// rejects new events, cancels running event handler contexts, reports
// interrupted events, and returns ctx.Err(). Shutdown is idempotent. See
// "Shutdown".
func (d *Dispatcher) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	defer d.rootCancel()

	started, done := d.beginShutdown()
	if done == nil {
		return nil
	}
	if started {
		d.logger.LogAttrs(ctx, slog.LevelInfo, "domain event dispatcher shutting down")
	}

	select {
	case <-done:
		if started {
			d.logger.LogAttrs(ctx, slog.LevelInfo, "domain event dispatcher stopped")
		}
		return nil
	default:
	}

	select {
	case <-done:
		if started {
			d.logger.LogAttrs(ctx, slog.LevelInfo, "domain event dispatcher stopped")
		}
		return nil
	case <-ctx.Done():
		d.interruptOnce.Do(func() {
			inFlight, pending := d.interruptShutdown()
			d.reportShutdownInterrupted(ctx, ctx.Err(), inFlight, pending)
		})
		return ctx.Err()
	}
}

func (d *Dispatcher) beginShutdown() (bool, chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closing {
		return false, d.done
	}
	d.closing = true
	if !d.started {
		d.closed = true
		return true, nil
	}
	d.closeIfIdleLocked()
	return true, d.done
}

func (d *Dispatcher) closeIfIdleLocked() {
	if d.closing && !d.closed && len(d.queue) == 0 && len(d.inFlight) == 0 {
		d.closed = true
		d.ready.Broadcast()
		d.signalSpaceFreedLocked()
	}
}

func (d *Dispatcher) interruptShutdown() (inFlight, pending []queued) {
	d.mu.Lock()
	d.closing = true
	d.closed = true
	d.forced = true
	for _, item := range d.inFlight {
		inFlight = append(inFlight, item)
	}
	slices.SortFunc(inFlight, func(a, b queued) int { return compareSeq(a.seq, b.seq) })
	pending = slices.Clone(d.queue)
	d.ready.Broadcast()
	d.signalSpaceFreedLocked()
	d.mu.Unlock()

	d.rootCancel()
	return inFlight, pending
}

func compareSeq(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func (d *Dispatcher) reportShutdownInterrupted(ctx context.Context, err error, inFlight, pending []queued) {
	level := slog.LevelError
	if d.shutdownInterruptedHandler != nil {
		level = slog.LevelWarn
	}
	d.logger.LogAttrs(ctx, level, "domain event dispatcher shutdown interrupted",
		logging.Error(err),
		slog.Int("in_flight_event_count", len(inFlight)),
		slog.Int("pending_event_count", len(pending)))

	if d.shutdownInterruptedHandler != nil {
		d.shutdownInterruptedHandler(ShutdownInterruptedContext{
			Error:    err,
			InFlight: eventsOf(inFlight),
			Pending:  eventsOf(pending),
		})
		return
	}
	for _, item := range inFlight {
		d.logger.LogAttrs(item.logContext(), slog.LevelError, "domain event dropped",
			append(eventAttrs(item), slog.String("event_state", "in_flight"))...)
	}
	for _, item := range pending {
		d.logger.LogAttrs(item.logContext(), slog.LevelError, "domain event dropped",
			append(eventAttrs(item), slog.String("event_state", "pending"))...)
	}
}

func eventsOf(items []queued) []event.Event {
	if len(items) == 0 {
		return nil
	}
	events := make([]event.Event, 0, len(items))
	for _, item := range items {
		events = append(events, item.event)
	}
	return events
}

func (d *Dispatcher) run() {
	for {
		next, ok := d.next()
		if !ok {
			return
		}
		d.handleEvent(next)
		d.finish(next)
	}
}

func (d *Dispatcher) next() (queued, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for {
		if d.forced {
			return queued{}, false
		}
		if i := d.nextEligibleLocked(); i >= 0 {
			item := d.queue[i]
			d.queue = slices.Delete(d.queue, i, i+1)
			if item.key != "" {
				d.busyKeys[item.key] = struct{}{}
			}
			d.inFlight[item.seq] = item
			d.signalSpaceFreedLocked()
			return item, true
		}
		if d.closed {
			return queued{}, false
		}
		d.ready.Wait()
	}
}

func (d *Dispatcher) nextEligibleLocked() int {
	for i, item := range d.queue {
		if item.key == "" {
			return i
		}
		if _, busy := d.busyKeys[item.key]; !busy {
			return i
		}
	}
	return -1
}

func (d *Dispatcher) finish(item queued) {
	d.mu.Lock()
	defer d.mu.Unlock()

	delete(d.inFlight, item.seq)
	if item.key != "" {
		delete(d.busyKeys, item.key)
		d.ready.Broadcast()
	}
	d.closeIfIdleLocked()
}

func (d *Dispatcher) handleEvent(item queued) {
	ev := item.event

	d.mu.Lock()
	handlers := append([]subscribedHandler(nil), d.handlers[ev.Kind()]...)
	d.mu.Unlock()

	if len(handlers) == 0 {
		if d.unhandledEventHandler != nil {
			d.unhandledEventHandler(UnhandledContext{Event: ev})
		} else {
			d.logger.LogAttrs(item.logContext(), slog.LevelWarn, "domain event has no handler", eventAttrs(item)...)
		}
		return
	}

	for _, entry := range handlers {
		d.handleOne(item, entry)
	}
}

func (d *Dispatcher) handleOne(item queued, entry subscribedHandler) {
	ev := item.event
	handler := entry.handler
	handlerName := entry.name
	ctx, cancel := d.handlerContext(item)
	defer cancel()
	mark, _ := ctx.Value(followUpKey{}).(*followUpMark)
	defer func() {
		if mark != nil {
			mark.running.Store(false)
		}
	}()

	startedAt := time.Now()
	obsCtx, end := observe.Start(ctx, d.observer, observe.Operation{
		Component: observe.ComponentEventInmem,
		Action:    observe.ActionHandle,
		Kind:      string(ev.Kind()),
		Key:       item.key,
		Handler:   handlerName,
	})
	defer func() {
		if recovered := recover(); recovered != nil {
			stack := debug.Stack()
			end(observe.Result{
				Outcome:  observe.OutcomePanic,
				Err:      fmt.Errorf("inmem: handler panicked: %v", recovered),
				Duration: time.Since(startedAt),
				Final:    true,
			})
			if d.panicHandler != nil {
				d.panicHandler(PanicContext{
					Event:   ev,
					Handler: handler,
					Panic:   recovered,
					Stack:   stack,
				})
				return
			}
			d.logger.LogAttrs(item.logContext(), slog.LevelError, "domain event handler panicked", append(eventAttrs(item),
				slog.String(observe.AttrEventHandler, handlerName),
				slog.Any("event", ev),
				slog.Any("panic", recovered),
				slog.String("stack_trace", string(stack)))...)
			return
		}
		end(observe.Result{
			Outcome:  observe.OutcomeSuccess,
			Duration: time.Since(startedAt),
		})
	}()

	handler.Handle(obsCtx, ev)
}

func (d *Dispatcher) handlerContext(item queued) (context.Context, context.CancelFunc) {
	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if d.handlerTimeout > 0 {
		ctx, cancel = context.WithTimeout(d.rootCtx, d.handlerTimeout)
	} else {
		ctx, cancel = context.WithCancel(d.rootCtx)
	}
	ctx = observe.Extract(ctx, d.propagator, item.carrier)
	ctx = context.WithValue(ctx, sourceContextKey{}, item.source)
	mark := &followUpMark{d: d}
	mark.running.Store(true)
	ctx = context.WithValue(ctx, followUpKey{}, mark)

	if d.contextFactory != nil {
		if derived := d.contextFactory(ctx, item.event); derived != nil {
			ctx = derived
		} else {
			d.logger.LogAttrs(item.logContext(), slog.LevelWarn,
				"domain event context factory returned nil", eventAttrs(item)...)
		}
	}
	return ctx, cancel
}

type followUpKey struct{}

// followUpMark marks an event handler ctx: DispatchAll with it skips the
// capacity check while the event handler runs, and only then; see "Capacity".
type followUpMark struct {
	d       *Dispatcher
	running atomic.Bool
}

func (item queued) logContext() context.Context {
	if item.source == nil {
		return context.Background()
	}
	return item.source
}

func eventAttrs(item queued) []slog.Attr {
	attrs := []slog.Attr{slog.String(observe.AttrEventKind, string(item.event.Kind()))}
	if item.key != "" {
		attrs = append(attrs, slog.String(observe.AttrEventKey, item.key))
	}
	return attrs
}
