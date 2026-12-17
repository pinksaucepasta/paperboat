package supportref

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestReferenceAndContext(t *testing.T) {
	value := New()
	id, err := uuid.Parse(strings.TrimPrefix(value, "support_"))
	if !Valid(value) || err != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 || "support_"+id.String() != value {
		t.Fatalf("New() = %q", value)
	}
	if got := FromContext(WithContext(context.Background(), value)); got != value {
		t.Fatalf("FromContext() = %q, want %q", got, value)
	}
	for _, invalid := range []string{"", "support_01234567-89ab-1cde-8fab-0123456789ab", "support_01234567-89ab-4cde-0fab-0123456789ab", strings.ToUpper(value)} {
		if Valid(invalid) {
			t.Errorf("Valid(%q) = true", invalid)
		}
	}
}

func TestWrapErrorCarriesReference(t *testing.T) {
	base := errors.New("origin refused")
	ref := New()
	wrapped := WrapError(base, ref)
	if !errors.Is(wrapped, base) || FromError(wrapped) != ref || !strings.Contains(wrapped.Error(), ref) {
		t.Fatalf("wrapped = %v", wrapped)
	}
	if WrapError(wrapped, New()) != wrapped {
		t.Fatal("a second reference replaced the first")
	}
	if WrapError(base, "<junk>") != base || WrapError(nil, ref) != nil || FromError(base) != "" {
		t.Fatal("invalid input changed the error")
	}
}

type carried struct {
	reference string
	err       error
}

func (c carried) Error() string                      { return "refused" }
func (c carried) Unwrap() error                      { return c.err }
func (c carried) DiagnosticSupportReference() string { return c.reference }

type cycle struct{ next error }

func (c *cycle) Error() string { return "cycle" }
func (c *cycle) Unwrap() error { return c.next }

// A producer's reference anywhere in the chain is the one every client reads; an empty carrier does not hide a deeper one.
func TestFromErrorReadsCarriers(t *testing.T) {
	ref := New()
	inner := carried{reference: ref}
	if got := FromError(fmt.Errorf("sign in: %w", inner)); got != ref {
		t.Fatalf("FromError(carrier) = %q", got)
	}
	if got := FromError(errors.Join(errors.New("local"), carried{err: inner})); got != ref {
		t.Fatalf("FromError(empty carrier over carrier) = %q", got)
	}
	loop := &cycle{}
	loop.next = loop
	if got := FromError(loop); got != "" {
		t.Fatalf("FromError(cycle) = %q", got)
	}
	if got := FromError(carried{reference: "<junk>"}); got != "" {
		t.Fatalf("FromError(invalid) = %q", got)
	}
}
