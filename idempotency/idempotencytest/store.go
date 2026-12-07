// Package idempotencytest provides Store, an in-memory idempotency.Store for
// unit tests of write use cases, and TestStore, the conformance suite every
// Store adapter passes. Pair Store with a transaction.Manager over a
// transactiontest.Driver.
package idempotencytest

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/go-jimu/components/idempotency"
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

type recordKey struct {
	scope string
	key   string
}

type liveKey struct{}

// Store is an in-memory idempotency.Store. Complete inside a transaction holds
// the record (as by a database row lock) until the transaction ends and applies
// StatusCompleted once that transaction commits. Set Manager to scope the Store
// to one database so another Manager's transaction returns
// transaction.ErrForeignTransaction. Its methods are safe for concurrent use.
type Store struct {
	Manager *transaction.Manager

	mu      sync.Mutex
	records map[recordKey]idempotency.Record
	held    map[recordKey]heldEntry
}

var _ idempotency.Store = (*Store)(nil)

// Acquire atomically inserts a new StatusInProgress record, returns an active
// StatusCompleted/StatusInProgress record, or reclaims an expired lease.
func (s *Store) Acquire(_ context.Context, req idempotency.AcquireRequest) (idempotency.AcquireResult, error) {
	if req.Scope == "" {
		return idempotency.AcquireResult{}, idempotency.ErrEmptyScope
	}
	if req.Key == "" {
		return idempotency.AcquireResult{}, idempotency.ErrEmptyKey
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.records == nil {
		s.records = make(map[recordKey]idempotency.Record)
	}

	k := recordKey{scope: req.Scope, key: req.Key}
	existing, found := s.records[k]
	held := s.heldLocked(k)
	if found && !held && !existing.ExpiresAt.IsZero() && !req.Now.Before(existing.ExpiresAt) &&
		(existing.Status == idempotency.StatusCompleted || !req.Now.Before(existing.LeaseUntil)) {
		delete(s.records, k)
		found = false
	}

	if found {
		if existing.Fingerprint != req.Fingerprint {
			return idempotency.AcquireResult{}, idempotency.ErrFingerprintMismatch
		}
		if existing.Status == idempotency.StatusCompleted {
			return idempotency.AcquireResult{
				Outcome: idempotency.AcquireCompleted,
				Record:  cloneRecord(existing),
			}, nil
		}
		if held || req.Now.Before(existing.LeaseUntil) {
			return idempotency.AcquireResult{
				Outcome: idempotency.AcquireInProgress,
				Record:  cloneRecord(existing),
			}, nil
		}
		// Lease expired: reclaim with incremented Attempt.
		existing.Owner = req.Owner
		existing.Attempt++
		existing.LeaseUntil = req.LeaseUntil
		existing.ExpiresAt = req.ExpiresAt
		existing.UpdatedAt = time.Now()
		s.records[k] = existing
		return idempotency.AcquireResult{
			Outcome: idempotency.AcquireNew,
			Lease: idempotency.Lease{
				Scope:   existing.Scope,
				Key:     existing.Key,
				Owner:   existing.Owner,
				Attempt: existing.Attempt,
			},
			Record: cloneRecord(existing),
		}, nil
	}

	rec := idempotency.Record{
		Scope:       req.Scope,
		Key:         req.Key,
		Fingerprint: req.Fingerprint,
		Status:      idempotency.StatusInProgress,
		Owner:       req.Owner,
		Attempt:     1,
		LeaseUntil:  req.LeaseUntil,
		CreatedAt:   req.Now,
		UpdatedAt:   time.Now(),
		ExpiresAt:   req.ExpiresAt,
	}
	s.records[k] = rec
	return idempotency.AcquireResult{
		Outcome: idempotency.AcquireNew,
		Lease: idempotency.Lease{
			Scope:   rec.Scope,
			Key:     rec.Key,
			Owner:   rec.Owner,
			Attempt: rec.Attempt,
		},
		Record: cloneRecord(rec),
	}, nil
}

// Complete marks the record completed fenced by lease. When ctx carries a live
// transaction, the record is held until that transaction ends and transitions
// to StatusCompleted once the transaction commits.
func (s *Store) Complete(ctx context.Context, lease idempotency.Lease, response []byte, expiresAt time.Time) error {
	if err := s.foreign(ctx); err != nil {
		return err
	}
	copied := append([]byte(nil), response...)

	if err := s.checkLease(lease); err != nil {
		return err
	}

	err := transaction.BeforeCommit(ctx, func(txCtx context.Context) error {
		if err := s.checkLease(lease); err != nil {
			return err
		}
		return transaction.AfterCommit(txCtx, func(context.Context) {
			_ = s.applyComplete(lease, copied, expiresAt)
		})
	})
	switch {
	case errors.Is(err, transaction.ErrNoTransaction):
		return s.applyComplete(lease, copied, expiresAt)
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
	if err := s.checkLeaseLocked(lease); err != nil {
		return err
	}
	if s.held == nil {
		s.held = make(map[recordKey]heldEntry)
	}
	s.held[recordKey{scope: lease.Scope, key: lease.Key}] = heldEntry{ctx: ctx, tx: stx}
	return nil
}

// Release deletes an in-progress record fenced by lease.
func (s *Store) Release(_ context.Context, lease idempotency.Lease) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := recordKey{scope: lease.Scope, key: lease.Key}
	if s.heldLocked(k) {
		return idempotency.ErrLeaseLost
	}
	rec, found := s.records[k]
	if !found || rec.Status != idempotency.StatusInProgress || rec.Owner != lease.Owner || rec.Attempt != lease.Attempt {
		return idempotency.ErrLeaseLost
	}
	delete(s.records, k)
	return nil
}

// Purge deletes all records whose ExpiresAt < before, preserving held records
// and active unexpired leases.
func (s *Store) Purge(_ context.Context, before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var deleted int64
	for k, rec := range s.records {
		if s.heldLocked(k) {
			continue
		}
		if rec.Status == idempotency.StatusInProgress && !rec.LeaseUntil.Before(before) {
			continue
		}
		if !rec.ExpiresAt.IsZero() && rec.ExpiresAt.Before(before) {
			delete(s.records, k)
			deleted++
		}
	}
	return deleted, nil
}

// Count returns the number of stored records, for test assertions.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}

func (s *Store) heldLocked(k recordKey) bool {
	entry, found := s.held[k]
	if !found {
		return false
	}
	if entry.tx != nil {
		switch entry.tx.State() {
		case transactiontest.Open, transactiontest.Committed:
			return true
		default:
			delete(s.held, k)
			return false
		}
	}
	if _, err := transaction.Value(entry.ctx, liveKey{}, func() bool { return true }); err != nil {
		delete(s.held, k)
		return false
	}
	return true
}

func (s *Store) checkLease(lease idempotency.Lease) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkLeaseLocked(lease)
}

func (s *Store) checkLeaseLocked(lease idempotency.Lease) error {
	k := recordKey{scope: lease.Scope, key: lease.Key}
	rec, found := s.records[k]
	if !found || rec.Status != idempotency.StatusInProgress || rec.Owner != lease.Owner || rec.Attempt != lease.Attempt {
		return idempotency.ErrLeaseLost
	}
	return nil
}

func (s *Store) applyComplete(lease idempotency.Lease, response []byte, expiresAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := recordKey{scope: lease.Scope, key: lease.Key}
	delete(s.held, k)
	rec, found := s.records[k]
	if !found || rec.Status != idempotency.StatusInProgress || rec.Owner != lease.Owner || rec.Attempt != lease.Attempt {
		return idempotency.ErrLeaseLost
	}
	rec.Status = idempotency.StatusCompleted
	rec.Response = append([]byte(nil), response...)
	rec.ExpiresAt = expiresAt
	rec.UpdatedAt = time.Now()
	s.records[k] = rec
	return nil
}

func (s *Store) foreign(ctx context.Context) error {
	if s.Manager == nil {
		return nil
	}
	_, err := s.Manager.Current(ctx)
	if errors.Is(err, transaction.ErrNoTransaction) {
		return nil
	}
	return err
}

func cloneRecord(r idempotency.Record) idempotency.Record {
	r.Response = append([]byte(nil), r.Response...)
	return r
}
