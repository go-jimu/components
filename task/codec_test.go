package task_test

import (
	"errors"
	"testing"

	"github.com/go-jimu/components/task"
)

// Intent: a delivered task whose codec is missing or unknown can never decode,
// so retrying it is futile: the error is permanent and still says why.
func TestDecodeWithUnusableCodecIsPermanent(t *testing.T) {
	tk, err := task.New(welcomeDef, []byte(`{}`), task.WithPayloadCodec("no-such-codec"))
	if err != nil {
		t.Fatal(err)
	}
	var target map[string]string
	if err := task.DecodePayload(tk, &target); !errors.Is(err, task.ErrPermanent) || !errors.Is(err, task.ErrUnknownPayloadCodec) {
		t.Fatalf("unknown codec err = %v, want ErrPermanent and ErrUnknownPayloadCodec", err)
	}
	noCodec, err := task.New(welcomeDef, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := task.DecodePayload(noCodec, &target); !errors.Is(err, task.ErrPermanent) || !errors.Is(err, task.ErrEmptyPayloadCodec) {
		t.Fatalf("empty codec err = %v, want ErrPermanent and ErrEmptyPayloadCodec", err)
	}
}
