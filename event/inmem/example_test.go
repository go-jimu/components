package inmem_test

import (
	"context"
	"fmt"

	"github.com/go-jimu/components/event"
	"github.com/go-jimu/components/event/inmem"
)

// OrderPaid is a domain event. Its Kind routes it to handlers.
type OrderPaid struct {
	OrderID string
	Amount  int
}

func (OrderPaid) Kind() event.Kind { return "order.paid" }

type legacyOrderPaid struct{}

func (legacyOrderPaid) Kind() event.Kind { return "order.paid" }

type SendReceipt struct{}

func (SendReceipt) Listening() []event.Kind {
	return []event.Kind{OrderPaid{}.Kind()}
}

func (SendReceipt) Handle(_ context.Context, e event.Event) {
	paid, ok := e.(OrderPaid)
	if !ok {
		return
	}
	fmt.Println("receipt for", paid.OrderID, paid.Amount)
}

func ExampleDispatcher() {
	dispatcher := inmem.New()
	if err := dispatcher.Subscribe(SendReceipt{}); err != nil {
		panic(err)
	}
	if err := dispatcher.Start(context.Background()); err != nil {
		panic(err)
	}

	err := dispatcher.DispatchAll(context.Background(), []event.Event{
		OrderPaid{OrderID: "order-1", Amount: 42},
		legacyOrderPaid{},
	})
	if err != nil {
		panic(err)
	}

	if err := dispatcher.Shutdown(context.Background()); err != nil {
		panic(err)
	}

	// Output:
	// receipt for order-1 42
}

type OrderStepped struct {
	OrderID string
	Step    string
}

func (OrderStepped) Kind() event.Kind { return "order.stepped" }
func (e OrderStepped) Key() string    { return e.OrderID }

type printStep struct{}

func (printStep) Listening() []event.Kind { return []event.Kind{OrderStepped{}.Kind()} }
func (printStep) Handle(_ context.Context, e event.Event) {
	if stepped, ok := e.(OrderStepped); ok {
		fmt.Println(stepped.OrderID, stepped.Step)
	}
}

func ExampleWithWorkers() {
	dispatcher := inmem.New(inmem.WithWorkers(5))
	if err := dispatcher.Subscribe(printStep{}); err != nil {
		panic(err)
	}
	if err := dispatcher.Start(context.Background()); err != nil {
		panic(err)
	}

	err := dispatcher.DispatchAll(context.Background(), []event.Event{
		OrderStepped{OrderID: "order-1", Step: "placed"},
		OrderStepped{OrderID: "order-1", Step: "paid"},
		OrderStepped{OrderID: "order-1", Step: "shipped"},
	})
	if err != nil {
		panic(err)
	}
	if err := dispatcher.Shutdown(context.Background()); err != nil {
		panic(err)
	}

	// Output:
	// order-1 placed
	// order-1 paid
	// order-1 shipped
}

type requestIDKey struct{}

type printRequestID struct{}

func (printRequestID) Listening() []event.Kind { return []event.Kind{OrderPaid{}.Kind()} }
func (printRequestID) Handle(ctx context.Context, _ event.Event) {
	fmt.Println("request id:", ctx.Value(requestIDKey{}))
}

func ExampleWithContextFactory() {
	copyRequestID := func(ctx context.Context, _ event.Event) context.Context {
		source, ok := inmem.SourceContext(ctx)
		if !ok {
			return ctx
		}
		return context.WithValue(ctx, requestIDKey{}, source.Value(requestIDKey{}))
	}

	dispatcher := inmem.New(inmem.WithContextFactory(copyRequestID))
	if err := dispatcher.Subscribe(printRequestID{}); err != nil {
		panic(err)
	}
	if err := dispatcher.Start(context.Background()); err != nil {
		panic(err)
	}

	callerCtx := context.WithValue(context.Background(), requestIDKey{}, "req-7")
	if err := dispatcher.Dispatch(callerCtx, OrderPaid{OrderID: "order-1"}); err != nil {
		panic(err)
	}
	if err := dispatcher.Shutdown(context.Background()); err != nil {
		panic(err)
	}

	// Output:
	// request id: req-7
}
