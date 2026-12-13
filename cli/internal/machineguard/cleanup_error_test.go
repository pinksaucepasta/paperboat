package machineguard

import (
	"errors"
	"fmt"
	"testing"
)

// operationsOf collects the cleanup operations of err the way cmd/pb uninstallCleanupOperations does.
func operationsOf(err error) []string {
	var operations []string
	var visit func(error)
	visit = func(err error) {
		if err == nil {
			return
		}
		if owner, ok := err.(interface{ CleanupOperation() string }); ok && ValidCleanupOperation(owner.CleanupOperation()) {
			operations = append(operations, owner.CleanupOperation())
		}
		switch owner := err.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range owner.Unwrap() {
				visit(child)
			}
		case interface{ Unwrap() error }:
			visit(owner.Unwrap())
		}
	}
	visit(err)
	return operations
}

func TestCleanupFailureNamesTheOperationAndKeepsTheCause(t *testing.T) {
	if cleanupFailure(CleanupStateRemove, nil) != nil {
		t.Fatal("a nil cause is not a failure")
	}
	cause := errors.New("access denied")
	err := errors.Join(nil, cleanupFailure(CleanupWFPRemove, cause), fmt.Errorf("wrapped: %w", cleanupFailure(CleanupStateRemove, cause)))
	if !errors.Is(err, cause) || err.Error() == "" {
		t.Fatalf("the cause is lost: %v", err)
	}
	if got := operationsOf(err); len(got) != 2 || got[0] != CleanupWFPRemove || got[1] != CleanupStateRemove {
		t.Fatalf("operations = %v", got)
	}
}
