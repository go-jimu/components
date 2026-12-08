package publish_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/outbox"
	"github.com/go-jimu/components/event/outbox/outboxtest"
	"github.com/go-jimu/components/event/outbox/publish"
	"github.com/go-jimu/components/message"
	"github.com/go-jimu/components/retry"
	"github.com/go-jimu/components/transaction"
	"github.com/go-jimu/components/transaction/transactiontest"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// recordingPublisher fails the first attempt of every message ID, then
// records what it publishes.
type recordingPublisher struct {
	mu        sync.Mutex
	attempts  map[string]int
	published chan message.Message
}

func newRecordingPublisher() *recordingPublisher {
	return &recordingPublisher{attempts: map[string]int{}, published: make(chan message.Message, 16)}
}

func (p *recordingPublisher) Publish(_ context.Context, msg message.Message) error {
	p.mu.Lock()
	p.attempts[msg.ID()]++
	first := p.attempts[msg.ID()] == 1
	p.mu.Unlock()
	if first {
		return errors.New("broker unavailable")
	}
	p.published <- msg
	return nil
}

func newOutbox(t *testing.T) (*outbox.Outbox, *transaction.Manager) {
	t.Helper()
	manager, err := transaction.NewManager(&transactiontest.Driver{})
	if err != nil {
		t.Fatal(err)
	}
	ob, err := outbox.New(&outboxtest.Store{Manager: manager}, outbox.NewRegistry(),
		outbox.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		outbox.WithPollInterval(5*time.Millisecond),
		outbox.WithBackoff(retry.Constant(retry.ConstantConfig{Delay: time.Millisecond, Jitter: retry.JitterNone})),
	)
	if err != nil {
		t.Fatal(err)
	}
	return ob, manager
}

func run(t *testing.T, ob *outbox.Outbox) {
	t.Helper()
	runDone := make(chan error, 1)
	go func() { runDone <- ob.Run(context.Background()) }()
	t.Cleanup(func() {
		if err := ob.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
		if err := <-runDone; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
}

// Intent: a publish retried by the Relay carries the same message ID, so an
// Inbox drops the repeat; distinct events and distinct bindings of one event
// carry distinct IDs, so an Inbox drops nothing else. The message carries
// what translate built.
func TestBindPublishesTheSameMessageOnEveryAttempt(t *testing.T) {
	ob, manager := newOutbox(t)
	pub := newRecordingPublisher()
	occurredAt := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)

	registered := func(e UserCreated) publish.Outgoing {
		return publish.Outgoing{
			Payload:    wrapperspb.String(e.Name),
			Key:        e.UserID,
			OccurredAt: e.OccurredAt,
			Headers:    map[string]string{"schema": "v1"},
		}
	}
	welcomed := func(e UserCreated) publish.Outgoing {
		return publish.Outgoing{Kind: "user.v1.Welcomed", Payload: wrapperspb.String(e.UserID), Key: e.UserID, OccurredAt: e.OccurredAt}
	}
	if err := publish.Bind(ob, "user.publish-registered", pub, registered); err != nil {
		t.Fatal(err)
	}
	if err := publish.Bind(ob, "user.publish-welcomed", pub, welcomed); err != nil {
		t.Fatal(err)
	}
	run(t, ob)

	err := manager.Within(context.Background(), func(ctx context.Context) error {
		return ob.DispatchAll(ctx, []event.Event{
			UserCreated{UserID: "u-1", Name: "alice", OccurredAt: occurredAt},
			UserCreated{UserID: "u-2", Name: "bob", OccurredAt: occurredAt},
		})
	})
	if err != nil {
		t.Fatalf("Within: %v", err)
	}

	got := map[string]message.Message{}
	for range 4 {
		select {
		case msg := <-pub.published:
			if _, dup := got[msg.ID()]; dup {
				t.Fatalf("message ID %q published for two events or bindings", msg.ID())
			}
			got[msg.ID()] = msg
		case <-time.After(5 * time.Second):
			t.Fatalf("published %d messages, want 4", len(got))
		}
	}

	pub.mu.Lock()
	defer pub.mu.Unlock()
	byKind := map[message.Kind]int{}
	for id, msg := range got {
		if pub.attempts[id] != 2 {
			t.Errorf("message %s published on %d attempts under its ID, want 2", id, pub.attempts[id])
		}
		if !msg.OccurredAt().Equal(occurredAt) {
			t.Errorf("message %s OccurredAt = %v, want %v", id, msg.OccurredAt(), occurredAt)
		}
		byKind[msg.Kind()]++
		if msg.Kind() != message.KindOf(&wrapperspb.StringValue{}) {
			continue
		}
		want := map[string]string{"u-1": "alice", "u-2": "bob"}[msg.Key()]
		if !proto.Equal(msg.Payload(), wrapperspb.String(want)) {
			t.Errorf("message %s with key %q has payload %v, want %q", id, msg.Key(), msg.Payload(), want)
		}
		if msg.Headers()["schema"] != "v1" {
			t.Errorf("message %s headers = %v, want schema=v1", id, msg.Headers())
		}
	}
	if byKind[message.KindOf(&wrapperspb.StringValue{})] != 2 || byKind["user.v1.Welcomed"] != 2 {
		t.Errorf("published kinds = %v, want two of each binding", byKind)
	}
}

// Intent: Bind rejects a binding that could never publish when it is made,
// not when the first event runs.
func TestBindRejectsInvalidArguments(t *testing.T) {
	ob, _ := newOutbox(t)
	pub := newRecordingPublisher()
	translate := func(UserCreated) publish.Outgoing { return publish.Outgoing{} }

	tests := []struct {
		name string
		bind func() error
		want error
	}{
		{"nil publisher", func() error { return publish.Bind(ob, "h", nil, translate) }, publish.ErrNilPublisher},
		{"nil translate", func() error { return publish.Bind[UserCreated](ob, "h", pub, nil) }, outbox.ErrNilHandler},
		{"nil outbox", func() error { return publish.Bind(nil, "h", pub, translate) }, outbox.ErrInvalidHandler},
		{"empty name", func() error { return publish.Bind(ob, "", pub, translate) }, outbox.ErrInvalidHandler},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.bind(); !errors.Is(err, tt.want) {
				t.Errorf("Bind = %v, want %v", err, tt.want)
			}
		})
	}

	if err := publish.Bind(ob, "h", pub, translate); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if err := publish.Bind(ob, "h", pub, translate); !errors.Is(err, outbox.ErrDuplicateHandler) {
		t.Errorf("second Bind under one name = %v, want ErrDuplicateHandler", err)
	}
}

// Intent: Outgoing is message.Message without its ID, plus FactID, so a
// message published through Bind never needs a field Outgoing lacks. A field
// added to message.Message fails this test until Outgoing carries it too.
func TestOutgoingMirrorsMessageWithoutID(t *testing.T) {
	var accessors []string
	msgType := reflect.TypeFor[message.Message]()
	for i := range msgType.NumMethod() {
		if name := msgType.Method(i).Name; name != "ID" {
			accessors = append(accessors, name)
		}
	}
	var fields []string
	for field := range reflect.TypeFor[publish.Outgoing]().Fields() {
		if field.Name != "FactID" {
			fields = append(fields, field.Name)
		}
	}
	slices.Sort(fields)
	if !slices.Equal(accessors, fields) {
		t.Errorf("Outgoing fields = %v, want the message.Message accessors but ID, plus FactID: %v", fields, accessors)
	}
}

// collectingPublisher records every message it publishes.
type collectingPublisher struct{ published chan message.Message }

func (p collectingPublisher) Publish(_ context.Context, msg message.Message) error {
	p.published <- msg
	return nil
}

// Intent: with a FactID, every dispatch of one fact through one binding
// publishes the same message ID, so an Inbox drops the re-assertion, while
// another binding of the fact publishes its own ID; without one, each
// dispatch publishes a new ID. The ID fits an Inbox key however long the
// FactID is.
func TestBindDerivesTheMessageIDFromTheFact(t *testing.T) {
	ob, manager := newOutbox(t)
	pub := collectingPublisher{published: make(chan message.Message, 16)}
	longFact := strings.Repeat("f", 500)
	outgoing := func(kind message.Kind, factID func(UserCreated) string) func(UserCreated) publish.Outgoing {
		return func(e UserCreated) publish.Outgoing {
			return publish.Outgoing{Kind: kind, FactID: factID(e), Payload: wrapperspb.String(e.UserID), OccurredAt: e.OccurredAt}
		}
	}
	fact := func(e UserCreated) string { return longFact + e.UserID }
	bindings := map[string]func(UserCreated) publish.Outgoing{
		"user.publish-registered": outgoing("user.v1.Registered", fact),
		"user.publish-welcomed":   outgoing("user.v1.Welcomed", fact),
		"user.publish-created":    outgoing("user.v1.Created", func(UserCreated) string { return "" }),
	}
	for name, translate := range bindings {
		if err := publish.Bind(ob, name, pub, translate); err != nil {
			t.Fatal(err)
		}
	}
	run(t, ob)

	created := UserCreated{UserID: "u-1", OccurredAt: time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)}
	for range 2 { // the same fact, dispatched in two transactions
		err := manager.Within(context.Background(), func(ctx context.Context) error {
			return ob.Dispatch(ctx, created)
		})
		if err != nil {
			t.Fatalf("Within: %v", err)
		}
	}

	ids := map[message.Kind][]string{}
	for range 6 {
		select {
		case msg := <-pub.published:
			if len(msg.ID()) > 191 {
				t.Errorf("message ID of %d bytes, want one that fits an Inbox key", len(msg.ID()))
			}
			ids[msg.Kind()] = append(ids[msg.Kind()], msg.ID())
		case <-time.After(5 * time.Second):
			t.Fatalf("published %v, want two messages per binding", ids)
		}
	}
	registered, welcomed, plain := ids["user.v1.Registered"], ids["user.v1.Welcomed"], ids["user.v1.Created"]
	if len(registered) != 2 || registered[0] != registered[1] {
		t.Errorf("registered IDs = %v, want one ID for both dispatches of the fact", registered)
	}
	if len(welcomed) != 2 || welcomed[0] != welcomed[1] || welcomed[0] == registered[0] {
		t.Errorf("welcomed IDs = %v, want one ID for the fact, other than registered %v", welcomed, registered)
	}
	if len(plain) != 2 || plain[0] == plain[1] {
		t.Errorf("IDs without a FactID = %v, want one per dispatch", plain)
	}
}
