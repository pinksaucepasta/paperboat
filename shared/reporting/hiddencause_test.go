package reporting

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

func TestProjectSeesHiddenCause(t *testing.T) {
	sentinel := errors.New("store unavailable")
	cause := fmt.Errorf("open: %w", syscall.ECONNREFUSED)
	plain := fmt.Errorf("%w: write: %v", sentinel, cause)
	if got := Project(plain, Options{}); got.Cause == "connection_refused" {
		t.Fatalf("precondition: %%v cause visible without hook: %+v", got)
	}
	err := WithHiddenCause(plain, cause)
	if err.Error() != plain.Error() {
		t.Fatalf("text changed: %q", err.Error())
	}
	if !errors.Is(err, sentinel) || errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatal("errors.Is must see only the visible chain")
	}
	if got := Project(err, Options{}); got.Cause != "connection_refused" || got.Errno != int(syscall.ECONNREFUSED) {
		t.Fatalf("Project = %+v, want connection_refused", got)
	}
	if WithHiddenCause(nil, cause) != nil || WithHiddenCause(plain, nil) != plain {
		t.Fatal("nil handling")
	}
}
