// Package inboxtest provides Store, an in-memory inbox.Store for unit tests
// of message handlers, and TestStore, the conformance suite every Store
// adapter passes. Pair Store with a transaction.Manager over a
// transactiontest.Driver.
package inboxtest

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/go-jimu/components/message/inbox"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
)

type statefulTx interface {
	State() transactiontest.State
}

type recordKey struct {
	consumer  string
	messageID string
}

type stagedKey struct{ store *Store }

type stagedBatch struct {
	mu      sync.Mutex
	hooked  bool
	seen    map[recordKey]struct{}
	records map[recordKey]time.Time
}

type heldEntry struct {
	ctx   context.Context
	tx    statefulTx
	batch *stagedBatch
}

type liveKey struct{}

// Store is an in-memory inbox.Store. Record writes join the transaction in ctx,
// hold the key against concurrent transactions (like a database row lock), and
// apply once that transaction commits. Set Manager to scope the Store to one
// database so another Manager's transaction returns
// transaction.ErrForeignTransaction. Its methods are safe for concurrent use.
type Store struct {
	Manager *transaction.Manager

	mu      sync.Mutex
	records map[recordKey]time.Time
	held    map[recordKey]heldEntry
}

var _ inbox.Store = (*Store)(nil)

// Record atomically checks and stages (consumer, messageID) in the transaction
// carried by ctx. See inbox.Store.
func (s *Store) Record(ctx context.Context, consumer, messageID string, processedAt time.Time) error {
	if err := s.foreign(ctx); err != nil {
		return err
	}
	if consumer == "" {
		return inbox.ErrEmptyConsumer
	}
	if messageID == "" {
		return inbox.ErrEmptyMessageID
	}

	batch, err := transaction.Value(ctx, stagedKey{s}, func() *stagedBatch {
		return &stagedBatch{
			seen:    make(map[recordKey]struct{}),
			records: make(map[recordKey]time.Time),
		}
	})
	if err != nil {
		return err
	}

	var stx statefulTx
	if s.Manager != nil {
		if tx, txErr := s.Manager.Current(ctx); txErr == nil {
			stx, _ = tx.(statefulTx)
		}
	}

	key := recordKey{consumer: consumer, messageID: messageID}

	batch.mu.Lock()
	defer batch.mu.Unlock()

	if _, exists := batch.seen[key]; exists {
		return inbox.ErrDuplicate
	}

	s.mu.Lock()
	if _, committed := s.records[key]; committed {
		s.mu.Unlock()
		return inbox.ErrDuplicate
	}
	if holder, held := s.heldLocked(key); held {
		s.mu.Unlock()
		if holder.batch == batch {
			return inbox.ErrDuplicate
		}
		return transaction.ErrConflict
	}
	if s.held == nil {
		s.held = make(map[recordKey]heldEntry)
	}
	s.held[key] = heldEntry{ctx: ctx, tx: stx, batch: batch}
	s.mu.Unlock()

	if !batch.hooked {
		if err := transaction.BeforeCommit(ctx, func(txCtx context.Context) error {
			return s.commitBatch(txCtx, batch)
		}); err != nil {
			s.mu.Lock()
			if cur, ok := s.held[key]; ok && cur.batch == batch {
				delete(s.held, key)
			}
			s.mu.Unlock()
			return err
		}
		batch.hooked = true
	}
	batch.seen[key] = struct{}{}
	batch.records[key] = processedAt
	return nil
}

func (s *Store) heldLocked(k recordKey) (heldEntry, bool) {
	entry, found := s.held[k]
	if !found {
		return heldEntry{}, false
	}
	if entry.tx != nil {
		switch entry.tx.State() {
		case transactiontest.Open, transactiontest.Committed:
			return entry, true
		default:
			delete(s.held, k)
			return heldEntry{}, false
		}
	}
	if _, err := transaction.Value(entry.ctx, liveKey{}, func() bool { return true }); err != nil {
		delete(s.held, k)
		return heldEntry{}, false
	}
	return entry, true
}

func (s *Store) commitBatch(ctx context.Context, batch *stagedBatch) error {
	batch.mu.Lock()
	snapshot := make(map[recordKey]time.Time, len(batch.records))
	for k, v := range batch.records {
		snapshot[k] = v
	}
	clear(batch.records)
	batch.hooked = false
	batch.mu.Unlock()

	s.mu.Lock()
	for k := range snapshot {
		if _, exists := s.records[k]; exists {
			for heldKey := range snapshot {
				if cur, ok := s.held[heldKey]; ok && cur.batch == batch {
					delete(s.held, heldKey)
				}
			}
			s.mu.Unlock()
			return inbox.ErrDuplicate
		}
	}
	s.mu.Unlock()

	return transaction.AfterCommit(ctx, func(context.Context) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.records == nil {
			s.records = make(map[recordKey]time.Time)
		}
		for k, v := range snapshot {
			s.records[k] = v
			if cur, ok := s.held[k]; ok && cur.batch == batch {
				delete(s.held, k)
			}
		}
	})
}

// Purge deletes all committed records with processedAt < before.
func (s *Store) Purge(_ context.Context, before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var deleted int64
	for k, ts := range s.records {
		if ts.Before(before) {
			delete(s.records, k)
			deleted++
		}
	}
	return deleted, nil
}

// Count returns the number of committed records currently stored, for test
// assertions.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}

func (s *Store) foreign(ctx context.Context) error {
	if s.Manager == nil {
		return nil
	}
	_, err := s.Manager.Current(ctx)
	if errors.Is(err, transaction.ErrNoTransaction) {
		return transaction.ErrNoTransaction
	}
	return err
}
