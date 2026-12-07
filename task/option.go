package task

import (
	"context"

	"github.com/go-jimu/components/observe"
)

// Option configures task metadata.
type Option func(*taskConfig)

type taskConfig struct {
	id           string
	headers      map[string]string
	payloadCodec string
}

// WithID sets a caller-assigned task identity that names one unit of work.
// See "Task ID".
func WithID(id string) Option {
	return func(cfg *taskConfig) {
		cfg.id = id
	}
}

// WithHeader adds one task metadata header.
func WithHeader(key, value string) Option {
	return func(cfg *taskConfig) {
		if cfg.headers == nil {
			cfg.headers = make(map[string]string)
		}
		cfg.headers[key] = value
	}
}

// WithHeaders adds task metadata headers.
func WithHeaders(headers map[string]string) Option {
	return func(cfg *taskConfig) {
		if len(headers) == 0 {
			return
		}
		if cfg.headers == nil {
			cfg.headers = make(map[string]string, len(headers))
		}
		for key, value := range headers {
			cfg.headers[key] = value
		}
	}
}

// WithPayloadCodec records the codec that encoded the raw payload bytes passed
// to New, so DecodePayload can find it.
func WithPayloadCodec(codecName string) Option {
	return func(cfg *taskConfig) {
		cfg.payloadCodec = normalizePayloadCodec(codecName)
	}
}

// WithTrace injects cross-boundary trace metadata from ctx into task headers
// using propagator. A nil propagator is ignored.
func WithTrace(ctx context.Context, propagator observe.Propagator) Option {
	return func(cfg *taskConfig) {
		if propagator == nil || propagator == observe.NopPropagator() || ctx == nil {
			return
		}
		carrier := observe.Carrier{}
		observe.Inject(ctx, propagator, carrier)
		if len(carrier) == 0 {
			return
		}
		if cfg.headers == nil {
			cfg.headers = make(map[string]string, len(carrier))
		}
		for k, v := range carrier {
			cfg.headers[k] = v
		}
	}
}
