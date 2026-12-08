package publish_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/outbox"
	"github.com/go-jimu/components/event/outbox/outboxtest"
	"github.com/go-jimu/components/event/outbox/publish"
	"github.com/go-jimu/components/message"
	"github.com/go-jimu/components/retry"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The example uses wrapperspb.StringValue as the published contract; a
// service uses its own generated type, such as userv1.UserRegisteredV1.

// UserCreated is the domain event a use case dispatches.
type UserCreated struct {
	UserID     string    `json:"user_id"`
	Name       string    `json:"name"`
	OccurredAt time.Time `json:"occurred_at"`
}

func (UserCreated) Kind() event.Kind { return "user.created" }

// userRegistered translates UserCreated into the published contract: a plain
// function of the event, with OccurredAt taken from it.
func userRegistered(e UserCreated) publish.Outgoing {
	return publish.Outgoing{
		Payload:    wrapperspb.String(e.Name),
		Key:        e.UserID,
		OccurredAt: e.OccurredAt,
	}
}

// flakyBroker fails its first Publish, as a broker that is briefly down.
type flakyBroker struct {
	ids  []string
	done chan struct{}
}

func (b *flakyBroker) Publish(_ context.Context, msg message.Message) error {
	b.ids = append(b.ids, msg.ID())
	if len(b.ids) == 1 {
		return errors.New("broker unavailable")
	}
	fmt.Printf("published %s key=%s payload=%q\n", msg.Kind(), msg.Key(), msg.Payload().(*wrapperspb.StringValue).GetValue())
	close(b.done)
	return nil
}

func ExampleBind() {
	manager, _ := transaction.NewManager(&transactiontest.Driver{})
	ob, _ := outbox.New(&outboxtest.Store{Manager: manager}, outbox.NewRegistry(),
		outbox.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		outbox.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: time.Millisecond, Jitter: retry.JitterNone})),
		outbox.WithPollInterval(5*time.Millisecond))
	broker := &flakyBroker{done: make(chan struct{})}

	// Runtime composition: one line per published message.
	_ = publish.Bind(ob, "user.publish-user-registered", broker, userRegistered)

	go func() { _ = ob.Run(context.Background()) }()
	defer func() { _ = ob.Shutdown(context.Background()) }()

	// A use case records UserCreated with the User.
	_ = manager.Within(context.Background(), func(ctx context.Context) error {
		return ob.Dispatch(ctx, UserCreated{UserID: "u-1", Name: "alice", OccurredAt: time.Now()})
	})

	<-broker.done
	fmt.Println("attempts:", len(broker.ids), "same message ID:", broker.ids[0] == broker.ids[1])
	// Output:
	// published google.protobuf.StringValue key=u-1 payload="alice"
	// attempts: 2 same message ID: true
}
