package configsync

import "errors"

// comparisonStepError names the comparison step that failed. The name is from a fixed set chosen here, so a host can
// log which step refused without logging the error text (which can hold local paths). It unwraps to the cause, so
// errors.Is(err, ErrConflictComparisonStale) is unchanged.
type comparisonStepError struct {
	step string
	err  error
}

func (e *comparisonStepError) Error() string { return e.err.Error() }
func (e *comparisonStepError) Unwrap() error { return e.err }

// ComparisonStep wraps err with the comparison step that failed; nil stays nil and an already named error keeps its
// first (innermost) step.
func ComparisonStep(step string, err error) error {
	if err == nil {
		return nil
	}
	var named *comparisonStepError
	if errors.As(err, &named) {
		return err
	}
	return &comparisonStepError{step: step, err: err}
}

// ComparisonFailedStep is the step a comparison error names, or "unknown".
func ComparisonFailedStep(err error) string {
	var named *comparisonStepError
	if errors.As(err, &named) {
		return named.step
	}
	return "unknown"
}
