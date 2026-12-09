package outbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/lifecycle"
	"github.com/go-jimu/components/logging"
	"github.com/go-jimu/components/observe"
	"github.com/go-jimu/components/transaction"
)

// Outbox records a transaction's events for its must-run event handlers and
// runs them through its Relay after commit. It implements event.Dispatcher
// and lifecycle.Runner; see "Runtime composition". Its methods are safe for
// concurrent use.
type Outbox struct {
	store    Store
	registry *Registry
	cfg      config

	mu       sync.RWMutex
	handlers map[string]Handler

	hints chan []Record
	// nudge asks the Relay to claim at once: records committed unleased while
	// it runs would otherwise wait for the next poll.
	nudge chan struct{}
	// taking is true while the Relay's loop takes records; it clears when the
	// loop exits, before running records finish.
	taking atomic.Bool
	gate   lifecycle.Gate
}

var (
	_ event.Dispatcher = (*Outbox)(nil)
	_ lifecycle.Runner = (*Outbox)(nil)
)

// New returns an Outbox that keeps records in store and encodes events with
// registry. It returns ErrNilStore or ErrNilRegistry.
func New(store Store, registry *Registry, opts ...Option) (*Outbox, error) {
	if store == nil {
		return nil, ErrNilStore
	}
	if registry == nil {
		return nil, ErrNilRegistry
	}
	cfg := defaultConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.owner == "" {
		cfg.owner = "outbox-" + randomHex(4)
	}
	return &Outbox{
		store:    store,
		registry: registry,
		cfg:      cfg,
		handlers: make(map[string]Handler),
		hints:    make(chan []Record, 1024),
		nudge:    make(chan struct{}, 1),
	}, nil
}

// Subscribe adds a must-run event handler; subscribe every one before traffic
// starts. It returns ErrNilHandler, ErrInvalidHandler, ErrDuplicateHandler, or
// ErrUnregisteredKind wrapped when the Registry lacks one of its kinds.
func (o *Outbox) Subscribe(h Handler) error {
	if h == nil {
		return ErrNilHandler
	}
	if h.Name() == "" || len(h.Listening()) == 0 {
		return ErrInvalidHandler
	}
	for _, kind := range h.Listening() {
		if !o.registry.Registered(kind) {
			return fmt.Errorf("%w: %s, listened to by %s", ErrUnregisteredKind, kind, h.Name())
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, found := o.handlers[h.Name()]; found {
		return fmt.Errorf("%w: %s", ErrDuplicateHandler, h.Name())
	}
	o.handlers[h.Name()] = h
	return nil
}

// Dispatch is DispatchAll with one event.
func (o *Outbox) Dispatch(ctx context.Context, e event.Event) error {
	return o.DispatchAll(ctx, []event.Event{e})
}

// DispatchAll adds events to the transaction ctx is in, all or none. A
// failure also fails that transaction's commit. See "Dispatch" for when to
// call it and the errors it returns.
func (o *Outbox) DispatchAll(ctx context.Context, events []event.Event) error {
	err := o.dispatch(ctx, events)
	if err != nil {
		// Roll the transaction back even when the caller drops err, so that
		// it never commits without its events. Outside a live transaction
		// there is nothing to roll back, and BeforeCommit fails.
		_ = transaction.BeforeCommit(ctx, func(context.Context) error { return err })
	}
	return err
}

func (o *Outbox) dispatch(ctx context.Context, events []event.Event) error {
	subscribed := o.subscribed()
	mustRun := false
	for _, e := range events {
		if e == nil {
			return fmt.Errorf("%w: nil event", ErrInvalidEvent)
		}
		if listenedBy(subscribed, e.Kind()) {
			mustRun = true
			if err := o.registry.check(e); err != nil {
				return err
			}
			if err := validate(e); err != nil {
				return fmt.Errorf("outbox: dispatch %s: %w", e.Kind(), err)
			}
		}
	}
	b, err := transaction.Value(ctx, batchKey{o}, newBatch)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.flushed {
		return ErrDispatchAfterFlush
	}
	if mustRun && !b.checked {
		// Insert runs at commit; check now that it can write in this
		// transaction, so a wrong database fails here and not in Within.
		if err := o.store.CheckTransaction(ctx); err != nil {
			return err
		}
		b.checked = true
	}
	if !b.hooked {
		if err := transaction.BeforeCommit(ctx, o.flush); err != nil {
			return err
		}
		b.hooked = true
		if o.cfg.propagator != nil && o.cfg.propagator != observe.NopPropagator() {
			carrier := observe.Carrier{}
			observe.Inject(ctx, o.cfg.propagator, carrier)
			if len(carrier) > 0 {
				b.trace = carrier
			}
		}
	}
	b.events = append(b.events, events...)
	return nil
}

// Shutdown stops the Relay: it takes no new records and waits for running
// ones until ctx ends, then cancels them. See "Shutdown".
func (o *Outbox) Shutdown(ctx context.Context) error {
	return o.gate.Shutdown(ctx)
}

// relaying reports whether this Outbox's Relay takes new records.
func (o *Outbox) relaying() bool {
	return o.taking.Load() && !o.gate.Stopped()
}

type batchKey struct{ outbox *Outbox }

type batch struct {
	mu      sync.Mutex
	hooked  bool
	checked bool // Store.CheckTransaction passed for this transaction
	flushed bool
	trace   map[string]string
	events  []event.Event
}

func newBatch() *batch { return &batch{} }

func (o *Outbox) flush(ctx context.Context) error {
	b, err := transaction.Value(ctx, batchKey{o}, newBatch)
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.flushed = true
	events, trace := b.events, b.trace
	b.mu.Unlock()

	records, err := o.records(events, trace)
	if err != nil {
		return err
	}
	if len(records) > 0 {
		if err := o.store.Insert(ctx, records); err != nil {
			return err
		}
	}
	return transaction.AfterCommit(ctx, func(ctx context.Context) {
		switch {
		case len(records) == 0:
		case records[0].LeaseOwner != "":
			select {
			case o.hints <- records:
			default: // the records wait for their lease to expire; see "Leases"
			}
		case o.relaying():
			// Built before the Relay ran, committed after: its first claim may
			// have missed them.
			select {
			case o.nudge <- struct{}{}:
			default: // a claim is already due
			}
		}
		if o.cfg.bestEffort != nil {
			_ = o.cfg.bestEffort.DispatchAll(ctx, events)
		}
	})
}

func (o *Outbox) records(events []event.Event, trace map[string]string) ([]Record, error) {
	now := time.Now()
	leased := o.relaying()
	var records []Record
	for _, h := range o.subscribed() {
		kinds := h.Listening()
		var encoded []EncodedEvent
		for _, e := range events {
			if !slices.Contains(kinds, e.Kind()) {
				continue
			}
			enc, err := o.registry.Encode(e)
			if err != nil {
				return nil, err
			}
			encoded = append(encoded, enc)
		}
		if len(encoded) == 0 {
			continue
		}
		r := Record{
			ID:            randomHex(16),
			Handler:       h.Name(),
			Events:        encoded,
			Status:        StatusPending,
			NextAttemptAt: now,
			Trace:         maps.Clone(trace),
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if leased {
			r.Attempts, r.LeaseOwner, r.LeaseUntil = 1, o.cfg.owner, now.Add(o.cfg.lease)
		}
		records = append(records, r)
	}
	return records, nil
}

func (o *Outbox) subscribed() []Handler {
	o.mu.RLock()
	handlers := slices.Collect(maps.Values(o.handlers))
	o.mu.RUnlock()
	slices.SortFunc(handlers, func(a, b Handler) int { return strings.Compare(a.Name(), b.Name()) })
	return handlers
}

func listenedBy(handlers []Handler, kind event.Kind) bool {
	return slices.ContainsFunc(handlers, func(h Handler) bool { return slices.Contains(h.Listening(), kind) })
}

func handlerNames(handlers []Handler) []string {
	names := make([]string, len(handlers))
	for i, h := range handlers {
		names[i] = h.Name()
	}
	return names
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never fails
	return hex.EncodeToString(b)
}

func (o *Outbox) logError(ctx context.Context, msg string, err error, attrs ...slog.Attr) {
	o.cfg.logger.LogAttrs(ctx, slog.LevelError, msg, append(attrs, logging.Error(err))...)
}
