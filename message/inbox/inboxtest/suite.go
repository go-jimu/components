package inboxtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-jimu/components/message/inbox"
	"github.com/go-jimu/components/transaction"
)

// Harness is one empty inbox.Store under test, the Transactor of its database,
// and the Transactor of another database whose transactions are foreign to it.
type Harness struct {
	Store      inbox.Store
	Transactor transaction.Transactor
	Foreign    transaction.Transactor
}

// TestStore checks a Store adapter against the inbox.Store contract; see
// "Writing a store" in package inbox.
func TestStore(t *testing.T, newHarness func(t *testing.T) Harness) {
	t.Helper()
	for _, c := range storeCases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			c.run(t, h, time.Now().Truncate(time.Millisecond))
		})
	}
}

var storeCases = []struct {
	name string
	run  func(t *testing.T, h Harness, base time.Time)
}{
	{"RecordRequiresTransaction", func(t *testing.T, h Harness, base time.Time) {
		err := h.Store.Record(context.Background(), "consumer-a", "msg-1", base)
		if !errors.Is(err, transaction.ErrNoTransaction) {
			t.Fatalf("Record outside tx = %v, want ErrNoTransaction", err)
		}
	}},
	{"RecordRejectsForeignTransaction", func(t *testing.T, h Harness, base time.Time) {
		err := h.Foreign.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-a", "msg-1", base)
		})
		if !errors.Is(err, transaction.ErrForeignTransaction) {
			t.Fatalf("Record in foreign tx = %v, want ErrForeignTransaction", err)
		}
	}},
	{"RecordCommitAndDuplicate", func(t *testing.T, h Harness, base time.Time) {
		err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-a", "msg-1", base)
		})
		if err != nil {
			t.Fatalf("first Record = %v", err)
		}

		// Same consumer + same messageID returns ErrDuplicate.
		err = h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-a", "msg-1", base.Add(time.Second))
		})
		if !errors.Is(err, inbox.ErrDuplicate) {
			t.Fatalf("duplicate Record = %v, want ErrDuplicate", err)
		}

		// Different consumer + same messageID succeeds independently.
		err = h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-b", "msg-1", base)
		})
		if err != nil {
			t.Fatalf("other consumer Record = %v", err)
		}
	}},
	{"RecordComparesKeysExactly", func(t *testing.T, h Harness, base time.Time) {
		record := func(consumer, messageID string) error {
			return h.Transactor.Within(context.Background(), func(ctx context.Context) error {
				return h.Store.Record(ctx, consumer, messageID, base)
			})
		}
		keys := keyVariants()
		for _, key := range keys {
			if err := record("consumer-a", key); err != nil {
				t.Fatalf("Record(consumer-a, %q) = %v, want nil: message IDs compare byte for byte", key, err)
			}
			if err := record(key, "msg-1"); err != nil {
				t.Fatalf("Record(%q, msg-1) = %v, want nil: consumers compare byte for byte", key, err)
			}
		}
		for _, key := range keys {
			if err := record("consumer-a", key); !errors.Is(err, inbox.ErrDuplicate) {
				t.Fatalf("Record(consumer-a, %q) again = %v, want ErrDuplicate", key, err)
			}
			if err := record(key, "msg-1"); !errors.Is(err, inbox.ErrDuplicate) {
				t.Fatalf("Record(%q, msg-1) again = %v, want ErrDuplicate", key, err)
			}
		}
	}},
	{"RecordDuplicateWithinSameTransaction", func(t *testing.T, h Harness, base time.Time) {
		err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			if err := h.Store.Record(ctx, "consumer-a", "msg-1", base); err != nil {
				return err
			}
			return h.Store.Record(ctx, "consumer-a", "msg-1", base)
		})
		if !errors.Is(err, inbox.ErrDuplicate) {
			t.Fatalf("same-tx duplicate = %v, want ErrDuplicate", err)
		}
	}},
	{"RecordRolledBackCanRetry", func(t *testing.T, h Harness, base time.Time) {
		rollback := errors.New("business failure")
		err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			if err := h.Store.Record(ctx, "consumer-a", "msg-1", base); err != nil {
				return err
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("Within = %v, want rollback", err)
		}

		// Retry after rollback must succeed.
		err = h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-a", "msg-1", base.Add(time.Second))
		})
		if err != nil {
			t.Fatalf("retry after rollback = %v", err)
		}
	}},
	{"PurgeRemovesExpiredOnly", func(t *testing.T, h Harness, base time.Time) {
		err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			if err := h.Store.Record(ctx, "consumer-a", "old", base.Add(-2*time.Hour)); err != nil {
				return err
			}
			return h.Store.Record(ctx, "consumer-a", "fresh", base)
		})
		if err != nil {
			t.Fatal(err)
		}

		n, err := h.Store.Purge(context.Background(), base.Add(-time.Hour))
		if err != nil || n != 1 {
			t.Fatalf("Purge = (%d, %v), want (1, nil)", n, err)
		}

		// Purged key can be recorded again; fresh key still duplicates.
		if err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-a", "old", base)
		}); err != nil {
			t.Fatalf("re-record purged key = %v", err)
		}
		if err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-a", "fresh", base)
		}); !errors.Is(err, inbox.ErrDuplicate) {
			t.Fatalf("fresh key after purge = %v, want ErrDuplicate", err)
		}
	}},
	{"RecordDuplicateKeepsTransactionUsable", func(t *testing.T, h Harness, base time.Time) {
		if err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-a", "msg-1", base)
		}); err != nil {
			t.Fatalf("seed Record = %v", err)
		}

		// A duplicate check returning ErrDuplicate must leave the transaction
		// active and committable (e.g., ON CONFLICT DO NOTHING, not raw 23505).
		err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			if recErr := h.Store.Record(ctx, "consumer-a", "msg-1", base.Add(time.Second)); !errors.Is(recErr, inbox.ErrDuplicate) {
				t.Fatalf("duplicate Record = %v, want ErrDuplicate", recErr)
			}
			return h.Store.Record(ctx, "consumer-a", "msg-2", base.Add(time.Second))
		})
		if err != nil {
			t.Fatalf("commit after ignored ErrDuplicate = %v, want nil", err)
		}

		// Verify msg-2 committed durably.
		if err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-a", "msg-2", base.Add(2*time.Second))
		}); !errors.Is(err, inbox.ErrDuplicate) {
			t.Fatalf("msg-2 after commit = %v, want ErrDuplicate", err)
		}
	}},
	{"RecordConcurrentTransactionsDeduplicate", func(t *testing.T, h Harness, base time.Time) {
		tx1Recorded := make(chan struct{})
		tx1Done := make(chan error, 1)
		tx2Done := make(chan error, 1)

		go func() {
			tx1Done <- h.Transactor.Within(context.Background(), func(ctx context.Context) error {
				if err := h.Store.Record(ctx, "consumer-a", "race-1", base); err != nil {
					close(tx1Recorded)
					return err
				}
				close(tx1Recorded)
				time.Sleep(20 * time.Millisecond)
				return nil
			})
		}()

		go func() {
			<-tx1Recorded
			tx2Done <- h.Transactor.Within(context.Background(), func(ctx context.Context) error {
				return h.Store.Record(ctx, "consumer-a", "race-1", base)
			})
		}()

		err1 := <-tx1Done
		err2 := <-tx2Done
		if err1 != nil {
			t.Fatalf("tx1 = %v, want nil", err1)
		}
		if !errors.Is(err2, inbox.ErrDuplicate) && !errors.Is(err2, transaction.ErrConflict) {
			t.Fatalf("tx2 = %v, want ErrDuplicate or transaction.ErrConflict", err2)
		}

		// Final state must have race-1 durably recorded.
		if err := h.Transactor.Within(context.Background(), func(ctx context.Context) error {
			return h.Store.Record(ctx, "consumer-a", "race-1", base.Add(time.Second))
		}); !errors.Is(err, inbox.ErrDuplicate) {
			t.Fatalf("post-race Record = %v, want ErrDuplicate", err)
		}
	}},
}

// keyVariants returns keys that are pairwise different strings that a
// database collation may still compare as equal: they differ only in letter
// case, a trailing space, an accent, or Unicode normalization. A Store that
// compares keys byte for byte keeps every one apart. Each is at most six
// characters long, so it fits every key column. The inbox, idempotency, and
// outbox suites keep the same list.
func keyVariants() []string {
	return []string{
		"Key-\u00e9",  // é precomposed
		"key-\u00e9",  // letter case, which case-insensitive collations fold
		"KEY-\u00c9",  // letter case of the accented letter too
		"Key-\u00e9 ", // trailing space, which PAD SPACE collations ignore
		"Key-e\u0301", // é decomposed, which normalizing comparisons equate
		"Key-e",       // no accent, which accent-insensitive collations equate
	}
}
