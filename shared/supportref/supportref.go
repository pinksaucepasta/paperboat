// Package supportref owns the opaque reference used to correlate one pb
// invocation with control-plane and local diagnostic evidence.
package supportref

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

const Header = "Support-Reference"

var valid = lazyre.New(`^support_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type contextKey struct{}

func New() string {
	id, err := uuid.NewRandom()
	if err != nil {
		return ""
	}
	return "support_" + id.String()
}

func Valid(value string) bool {
	return valid.MatchString(value)
}

func WithContext(ctx context.Context, value string) context.Context {
	if !Valid(value) {
		return ctx
	}
	return context.WithValue(ctx, contextKey{}, value)
}

func FromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	value, _ := ctx.Value(contextKey{}).(string)
	if Valid(value) {
		return value
	}
	return ""
}

// referencedError is an error that names the request it happened in.
type referencedError struct {
	err       error
	reference string
}

func (e *referencedError) Error() string {
	return e.err.Error() + " (support reference " + e.reference + ")"
}

func (e *referencedError) Unwrap() error { return e.err }

// DiagnosticSupportReference makes the reference WrapError put in err's chain readable by FromError.
func (e *referencedError) DiagnosticSupportReference() string { return e.reference }

// Carrier is an error that carries the support reference its producer recorded it under (a server's refusal, a
// daemon's answer). Every client reads it through FromError, so the reference shown, sent and stored is that one.
type Carrier interface{ DiagnosticSupportReference() string }

// WrapError names reference in err, so the line or report that records it
// carries the request's reference. A nil error or an invalid reference
// returns err unchanged.
func WrapError(err error, reference string) error {
	if err == nil || !Valid(reference) {
		return err
	}
	var existing *referencedError
	if errors.As(err, &existing) {
		return err
	}
	return &referencedError{err: err, reference: reference}
}

// FromError is the first valid reference a Carrier in err's chain names, joined errors included, or "". It visits at
// most sixteen errors, so a cyclic chain ends (errors.As would loop forever).
func FromError(err error) string {
	remaining := []error{err}
	for visited := 0; len(remaining) > 0 && visited < 16; visited++ {
		current := remaining[0]
		remaining = remaining[1:]
		if carrier, ok := current.(Carrier); ok {
			if reference := carrier.DiagnosticSupportReference(); Valid(reference) {
				return reference
			}
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() error }:
			if next := wrapped.Unwrap(); next != nil {
				remaining = append(remaining, next)
			}
		case interface{ Unwrap() []error }:
			remaining = append(remaining, wrapped.Unwrap()...)
		}
	}
	return ""
}

// Answered is whether an answer with these headers is the server's own: it names each with its Request-Id, and with the support
// reference it stored. A proxy in front of a server that is down (502) names neither.
func Answered(header http.Header) bool {
	return header.Get("Request-Id") != "" || Valid(header.Get(Header))
}
