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
}
