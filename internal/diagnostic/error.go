// Package diagnostic attaches safe operational context to internal errors.
package diagnostic

import (
	"context"
	"errors"
	"log/slog"
)

// Error retains the underlying error for error handling, while identifying a safe operation to log.
type Error struct {
	Dependency string
	Operation  string
	Cause      error
}

type requestIDKey struct{}

// WithRequestID associates a server-generated identifier with request diagnostics.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

func (e *Error) Error() string { return e.Operation + ": " + e.Cause.Error() }
func (e *Error) Unwrap() error { return e.Cause }

// Wrap is for static, developer-defined dependency and operation names, never request data.
func Wrap(dependency, operation string, err error) error {
	return &Error{Dependency: dependency, Operation: operation, Cause: err}
}

// Log records safe metadata, including each failure in a joined error, without logging its text.
func Log(ctx context.Context, logger *slog.Logger, message string, err error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			Log(ctx, logger, message, cause)
		}
		return
	}
	dependency, operation := "application", "unknown"
	if diagnostic, ok := errors.AsType[*Error](err); ok {
		dependency, operation = diagnostic.Dependency, diagnostic.Operation
	}
	kind := "failure"
	if errors.Is(err, context.DeadlineExceeded) {
		kind = "timeout"
	} else if errors.Is(err, context.Canceled) {
		kind = "canceled"
	}
	attrs := []any{"dependency", dependency, "operation", operation, "error_kind", kind}
	if id, ok := ctx.Value(requestIDKey{}).(string); ok && id != "" {
		attrs = append(attrs, "request_id", id)
	}
	logger.ErrorContext(ctx, message, attrs...)
}
