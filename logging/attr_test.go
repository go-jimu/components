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
)

// diagnosedError stands for a structured error, such as one from
// github.com/samber/oops, that renders its own context through slog.LogValuer.
type diagnosedError struct {
	msg    string
	userID string
}

func (e diagnosedError) Error() string { return e.msg }

func (e diagnosedError) LogValue() slog.Value {
	return slog.GroupValue(slog.String("message", e.msg), slog.String("user_id", e.userID))
}

func TestErrorHelper(_ *testing.T) {
	slog.Info("test", logging.Error(diagnosedError{msg: "test", userID: "unittest"}))
	slog.Info("test", logging.Error(errors.New("test")))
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

// Intent: Error is called from many goroutines, so detecting structured
// errors must not write shared state.
func TestErrorConcurrentStructuredDetection(_ *testing.T) {
	structured := fmt.Errorf("wrap: %w", diagnosedError{msg: "test", userID: "unittest"})
	plainErr := errors.New("plain")

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = logging.Error(structured)
		}()
		go func() {
			defer wg.Done()
			_ = logging.Error(plainErr)
		}()
	}
	wg.Wait()
}

// Intent: an error that renders itself through slog.LogValuer is logged as it
// renders itself, under ErrorKey like other errors.
func TestErrorLogValuerRendersItself(t *testing.T) {
	var logs bytes.Buffer
	attr := logging.Error(diagnosedError{msg: "connection refused", userID: "user-1"})
	if attr.Key != logging.ErrorKey {
		t.Fatalf("key = %q, want %q", attr.Key, logging.ErrorKey)
	}
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("failed", attr)
	if want := `"error":{"message":"connection refused","user_id":"user-1"}`; !strings.Contains(logs.String(), want) {
		t.Fatalf("log = %s, want it to contain %s", logs.String(), want)
	}
}

// Intent: without a structured error in the chain, Error formats a plain
// error as a group with msg only.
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

// Intent: when a structured error is wrapped by another error, the log keeps
// both the outer message and the structured context, so wrapping an error for
// a client does not hide its diagnosis from the log.
func TestErrorWrappedStructuredErrorKeepsItsContext(t *testing.T) {
	cause := diagnosedError{msg: "connection refused", userID: "user-1"}
	for _, err := range []error{
		redactingError{cause: cause},
		fmt.Errorf("load user: %w", cause),
	} {
		var logs bytes.Buffer
		slog.New(slog.NewJSONHandler(&logs, nil)).Info("failed", logging.Error(err))
		for _, want := range []string{`"msg":"` + err.Error() + `"`, `"cause":{"message":"connection refused","user_id":"user-1"}`} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("log of %T does not contain %s: %s", err, want, logs.String())
			}
		}
	}
}
