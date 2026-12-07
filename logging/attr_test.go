package logging_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/go-jimu/components/logging"
	"github.com/samber/oops"
)

func TestErrorHelper(_ *testing.T) {
	err := oops.With("name", "unittest").Wrap(errors.New("test"))
	slog.Info("test", logging.Error(err))

	err = errors.New("test")
	slog.Info("test", logging.Error(err))
}

// Intent: logging a nil error must not panic.
func TestErrorNil(t *testing.T) {
	attr := logging.Error(nil)
	if attr.Key != logging.ErrorKey {
		t.Fatalf("key = %q, want %q", attr.Key, logging.ErrorKey)
	}
	if v := logging.ErrorValue(nil); v.String() != "<nil>" {
		t.Fatalf("ErrorValue(nil) = %q", v.String())
	}
}

// Intent: ErrorAttr uses the caller-supplied key.
func TestErrorAttrCustomKey(t *testing.T) {
	attr := logging.ErrorAttr("cause", errors.New("boom"))
	if attr.Key != "cause" {
		t.Fatalf("key = %q, want %q", attr.Key, "cause")
	}
}

// Intent: Error is called from many goroutines, so detecting oops errors must
// not write shared state.
func TestErrorConcurrentOopsDetection(_ *testing.T) {
	oopsErr := oops.With("name", "unittest").Wrap(errors.New("test"))
	plainErr := errors.New("plain")

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = logging.Error(oopsErr)
		}()
		go func() {
			defer wg.Done()
			_ = logging.Error(plainErr)
		}()
	}
	wg.Wait()
}

// Intent: oops errors use ErrorKey like other errors.
func TestErrorOopsUsesErrorKey(t *testing.T) {
	attr := logging.Error(oops.Wrap(errors.New("test")))
	if attr.Key != logging.ErrorKey {
		t.Fatalf("key = %q, want %q", attr.Key, logging.ErrorKey)
	}
}

// Intent: without oops, Error formats a plain error as a group with msg only.
func TestErrorPlainOmitsTrace(t *testing.T) {
	attr := logging.Error(errors.New("plain"))
	group := attr.Value.Group()
	if len(group) != 1 || group[0].Key != "msg" || group[0].Value.String() != "plain" {
		t.Fatalf("group = %v, want single msg=plain", group)
	}
}

// redactingError stands for a protocol error, such as a Connect error, whose
// message is the text sent to a client and whose cause is the diagnosis.
type redactingError struct{ cause error }

func (redactingError) Error() string   { return "internal server error" }
func (e redactingError) Unwrap() error { return e.cause }

// Intent: when an oops error is wrapped by another error, the log keeps both
// the outer message and the oops context and stack, so wrapping an error for
// a client does not hide its diagnosis from the log.
func TestErrorWrappedOopsKeepsItsContext(t *testing.T) {
	cause := oops.With("user_id", "user-1").Wrap(errors.New("connection refused"))
	for _, err := range []error{
		redactingError{cause: cause},
		fmt.Errorf("load user: %w", cause),
	} {
		var logs bytes.Buffer
		slog.New(slog.NewJSONHandler(&logs, nil)).Info("failed", logging.Error(err))
		for _, want := range []string{err.Error(), "connection refused", `"user_id":"user-1"`, "stacktrace"} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("log of %T does not contain %s: %s", err, want, logs.String())
			}
		}
	}
}
