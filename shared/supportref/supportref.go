// Package supportref owns the opaque reference used to correlate one pb
// invocation with control-plane and local diagnostic evidence.
package supportref

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"regexp"
)

const Header = "Support-Reference"

var valid = regexp.MustCompile(`^support_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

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

// FromError is the reference WrapError put in err's chain, or "".
func FromError(err error) string {
	var referenced *referencedError
	if errors.As(err, &referenced) {
		return referenced.reference
	}
	return ""
}
