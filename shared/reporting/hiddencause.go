package reporting

// HiddenCauser is implemented by errors that carry a cause for diagnostics only: Project walks it, but
// errors.Is/As do not, so callers that match on the error keep today's behaviour.
type HiddenCauser interface{ DiagnosticHiddenCause() error }

// WithHiddenCause returns err unchanged in text and in errors.Is/As, with cause visible to Project (telemetry).
// Use it where a cause was formatted with %v so callers must not match on it.
func WithHiddenCause(err, cause error) error {
	if err == nil || cause == nil {
		return err
	}
	return hiddenCause{err: err, cause: cause}
}

type hiddenCause struct{ err, cause error }

func (e hiddenCause) Error() string                { return e.err.Error() }
func (e hiddenCause) Unwrap() error                { return e.err }
func (e hiddenCause) DiagnosticHiddenCause() error { return e.cause }
