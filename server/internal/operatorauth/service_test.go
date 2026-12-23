package operatorauth

import (
	"database/sql"
	"errors"
	"fmt"
	"syscall"
	"testing"
)

type operatorAuthCycleError struct{}

func (operatorAuthCycleError) Error() string   { return "cycle" }
func (e operatorAuthCycleError) Unwrap() error { return e }

type operatorAuthUncomparableError []error

func (operatorAuthUncomparableError) Error() string { return "uncomparable" }

func TestOperatorAuthNoRowsRequiresCompletePureCause(t *testing.T) {
	if !operatorAuthNoRowsOnly(fmt.Errorf("wrapped: %w", sql.ErrNoRows)) {
		t.Fatal("pure wrapped no-row result was not recognized")
	}
	for _, err := range []error{
		errors.Join(sql.ErrNoRows, syscall.EIO),
		errors.Join(sql.ErrNoRows, errors.New("unknown failure")),
		operatorAuthCycleError{},
		operatorAuthUncomparableError{sql.ErrNoRows},
	} {
		if operatorAuthNoRowsOnly(err) {
			t.Fatalf("mixed or incomplete cause tree was accepted as invalid credentials: %v", err)
		}
	}
	var typedNil *operatorAuthCycleError
	if operatorAuthNoRowsOnly(typedNil) {
		t.Fatal("typed nil was accepted as invalid credentials")
	}
}
