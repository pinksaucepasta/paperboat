package telemetry

import (
	"errors"

	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
)

// errorCodeOf returns the code carried by err, or "" for errors outside the
// safe package. Test-only copy of the deleted safe.ErrorCodeOf helper.
func errorCodeOf(err error) safe.ErrorCode {
	var typed *safe.Error
	if errors.As(err, &typed) && typed != nil {
		return typed.Code
	}
	return ""
}
