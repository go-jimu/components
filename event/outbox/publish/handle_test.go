package publish

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/outbox"
	"github.com/go-jimu/components/message"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type userCreated struct {
	UserID     string
	OccurredAt time.Time
}

func (userCreated) Kind() event.Kind { return "user.created" }

type publisherFunc func(context.Context, message.Message) error

func (f publisherFunc) Publish(ctx context.Context, msg message.Message) error { return f(ctx, msg) }

// Intent: a failure every retry would repeat fails the record, and a failure
// of Publish is retried unless Publish itself reports it permanent.
func TestHandleClassifiesFailures(t *testing.T) {
	occurredAt := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	valid := func(e userCreated) Outgoing {
		return Outgoing{Payload: wrapperspb.String(e.UserID), Key: e.UserID, OccurredAt: e.OccurredAt}
	}
	inRelay := outbox.ContextWithDelivery(context.Background(), outbox.Delivery{RecordID: "r-1"})
	errBroker := errors.New("broker unavailable")
	ok := publisherFunc(func(context.Context, message.Message) error { return nil })

	tests := []struct {
		name          string
		ctx           context.Context
		translate     func(userCreated) Outgoing
		pub           message.Publisher
		wantPermanent bool
		wantErr       error
	}{
		{
			name:          "outside a relay delivery",
			ctx:           context.Background(),
			translate:     valid,
			pub:           ok,
			wantPermanent: true,
		},
		{
			name: "nil payload",
			ctx:  inRelay,
			translate: func(e userCreated) Outgoing {
				return Outgoing{Kind: "user.v1.UserRegistered", OccurredAt: e.OccurredAt}
			},
			pub:           ok,
			wantPermanent: true,
			wantErr:       message.ErrNilPayload,
		},
		{
			name: "nil payload and no kind",
			ctx:  inRelay,
			translate: func(e userCreated) Outgoing {
				return Outgoing{OccurredAt: e.OccurredAt}
			},
			pub:           ok,
			wantPermanent: true,
			wantErr:       message.ErrEmptyKind,
		},
		{
			name: "zero occurred-at",
			ctx:  inRelay,
			translate: func(e userCreated) Outgoing {
				return Outgoing{Payload: wrapperspb.String(e.UserID)}
			},
			pub:           ok,
			wantPermanent: true,
			wantErr:       errZeroOccurredAt,
		},
		{
			name:      "publish fails",
			ctx:       inRelay,
			translate: valid,
			pub: publisherFunc(func(context.Context, message.Message) error {
				return errBroker
			}),
			wantErr: errBroker,
		},
		{
			name:      "publish fails permanently",
			ctx:       inRelay,
			translate: valid,
			pub: publisherFunc(func(context.Context, message.Message) error {
				return message.ErrPermanent
			}),
			wantPermanent: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := handle("h", tt.pub, tt.translate)(tt.ctx, userCreated{UserID: "u-1", OccurredAt: occurredAt})
			if err == nil {
				t.Fatal("handle = nil, want an error")
			}
			if got := errors.Is(err, outbox.ErrPermanent); got != tt.wantPermanent {
				t.Errorf("handle = %v, permanent %v, want %v", err, got, tt.wantPermanent)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("handle = %v, want it to wrap %v", err, tt.wantErr)
			}
		})
	}
}
