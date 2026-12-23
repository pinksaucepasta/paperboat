//go:build windows

package elevation

import (
	"errors"
	"strings"
)

const (
	statusOK        = "ok"
	statusError     = "error"
	statusCanceled  = "canceled"
	statusTimedOut  = "timed_out"
	statusPending   = "pending"
	operationFailed = "operation_failed"
)

func validOperationAction(operation, action string) bool {
	return operation == OperationRuntimeService && action == ActionPurge
}

func validateRequest(request Request) error {
	if request.Schema != SchemaV1 || strings.TrimSpace(request.RequestID) == "" || strings.TrimSpace(request.OwnerSID) == "" ||
		!validOperationAction(request.Operation, request.Action) || request.CancelPath == "" || request.CreatedAt.IsZero() || request.ExpiresAt.IsZero() ||
		!request.ExpiresAt.After(request.CreatedAt) {
		return errors.New("invalid Windows elevation request")
	}
	return nil
}
