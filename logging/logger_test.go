package logging_test

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/go-jimu/components/logging"
	"github.com/samber/oops"
)

func TestNew(t *testing.T) {
	var called int32
	ctx := context.WithValue(context.Background(), testCtxKey("foobar"), "helloworld")

	logger := logging.New(logging.Options{Output: "console", Level: "debug"})
	logging.Apply(logging.WithHandleFunc(func(ctx context.Context, r *slog.Record) {
		r.AddAttrs(slog.String("value", ctx.Value(testCtxKey("foobar")).(string)))
		atomic.AddInt32(&called, 1)
	}))
	logger = logger.With(slog.String("sub_logger", "true"))
	ctx = logging.NewContext(ctx, logger)
	logger = logging.FromContext(ctx)

	logger.InfoContext(ctx, "print something")
	if atomic.LoadInt32(&called) != 1 {
		t.FailNow()
	}
}

func TestLogError(_ *testing.T) {
	fn := func() error {
		return oops.Wrap(errors.New("unknown error"))
	}
	err := fn()
	logger := logging.New(logging.Options{Output: "console", Level: "debug"})
	logger.Error("found an error", logging.Error(err))
}
