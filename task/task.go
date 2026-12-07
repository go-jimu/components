package task

import (
	"fmt"
	"strings"

	jimuencoding "github.com/go-jimu/components/encoding"
	// Register the codecs named by the *Codec constants, so payload helpers
	// find them without an import in the caller.
	_ "github.com/go-jimu/components/encoding/json"
	_ "github.com/go-jimu/components/encoding/proto"
	_ "github.com/go-jimu/components/encoding/toml"
	_ "github.com/go-jimu/components/encoding/yaml"
)

const (
	// JSONCodec is the registered payload codec name for JSON task payloads.
	JSONCodec = "json"
	// ProtoCodec is the registered payload codec name for protobuf task payloads.
	ProtoCodec = "proto"
	// TOMLCodec is the registered payload codec name for TOML task payloads.
	TOMLCodec = "toml"
	// YAMLCodec is the registered payload codec name for YAML task payloads.
	YAMLCodec = "yaml"
	// YMLCodec is the registered payload codec alias for YAML task payloads.
	YMLCodec = "yml"
)

// Kind is the semantic contract that routes a task and names its payload
// schema. See "Vocabulary".
type Kind string

// Definition identifies a semantic task kind and optional queue lane.
type Definition struct {
	Kind  Kind
	Queue string
}

// Task is a provider-neutral background task envelope.
// See "Creating and enqueueing tasks".
type Task struct {
	def          Definition
	payload      []byte
	payloadCodec string
	id           string
	headers      map[string]string
}

// New constructs a task from raw payload bytes. It returns ErrEmptyKind for an
// empty def.Kind. Pass WithPayloadCodec so DecodePayload finds the codec.
func New(def Definition, payload []byte, opts ...Option) (Task, error) {
	if def.Kind == "" {
		return Task{}, ErrEmptyKind
	}
	cfg := taskConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return Task{
		def:          def,
		payload:      append([]byte(nil), payload...),
		payloadCodec: cfg.payloadCodec,
		id:           cfg.id,
		headers:      cloneHeaders(cfg.headers),
	}, nil
}

// NewEncoded constructs a task by encoding payload with a registered codec and
// records the codec name for DecodePayload. It returns ErrEmptyKind,
// ErrEmptyPayloadCodec, ErrUnknownPayloadCodec, or the codec's encoding error.
func NewEncoded(def Definition, codecName string, payload any, opts ...Option) (Task, error) {
	if def.Kind == "" {
		return Task{}, ErrEmptyKind
	}
	codec, err := lookupPayloadCodec(codecName)
	if err != nil {
		return Task{}, err
	}
	data, err := marshalPayload(codec, payload)
	if err != nil {
		return Task{}, fmt.Errorf("encode task payload with %q: %w", codec.Name(), err)
	}
	t, err := New(def, data, opts...)
	if err != nil {
		return Task{}, err
	}
	t.payloadCodec = codec.Name()
	return t, nil
}

// NewJSON constructs a task by JSON-encoding payload.
func NewJSON(def Definition, payload any, opts ...Option) (Task, error) {
	return NewEncoded(def, JSONCodec, payload, opts...)
}

// NewProto constructs a task by protobuf-encoding payload, which must be a
// generated proto.Message; any other payload returns an encoding error.
func NewProto(def Definition, payload any, opts ...Option) (Task, error) {
	return NewEncoded(def, ProtoCodec, payload, opts...)
}

// DecodePayload decodes task payload into target using t.PayloadCodec(), with
// the DecodePayloadWithCodec errors.
func DecodePayload(t Task, target any) error {
	return DecodePayloadWithCodec(t, t.PayloadCodec(), target)
}

// DecodePayloadWithCodec decodes task payload into target using codecName. An
// empty payload leaves target unchanged and returns nil. It returns
// ErrNilDecodeTarget, or wrapped with ErrPermanent, since redelivery cannot
// fix them, ErrEmptyPayloadCodec, ErrUnknownPayloadCodec, or the codec's
// error; see "Handling".
func DecodePayloadWithCodec(t Task, codecName string, target any) error {
	if isNil(target) {
		return ErrNilDecodeTarget
	}
	codec, err := lookupPayloadCodec(codecName)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	}
	if len(t.payload) == 0 {
		return nil
	}
	if err := codec.Unmarshal(t.payload, target); err != nil {
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	}
	return nil
}

// DecodeJSON decodes a JSON task payload into target, with the
// DecodePayloadWithCodec errors.
func DecodeJSON(t Task, target any) error {
	return DecodePayloadWithCodec(t, JSONCodec, target)
}

// DecodeProto decodes a protobuf task payload into target, with the
// DecodePayloadWithCodec errors.
func DecodeProto(t Task, target any) error {
	return DecodePayloadWithCodec(t, ProtoCodec, target)
}

// Kind returns the semantic task contract kind.
func (t Task) Kind() Kind {
	return t.def.Kind
}

// Queue returns the provider queue lane name.
func (t Task) Queue() string {
	return t.def.Queue
}

// Definition returns the task definition.
func (t Task) Definition() Definition {
	return t.def
}

// Payload returns a copy of the task payload bytes.
func (t Task) Payload() []byte {
	return append([]byte(nil), t.payload...)
}

// PayloadCodec returns the codec used to encode payload bytes.
func (t Task) PayloadCodec() string {
	return t.payloadCodec
}

// ID returns the caller-assigned task identity set by WithID, or "" when the
// provider assigns one. See "Task ID".
func (t Task) ID() string {
	return t.id
}

// Headers returns a copy of task extension metadata.
func (t Task) Headers() map[string]string {
	return cloneHeaders(t.headers)
}

func cloneHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	copied := make(map[string]string, len(headers))
	for key, value := range headers {
		copied[key] = value
	}
	return copied
}

func lookupPayloadCodec(codecName string) (jimuencoding.Codec, error) {
	codecName = normalizePayloadCodec(codecName)
	if codecName == "" {
		return nil, ErrEmptyPayloadCodec
	}
	codec := jimuencoding.GetCodec(codecName)
	if codec == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownPayloadCodec, codecName)
	}
	return codec, nil
}

func normalizePayloadCodec(codecName string) string {
	return strings.ToLower(strings.TrimSpace(codecName))
}

func marshalPayload(codec jimuencoding.Codec, payload any) (data []byte, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%v", recovered)
		}
	}()
	return codec.Marshal(payload)
}
