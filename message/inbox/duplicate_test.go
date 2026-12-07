package inbox_test

import (
	"context"
	"errors"
	"testing"

	"github.com/go-jimu/components/message"
	"github.com/go-jimu/components/message/inbox"
	"github.com/go-jimu/components/message/inbox/inboxtest"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func newInbox(t *testing.T) (*inbox.Inbox, *transaction.Manager) {
	t.Helper()
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	ib, err := inbox.New(&inboxtest.Store{Manager: manager}, manager)
	if err != nil {
		t.Fatal(err)
	}
	return ib, manager
}

// Intent: an Inbox always needs its database's Transactor, so a nil one is a
// construction error rather than a failure on first use.
func TestNewRequiresTransactor(t *testing.T) {
	if _, err := inbox.New(&inboxtest.Store{}, nil); !errors.Is(err, inbox.ErrNilTransactor) {
		t.Fatalf("New err = %v, want ErrNilTransactor", err)
	}
}

// Intent: the caller learns whether fn ran or the message was a duplicate.
func TestWithinReportsDuplicate(t *testing.T) {
	ib, _ := newInbox(t)
	ran := 0
	fn := func(context.Context) error { ran++; return nil }

	duplicate, err := ib.Within(context.Background(), "billing", "msg-1", fn)
	if err != nil || duplicate {
		t.Fatalf("first Within = (%v, %v), want (false, nil)", duplicate, err)
	}
	duplicate, err = ib.Within(context.Background(), "billing", "msg-1", fn)
	if err != nil || !duplicate {
		t.Fatalf("second Within = (%v, %v), want (true, nil)", duplicate, err)
	}
	if ran != 1 {
		t.Fatalf("fn ran %d times, want 1", ran)
	}
}

// Intent: a use case that joins its own transaction can skip the writes it
// makes after JoinTx when the message was a duplicate.
func TestJoinTxReportsDuplicate(t *testing.T) {
	ib, manager := newInbox(t)
	afterJoin := 0
	useCase := func(ctx context.Context) error {
		duplicate, err := ib.JoinTx(ctx, "billing", "msg-1", func(context.Context) error { return nil })
		if err != nil || duplicate {
			return err
		}
		afterJoin++
		return nil
	}
	for range 2 {
		if err := manager.Within(context.Background(), useCase); err != nil {
			t.Fatal(err)
		}
	}
	if afterJoin != 1 {
		t.Fatalf("writes after JoinTx ran %d times, want 1", afterJoin)
	}
}

// Intent: a message that cannot be deduplicated fails permanently instead of
// being redelivered forever.
func TestMiddlewareRejectsUndeduplicableMessagesPermanently(t *testing.T) {
	ib, _ := newInbox(t)
	next := func(context.Context, message.Message) error { return nil }

	noID := ib.Middleware("billing")(next)
	if err := noID(context.Background(), message.Message{}); !errors.Is(err, message.ErrPermanent) || !errors.Is(err, inbox.ErrEmptyMessageID) {
		t.Fatalf("empty message ID err = %v, want ErrPermanent and ErrEmptyMessageID", err)
	}

	msg, err := message.New("billing.invoice", wrapperspb.String("inv-1"))
	if err != nil {
		t.Fatal(err)
	}
	noConsumer := ib.Middleware("")(next)
	if err := noConsumer(context.Background(), msg); !errors.Is(err, message.ErrPermanent) || !errors.Is(err, inbox.ErrEmptyConsumer) {
		t.Fatalf("empty consumer err = %v, want ErrPermanent and ErrEmptyConsumer", err)
	}
}
