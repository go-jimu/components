package task_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	testdata "github.com/go-jimu/components/encoding/testdata"
	"github.com/go-jimu/components/task"
)

type welcomeEmail struct {
	UserID string `json:"user_id"`
}

func ExampleRouter() {
	router := task.NewRouter()
	if err := router.Register(task.NewRawHandler("email.welcome", func(_ context.Context, t task.Task) error {
		var payload welcomeEmail
		if err := task.DecodeJSON(t, &payload); err != nil {
			return err
		}
		fmt.Println(t.Kind(), t.Queue(), payload.UserID)
		return nil
	})); err != nil {
		panic(err)
	}

	tsk, err := task.NewJSON(
		task.Definition{Kind: "email.welcome", Queue: "mailers"},
		welcomeEmail{UserID: "user-1"},
		task.WithID("welcome-email:user-1"),
	)
	if err != nil {
		panic(err)
	}

	if err := router.Handle(context.Background(), tsk); err != nil {
		panic(err)
	}

	// Output:
	// email.welcome mailers user-1
}

func ExampleSchemaRegistry() {
	registry := task.NewSchemaRegistry()
	if err := registry.Register(task.Definition{Kind: "email.welcome", Queue: "mailers"}, func() any {
		return &welcomeEmail{}
	}); err != nil {
		panic(err)
	}

	tsk, err := registry.NewJSON(welcomeEmail{UserID: "user-1"})
	if err != nil {
		panic(err)
	}
	decoded, err := registry.DecodeJSON(tsk)
	if err != nil {
		panic(err)
	}

	payload := decoded.(*welcomeEmail)
	fmt.Println(tsk.Kind(), payload.UserID)

	// Output:
	// email.welcome user-1
}

func ExampleSchemaRegistry_proto() {
	registry := task.NewSchemaRegistry()
	if err := registry.Register(task.Definition{Kind: "model.index", Queue: "indexers"}, func() any {
		return &testdata.TestModel{}
	}); err != nil {
		panic(err)
	}

	tsk, err := registry.NewProto(&testdata.TestModel{Id: 7, Name: "doc-7"})
	if err != nil {
		panic(err)
	}
	decoded, err := registry.Decode(tsk)
	if err != nil {
		panic(err)
	}

	payload := decoded.(*testdata.TestModel)
	fmt.Println(tsk.Kind(), tsk.PayloadCodec(), payload.Id, payload.Name)

	// Output:
	// model.index proto 7 doc-7
}

func ExampleNewPeriodic() {
	tsk, err := task.NewJSON(
		task.Definition{Kind: "reports.generate_daily", Queue: "reports"},
		struct {
			Kind string `json:"kind"`
		}{Kind: "daily"},
	)
	if err != nil {
		panic(err)
	}
	schedule, err := task.CronSchedule("0 2 * * *", task.WithLocation("UTC"))
	if err != nil {
		panic(err)
	}
	periodic, err := task.NewPeriodic(
		"reports.daily",
		schedule,
		tsk,
		task.WithMaxRetry(3),
		task.WithTimeout(2*time.Minute),
	)
	if err != nil {
		panic(err)
	}

	fmt.Println(periodic.Name(), periodic.Schedule().Kind(), periodic.Task().Kind())

	// Output:
	// reports.daily cron reports.generate_daily
}

// indexDocument is a Handler implemented on a struct, the form for a handler
// with injected dependencies.
type indexDocument struct {
	index map[int64]string
}

func (p *indexDocument) Kind() task.Kind { return "document.index" }

func (p *indexDocument) Handle(_ context.Context, t task.Task) error {
	var payload testdata.TestModel
	if err := task.DecodeProto(t, &payload); err != nil {
		return err
	}
	if payload.Name == "" {
		return fmt.Errorf("%w: document %d has no name", task.ErrPermanent, payload.Id)
	}
	p.index[payload.Id] = payload.Name
	return nil
}

func ExampleHandler() {
	handler := &indexDocument{index: map[int64]string{}}
	router := task.NewRouter()
	if err := router.Register(handler); err != nil {
		panic(err)
	}

	def := task.Definition{Kind: handler.Kind(), Queue: "indexers"}
	good, err := task.NewProto(def, &testdata.TestModel{Id: 7, Name: "doc-7"})
	if err != nil {
		panic(err)
	}
	bad, err := task.NewProto(def, &testdata.TestModel{Id: 8})
	if err != nil {
		panic(err)
	}

	fmt.Println(router.Handle(context.Background(), good), handler.index[7])
	err = router.Handle(context.Background(), bad)
	fmt.Println(errors.Is(err, task.ErrPermanent))

	// Output:
	// <nil> doc-7
	// true
}

type memoryEnqueuer struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (e *memoryEnqueuer) Enqueue(_ context.Context, t task.Task, _ ...task.EnqueueOption) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t.ID() != "" && e.ids[t.ID()] {
		return fmt.Errorf("enqueue %s: %w", t.ID(), task.ErrDuplicate)
	}
	e.ids[t.ID()] = true
	return nil
}

func scheduleWelcomeEmail(ctx context.Context, enqueuer task.Enqueuer, userID string) (bool, error) {
	tsk, err := task.NewJSON(
		task.Definition{Kind: "email.welcome", Queue: "mailers"},
		welcomeEmail{UserID: userID},
		task.WithID("welcome-email:"+userID),
	)
	if err != nil {
		return false, err
	}
	err = enqueuer.Enqueue(ctx, tsk, task.WithMaxRetry(3))
	if errors.Is(err, task.ErrDuplicate) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func ExampleWithID() {
	enqueuer := &memoryEnqueuer{ids: map[string]bool{}}

	for range 2 {
		scheduled, err := scheduleWelcomeEmail(context.Background(), enqueuer, "user-1")
		fmt.Println(scheduled, err)
	}

	// Output:
	// true <nil>
	// false <nil>
}

func ExampleEnqueueOptions_Validate() {
	opts := []task.EnqueueOption{
		task.WithDelay(time.Minute),
		task.WithProcessAt(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)),
	}

	err := task.NewEnqueueOptions(opts...).Validate()
	fmt.Println(errors.Is(err, task.ErrInvalidEnqueueOption))

	// Output:
	// true
}
