// Package outboxtest provides Store, an in-memory outbox.Store for unit tests
// of use cases and must-run event handlers, and TestStore, the conformance
// suite a Store adapter passes. Pair Store with a transaction.Manager over a
// transactiontest.Driver.
package outboxtest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/go-jimu/components/event/outbox"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

type statefulTx interface {
	State() transactiontest.State
}

type heldEntry struct {
	ctx context.Context
	tx  statefulTx
}

// Store is an in-memory outbox.Store. Insert and Advance in a transaction
// apply once that transaction commits. The zero value joins the transactions
// of any Manager; set Manager to make the Store one database's, so that
// another Manager's transaction is foreign to it. A record advanced in a
// transaction is held, as by a row lock, until that transaction ends: Claim
// skips it. Its methods are safe for concurrent use.
type Store struct {
	Manager *transaction.Manager

	mu      sync.Mutex
	seq     int
	records map[string]*stored
	// held maps a record ID to the transaction that advanced it.
	held map[string]heldEntry
}

type stored struct {
	seq    int
	record outbox.Record
}

var _ outbox.Store = (*Store)(nil)

// CheckTransaction implements outbox.Store: it returns the errors Insert
// returns, and writes nothing.
func (s *Store) CheckTransaction(ctx context.Context) error {
	if err := s.foreign(ctx); err != nil {
		return err
	}
	_, err := transaction.Value(ctx, liveKey{}, func() bool { return true })
	return err
}

// Insert keeps records once the transaction ctx is in commits. It returns
// transaction.ErrNoTransaction or transaction.ErrTransactionDone, and
// transaction.ErrForeignTransaction in another Manager's transaction when
// Manager is set.
func (s *Store) Insert(ctx context.Context, records []outbox.Record) error {
	if err := s.foreign(ctx); err != nil {
		return err
	}
	copied := make([]outbox.Record, len(records))
	for i, r := range records {
		copied[i] = clone(r)
	}
	return transaction.AfterCommit(ctx, func(context.Context) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.records == nil {
			s.records = make(map[string]*stored)
		}
		for _, r := range copied {
			s.seq++
			s.records[r.ID] = &stored{seq: s.seq, record: r}
		}
	})
}

// Claim implements outbox.Store.
func (s *Store) Claim(_ context.Context, req outbox.ClaimRequest) ([]outbox.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var due []*stored
	for _, st := range s.records {
		r := st.record
		if r.Status == outbox.StatusPending && !s.heldLocked(r.ID) &&
			slices.Contains(req.Handlers, r.Handler) &&
			!r.NextAttemptAt.After(req.Now) &&
			!r.LeaseUntil.After(req.Now) {
			due = append(due, st)
		}
	}
	slices.SortFunc(due, func(a, b *stored) int { return a.seq - b.seq })
	if len(due) > req.Limit {
		due = due[:max(req.Limit, 0)]
	}
	claimed := make([]outbox.Record, 0, len(due))
	for _, st := range due {
		st.record.LeaseOwner = req.Owner
		st.record.LeaseUntil = req.LeaseUntil
		st.record.Attempts++
		st.record.UpdatedAt = time.Now()
		claimed = append(claimed, clone(st.record))
	}
	return claimed, nil
}

// Advance implements outbox.Store: in a transaction it checks the lease at
// once and sets Progress when the transaction commits.
func (s *Store) Advance(ctx context.Context, lease outbox.Lease, progress int) error {
	if err := s.foreign(ctx); err != nil {
		return err
	}
	apply := func(r *outbox.Record) { r.Progress = max(r.Progress, progress) }
	if err := s.check(lease); err != nil {
		return err
	}
	err := transaction.AfterCommit(ctx, func(context.Context) {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.held, lease.RecordID)
		if st, err := s.leased(lease); err == nil {
			apply(&st.record)
			st.record.UpdatedAt = time.Now()
		}
	})
	switch {
	case errors.Is(err, transaction.ErrNoTransaction):
		return s.update(lease, apply)
	case err != nil:
		return err
	}
	var stx statefulTx
	if s.Manager != nil {
		if tx, txErr := s.Manager.Current(ctx); txErr == nil {
			stx, _ = tx.(statefulTx)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = make(map[string]heldEntry)
	}
	s.held[lease.RecordID] = heldEntry{ctx: ctx, tx: stx}
	return nil
}

type liveKey struct{}

// heldLocked reports whether a live or committing transaction holds the record id.
func (s *Store) heldLocked(id string) bool {
	entry, found := s.held[id]
	if !found {
		return false
	}
	if entry.tx != nil {
		switch entry.tx.State() {
		case transactiontest.Open, transactiontest.Committed:
			return true
		default:
			delete(s.held, id)
			return false
		}
	}
	if _, err := transaction.Value(entry.ctx, liveKey{}, func() bool { return true }); err != nil {
		delete(s.held, id) // the transaction has ended
		return false
	}
	return true
}

// foreign returns transaction.ErrForeignTransaction for a ctx in a
// transaction of a Manager other than s.Manager, when it is set.
func (s *Store) foreign(ctx context.Context) error {
	if s.Manager == nil {
		return nil
	}
	if _, err := s.Manager.Current(ctx); errors.Is(err, transaction.ErrForeignTransaction) {
		return err
	}
	return nil
}

// Complete implements outbox.Store.
func (s *Store) Complete(_ context.Context, lease outbox.Lease) error {
	return s.update(lease, func(r *outbox.Record) {
		r.Status = outbox.StatusDone
		release(r)
	})
}

// Retry implements outbox.Store.
func (s *Store) Retry(_ context.Context, lease outbox.Lease, nextAttemptAt time.Time, cause string) error {
	return s.update(lease, func(r *outbox.Record) {
		r.NextAttemptAt, r.LastError = nextAttemptAt, cause
		release(r)
	})
}

// Fail implements outbox.Store.
func (s *Store) Fail(_ context.Context, lease outbox.Lease, cause string) error {
	return s.update(lease, func(r *outbox.Record) {
		r.Status, r.LastError = outbox.StatusFailed, cause
		release(r)
	})
}

// RetryFailed implements outbox.Store.
func (s *Store) RetryFailed(_ context.Context, handlers []string, now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, st := range s.records {
		if st.record.Status == outbox.StatusFailed && slices.Contains(handlers, st.record.Handler) {
			st.record.Status, st.record.NextAttemptAt, st.record.UpdatedAt = outbox.StatusPending, now, time.Now()
			n++
		}
	}
	return n, nil
}

// Skip implements outbox.Store.
func (s *Store) Skip(_ context.Context, id string, index int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, found := s.records[id]
	if !found || st.record.Progress != index ||
		(st.record.Status != outbox.StatusPending && st.record.Status != outbox.StatusFailed) {
		return outbox.ErrRecordNotFound
	}
	r := &st.record
	r.Progress = index + 1
	r.Status = outbox.StatusPending
	if r.Progress >= len(r.Events) {
		r.Status = outbox.StatusDone
	}
	release(r)
	r.UpdatedAt = time.Now()
	return nil
}

// Failed implements outbox.Store.
func (s *Store) Failed(_ context.Context, limit int) ([]outbox.Record, error) {
	var failed []outbox.Record
	for _, r := range s.Records() {
		if r.Status == outbox.StatusFailed && len(failed) < limit {
			failed = append(failed, r)
		}
	}
	return failed, nil
}

// Purge implements outbox.Store.
func (s *Store) Purge(_ context.Context, before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for id, st := range s.records {
		r := st.record
		if r.Status == outbox.StatusDone && r.UpdatedAt.Before(before) {
			delete(s.records, id)
			n++
		}
	}
	return n, nil
}

// Counts implements outbox.Store.
func (s *Store) Counts(context.Context) ([]outbox.Count, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	type key struct {
		handler string
		status  outbox.Status
	}
	counts := make(map[key]*outbox.Count)
	for _, st := range s.records {
		r := st.record
		if r.Status != outbox.StatusPending && r.Status != outbox.StatusFailed {
			continue
		}
		c, found := counts[key{r.Handler, r.Status}]
		if !found {
			c = &outbox.Count{Handler: r.Handler, Status: r.Status, Oldest: r.CreatedAt}
			counts[key{r.Handler, r.Status}] = c
		}
		c.Records++
		if r.CreatedAt.Before(c.Oldest) {
			c.Oldest = r.CreatedAt
		}
	}
	result := make([]outbox.Count, 0, len(counts))
	for _, c := range counts {
		result = append(result, *c)
	}
	slices.SortFunc(result, func(a, b outbox.Count) int {
		if a.Handler != b.Handler {
			if a.Handler < b.Handler {
				return -1
			}
			return 1
		}
		return int(a.Status) - int(b.Status)
	})
	return result, nil
}

// Records returns every record the Store keeps, oldest first.
func (s *Store) Records() []outbox.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := slices.Collect(maps.Values(s.records))
	slices.SortFunc(all, func(a, b *stored) int { return a.seq - b.seq })
	records := make([]outbox.Record, len(all))
	for i, st := range all {
		records[i] = clone(st.record)
	}
	return records
}

func (s *Store) update(lease outbox.Lease, apply func(*outbox.Record)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.leased(lease)
	if err != nil {
		return err
	}
	apply(&st.record)
	st.record.UpdatedAt = time.Now()
	return nil
}

// check returns outbox.ErrLeaseLost unless lease holds.
func (s *Store) check(lease outbox.Lease) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.leased(lease)
	return err
}

func (s *Store) leased(lease outbox.Lease) (*stored, error) {
	st, found := s.records[lease.RecordID]
	if !found || st.record.Status != outbox.StatusPending ||
		st.record.LeaseOwner != lease.Owner || st.record.Attempts != lease.Attempt {
		return nil, outbox.ErrLeaseLost
	}
	return st, nil
}

func release(r *outbox.Record) {
	r.LeaseOwner, r.LeaseUntil = "", time.Time{}
}

func clone(r outbox.Record) outbox.Record {
	r.Events = slices.Clone(r.Events)
	for i := range r.Events {
		r.Events[i].Payload = slices.Clone(r.Events[i].Payload)
	}
	r.Trace = maps.Clone(r.Trace)
	return r
}
