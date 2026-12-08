package outbox_test

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/go-jimu/components/event/outbox"
	"github.com/go-jimu/components/observe"
)

// Intent: a record's Relay run emits the rows of "Observation" in package
// observe: a consumer handle per event; store updates appear only when the
// lease is lost, as TestLeaseLostOnRetryDoesNotDoubleCountHandleAction
// checks.
func TestRelayOperationsMatchObserveTable(t *testing.T) {
	var mu sync.Mutex
	var ops []observe.Operation
	obs := observe.ObserverFunc(func(ctx context.Context, op observe.Operation) (context.Context, func(observe.Result)) {
		mu.Lock()
		ops = append(ops, op)
		mu.Unlock()
		return ctx, nil
	})
	f := newFixture(t, outbox.WithObserver(obs))
	h := newHandler("projector", OrderPaid{}.Kind(), OrderShipped{}.Kind())
	f.subscribe(h)
	f.run()
	if err := f.dispatch(OrderPaid{OrderID: "o-1"}, OrderShipped{OrderID: "o-1"}); err != nil {
		t.Fatalf("dispatch = %v", err)
	}
	h.wait(t, 2)
	f.waitFor("the record to complete", f.settled(outbox.StatusDone))

	id := f.store.Records()[0].ID
	row := func(action string, role observe.Role, kind string) observe.Operation {
		return observe.Operation{
			Component: observe.ComponentEventOutbox, Action: action, Role: role,
			Kind: kind, ID: id, Handler: "projector", Attempt: 1,
		}
	}
	want := []observe.Operation{
		row(observe.ActionHandle, observe.RoleConsumer, "order.paid"),
		row(observe.ActionHandle, observe.RoleConsumer, "order.shipped"),
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(ops, want) {
		t.Fatalf("ops =\n%+v\nwant\n%+v", ops, want)
	}
}
