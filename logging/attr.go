package logging

import (
	"log/slog"

	"github.com/samber/oops"
)

// ErrorKey is the default attribute key used by Error.
const ErrorKey = "error"

// Error returns a slog.Attr for err under ErrorKey, shaped as "Logging errors"
// describes. A nil err is logged as null.
func Error(err error) slog.Attr {
	return ErrorAttr(ErrorKey, err)
}

// ErrorAttr returns a slog.Attr for err under key, shaped as "Logging errors"
// describes. A nil err is logged as null.
func ErrorAttr(key string, err error) slog.Attr {
	if err == nil {
		return slog.Any(key, nil)
	}
	//nolint:errorlint // err itself; a wrapped oops error is handled in the next branch.
	if _, ok := err.(oops.OopsError); ok {
		return slog.Any(key, err)
	}
	if cause, ok := oops.AsOops(err); ok {
		return slog.Group(key,
			slog.String("msg", err.Error()),
			slog.Any("cause", cause),
		)
	}
	return slog.Group(key, slog.String("msg", err.Error()))
}

// ErrorValue returns err.Error() as a string Value, or "<nil>" for a nil err.
// Use it where a slog.Value is needed rather than an attribute; use Error for
// an attribute that keeps structured error context.
func ErrorValue(err error) slog.Value {
	if err == nil {
		return slog.StringValue("<nil>")
	}
	return slog.StringValue(err.Error())
}
